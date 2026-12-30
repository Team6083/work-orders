package store

import (
	"context"
	"strings"
	"time"
	"unicode"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"golang.org/x/text/unicode/norm"
)

// Work order statuses.
const (
	StatusSubmitted  = "submitted"
	StatusReturned   = "returned"
	StatusAccepted   = "accepted"
	StatusInProgress = "in_progress"
	StatusCompleted  = "completed"
	StatusCancelled  = "cancelled"
)

// Statuses lists every work order status.
func Statuses() []string {
	return []string{StatusSubmitted, StatusReturned, StatusAccepted, StatusInProgress, StatusCompleted, StatusCancelled}
}

// UnfinishedStatuses are the statuses of work that is still open.
func UnfinishedStatuses() []string {
	return []string{StatusSubmitted, StatusReturned, StatusAccepted, StatusInProgress}
}

// Where an order comes from.
const (
	SystemPartNumbers = "part-numbers"
	SystemManual      = "manual"
)

// How a work order is made, and how urgent it is.
const (
	FulfillmentInHouse    = "in_house"
	FulfillmentOutsourced = "outsourced"

	PriorityLow    = "low"
	PriorityNormal = "normal"
	PriorityHigh   = "high"
)

// OrderSource says which system sent an order. The pointers are nil for a
// manual order.
type OrderSource struct {
	System       string  `bson:"system"`
	ProjectKey   *string `bson:"projectKey"`
	BomReleaseNo *string `bson:"bomReleaseNo"`
}

// Order is a batch of work orders submitted together. It has no status of its
// own.
type Order struct {
	ID          string      `bson:"_id"`
	WorkshopID  string      `bson:"workshopId"`
	No          int64       `bson:"no"`
	Title       string      `bson:"title"`
	Source      OrderSource `bson:"source"`
	RequesterID string      `bson:"requesterId"`
	Version     int64       `bson:"version"`
	CreatedAt   time.Time   `bson:"createdAt"`
	UpdatedAt   time.Time   `bson:"updatedAt"`
}

// Source is the origin of one work order.
type Source struct {
	System       string  `bson:"system"`
	ProjectKey   *string `bson:"projectKey"`
	ItemID       *string `bson:"itemId"`
	BomReleaseNo *string `bson:"bomReleaseNo"`
}

// Part describes what to make, as it was when the order was submitted.
type Part struct {
	PartNumber   string `bson:"partNumber"`
	Name         string `bson:"name"`
	Revision     string `bson:"revision"`
	Material     string `bson:"material"`
	FileLocation string `bson:"fileLocation"`
}

// Counts are the quantities of a work order, derived from its records.
type Counts struct {
	Produced           int `bson:"produced"`
	Passed             int `bson:"passed"`
	Rework             int `bson:"rework"`
	Scrapped           int `bson:"scrapped"`
	AwaitingInspection int `bson:"awaitingInspection"`
	Remaining          int `bson:"remaining"`
}

// ComputeCounts derives all counts from the wanted quantity and the sums of
// the records that are not voided.
func ComputeCounts(quantity, produced, passed, rework, scrapped int) Counts {
	awaiting := produced - (passed + rework + scrapped)
	return Counts{
		Produced: produced, Passed: passed, Rework: rework, Scrapped: scrapped,
		AwaitingInspection: awaiting, Remaining: max(0, quantity-passed-awaiting),
	}
}

// NoDueDate is the DueSort of a work order without a due date; it sorts after
// every date.
const NoDueDate = "~"

// DueSort is the value work orders are ordered by when sorting by due date.
func DueSort(dueDate *string) string {
	if dueDate == nil {
		return NoDueDate
	}
	return *dueDate
}

// StockKey is the value that groups work orders made from the same stock: the
// chosen part, or else the text after NFKC normalization, in lower case and
// without any whitespace. It is empty when no stock is named.
func StockKey(partID *string, spec string) string {
	if partID != nil {
		return "part:" + *partID
	}
	text := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, strings.ToLower(norm.NFKC.String(spec)))
	if text == "" {
		return ""
	}
	return "text:" + text
}

// WorkOrder is one thing to make. Version starts at 1 and increases by one on
// every write.
type WorkOrder struct {
	ID         string `bson:"_id"`
	WorkshopID string `bson:"workshopId"`
	OrderID    string `bson:"orderId"`
	No         int64  `bson:"no"`
	Status     string `bson:"status"`
	Source     Source `bson:"source"`
	Part       Part   `bson:"part"`
	Quantity   int    `bson:"quantity"`
	// DueDate is YYYY-MM-DD. DueSort must be kept in step with it.
	DueDate        *string `bson:"dueDate"`
	DueSort        string  `bson:"dueSort"`
	Note           string  `bson:"note"`
	RequesterID    string  `bson:"requesterId"`
	Counts         Counts  `bson:"counts"`
	ProcessID      *string `bson:"processId"`
	StockPartID    *string `bson:"stockPartId"`
	StockSpec      string  `bson:"stockSpec"`
	StockKey       string  `bson:"stockKey"`
	StockSource    string  `bson:"stockSource"`
	Machine        string  `bson:"machine"`
	Fulfillment    string  `bson:"fulfillment"`
	OutsourceJobID *string `bson:"outsourceJobId"`
	AssigneeID     *string `bson:"assigneeId"`
	Priority       string  `bson:"priority"`
	StatusReason   *string `bson:"statusReason"`
	ClosedShort    bool    `bson:"closedShort"`
	Version        int64   `bson:"version"`
	// EventSeq is the Seq of the newest event of this work order.
	EventSeq  int64     `bson:"eventSeq"`
	CreatedAt time.Time `bson:"createdAt"`
	UpdatedAt time.Time `bson:"updatedAt"`
}

// Event actions.
const (
	ActionCreate   = "create"
	ActionUpdate   = "update"
	ActionAccept   = "accept"
	ActionReturn   = "return"
	ActionResubmit = "resubmit"
	ActionStart    = "start"
	ActionCancel   = "cancel"

	ActionCloseShort = "close_short"
	ActionReopen     = "reopen"
	ActionRecordAdd  = "record_add"
	ActionRecordVoid = "record_void"
	// ActionComplete and ActionResume are state changes the service makes
	// after a record was added or voided.
	ActionComplete = "complete"
	ActionResume   = "resume"
)

// Object types of an event: about the work order itself, or about one of its
// records.
const (
	ObjectWorkOrder       = "work_order"
	ObjectWorkOrderRecord = "work_order_record"
)

// What a record reports.
const (
	RecordProduction = "production"
	RecordInspection = "inspection"
)

// Record is one report of production or inspection. It is never changed or
// deleted, only voided.
type Record struct {
	ID          string `bson:"_id"`
	WorkOrderID string `bson:"workOrderId"`
	// Seq orders the records of a work order: it is the Seq of the event of
	// their creation.
	Seq  int64  `bson:"seq"`
	Kind string `bson:"kind"`
	// Quantity is set for production; Passed, Rework and Scrapped are set for
	// an inspection.
	Quantity    *int      `bson:"quantity"`
	Passed      *int      `bson:"passed"`
	Rework      *int      `bson:"rework"`
	Scrapped    *int      `bson:"scrapped"`
	Note        string    `bson:"note"`
	CreatedByID string    `bson:"createdById"`
	CreatedAt   time.Time `bson:"createdAt"`
	// The void fields are all nil until the record is voided.
	VoidedByID *string    `bson:"voidedById"`
	VoidedAt   *time.Time `bson:"voidedAt"`
	VoidReason *string    `bson:"voidReason"`
}

// Change is one changed field of an event. Values are scalars or null.
type Change struct {
	Field string `bson:"field" json:"field"`
	From  any    `bson:"from" json:"from"`
	To    any    `bson:"to" json:"to"`
}

// WorkOrderEvent is one entry of the history of a work order. Events are only
// ever added.
type WorkOrderEvent struct {
	ID          string `bson:"_id"`
	WorkOrderID string `bson:"workOrderId"`
	// Seq increases by one with every event of the work order.
	Seq   int64  `bson:"seq"`
	Actor string `bson:"actor"`
	// OnBehalfOf is the person a system acted for, nil when the actor acted for
	// themselves.
	OnBehalfOf *string   `bson:"onBehalfOf"`
	Action     string    `bson:"action"`
	ObjectType string    `bson:"objectType"`
	ObjectID   string    `bson:"objectId"`
	At         time.Time `bson:"at"`
	Changes    []Change  `bson:"changes"`
	Reason     *string   `bson:"reason"`
	Automatic  bool      `bson:"automatic"`
}

// IntakeRequest remembers a submission of another system, so a repeated one is
// recognized.
type IntakeRequest struct {
	ID          string    `bson:"_id"`
	System      string    `bson:"system"`
	RequestID   string    `bson:"requestId"`
	ContentHash string    `bson:"contentHash"`
	OrderID     string    `bson:"orderId"`
	CreatedAt   time.Time `bson:"createdAt"`
}

// Counter names; each counter numbers one kind of document.
const (
	CounterOrders        = "orders"
	CounterWorkOrders    = "workOrders"
	CounterOutsourceJobs = "outsourceJobs"
)

// ReserveNumbers takes n consecutive numbers from the counter and returns the
// first. Call it in the transaction that creates the documents, so that a
// failed creation takes no numbers.
func (s *Store) ReserveNumbers(ctx context.Context, counter string, n int) (int64, error) {
	var out struct {
		Seq int64 `bson:"seq"`
	}
	err := s.Counters().FindOneAndUpdate(ctx, bson.M{"_id": counter}, bson.M{"$inc": bson.M{"seq": int64(n)}},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&out)
	if err != nil {
		return 0, err
	}
	return out.Seq - int64(n) + 1, nil
}

// SaveWorkOrder writes a changed work order together with the events that
// describe the change, and returns it as stored. w holds the new content, with
// the Version and EventSeq as read: the write happens only if the version is
// still the same, otherwise it fails with ErrVersionConflict. Each event gets
// its id, sequence number and time here, the time being w.UpdatedAt. It must
// run in a transaction. Neither argument is modified, so the callback of a
// transaction may call it again.
func (s *Store) SaveWorkOrder(ctx context.Context, w WorkOrder, events ...WorkOrderEvent) (WorkOrder, error) {
	read := w.Version
	w.Version++
	docs := make([]WorkOrderEvent, len(events))
	for i, e := range events {
		w.EventSeq++
		e.ID, e.WorkOrderID, e.Seq, e.At = NewID(), w.ID, w.EventSeq, w.UpdatedAt
		if e.Changes == nil {
			e.Changes = []Change{}
		}
		docs[i] = e
	}
	res, err := s.WorkOrders().ReplaceOne(ctx, bson.M{"_id": w.ID, "version": read}, w)
	if err != nil {
		return WorkOrder{}, err
	}
	if res.MatchedCount == 0 {
		return WorkOrder{}, ErrVersionConflict
	}
	if len(docs) > 0 {
		if _, err := s.WorkOrderEvents().InsertMany(ctx, docs); err != nil {
			return WorkOrder{}, err
		}
	}
	return w, nil
}
