package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

// itemInput holds the fields of a new work order that both ways of ordering
// share. An omitted text is empty.
type itemInput struct {
	Quantity    *int    `json:"quantity"`
	DueDate     *string `json:"dueDate"`
	Note        string  `json:"note"`
	ProcessID   *string `json:"processId"`
	StockPartID *string `json:"stockPartId"`
	StockSpec   string  `json:"stockSpec"`
	StockSource string  `json:"stockSource"`
}

// check collects the format errors of an item; prefix is like "items[2].".
func (in *itemInput) check(fe *httpx.FieldErrors, prefix string) {
	fe.Add(quantityError(prefix+"quantity", in.Quantity))
	fe.Add(dateError(prefix+"dueDate", in.DueDate))
	fe.Add(maxLength(prefix+"note", in.Note, maxNote))
	if in.StockPartID != nil && *in.StockPartID == "" {
		fe.Add(fieldErr(prefix+"stockPartId", httpx.FieldInvalid, "Must be an id or null."))
	}
	fe.Add(httpx.CheckName(prefix+"stockSpec", in.StockSpec, 0, maxStockSpec))
	if in.StockPartID != nil && in.StockSpec != "" {
		fe.Add(fieldErr(prefix+"stockSpec", httpx.FieldInvalid, "Send either stockPartId or stockSpec, not both."))
	}
	fe.Add(httpx.CheckName(prefix+"stockSource", in.StockSource, 0, maxStockSource))
}

// itemCountError checks how many items a submission has.
func itemCountError(n int) *httpx.FieldError {
	switch {
	case n == 0:
		return fieldErr("items", httpx.FieldRequired, "At least one item is required.")
	case n > maxItems:
		return fieldErr("items", httpx.FieldTooLong, fmt.Sprintf("At most %d items.", maxItems))
	}
	return nil
}

func errStockCatalog() *httpx.APIError {
	return httpx.UpstreamUnavailable("No parts catalog is connected; describe the stock in stockSpec instead.")
}

func errProcessUnavailable(items []map[string]any) *httpx.APIError {
	return httpx.Conflict("process_unavailable", "A retired process cannot be chosen.").WithDetails("items", items)
}

// defaultWorkshop is the workshop of a submission that names none.
func (a *App) defaultWorkshop(ctx context.Context) (*store.Workshop, error) {
	var ws store.Workshop
	if err := a.Store.Workshops().FindOne(ctx, bson.M{"isDefault": true}).Decode(&ws); err != nil {
		return nil, fmt.Errorf("read the default workshop: %w", err)
	}
	return &ws, nil
}

// requestedWorkshop is the workshop a submission names by key, or the default
// one when key is nil.
func (a *App) requestedWorkshop(ctx context.Context, key *string) (*store.Workshop, error) {
	if key == nil {
		return a.defaultWorkshop(ctx)
	}
	var ws store.Workshop
	if err := a.Store.Workshops().FindOne(ctx, bson.M{"key": *key}).Decode(&ws); err != nil {
		if isNoDocs(err) {
			return nil, httpx.InvalidRequest("Invalid request.", *notFoundError("workshop", "No such workshop."))
		}
		return nil, err
	}
	return &ws, nil
}

// findProcess returns the process of the workshop, or nil.
func (a *App) findProcess(ctx context.Context, workshopID, id string) (*store.Process, error) {
	var p store.Process
	if err := a.Store.Processes().FindOne(ctx, bson.M{"_id": id, "workshopId": workshopID}).Decode(&p); err != nil {
		if isNoDocs(err) {
			return nil, nil
		}
		return nil, err
	}
	return &p, nil
}

// checkReferences looks up what the items refer to: unknown processes are 400,
// then retired ones 409; then, asking the parts catalog, the same for stock
// parts. itemIDs, when not nil, name the items in the details. It returns the
// stock parts the items name, by the id they name them with.
func (a *App) checkReferences(ctx context.Context, workshopID string, items []itemInput, itemIDs []string,
) (map[string]stockPart, error) {
	ids := map[string]bool{}
	for _, in := range items {
		if in.ProcessID != nil {
			ids[*in.ProcessID] = true
		}
	}
	ps, err := findByIDs[store.Process](ctx, a.Store.Processes(), ids)
	if err != nil {
		return nil, err
	}
	status := map[string]string{}
	for _, p := range ps {
		if p.WorkshopID == workshopID {
			status[p.ID] = p.Status
		}
	}
	detail := func(i int) map[string]any {
		d := map[string]any{"index": i}
		if itemIDs != nil {
			d["itemId"] = itemIDs[i]
		}
		return d
	}
	var fe httpx.FieldErrors
	var retired []map[string]any
	for i, in := range items {
		if in.ProcessID == nil {
			continue
		}
		switch status[*in.ProcessID] {
		case "":
			fe.Add(notFoundError(fmt.Sprintf("items[%d].processId", i), "No such process."))
		case store.ProcessRetired:
			retired = append(retired, detail(i))
		}
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	if len(retired) > 0 {
		return nil, errProcessUnavailable(retired)
	}

	stockIDs := map[string]bool{}
	for _, in := range items {
		if in.StockPartID != nil {
			stockIDs[*in.StockPartID] = true
		}
	}
	parts, err := a.stockParts(ctx, stockIDs)
	if err != nil {
		return nil, err
	}
	var inactive []map[string]any
	for i, in := range items {
		if in.StockPartID == nil {
			continue
		}
		part, ok := parts[*in.StockPartID]
		switch {
		case !ok:
			fe.Add(notFoundError(fmt.Sprintf("items[%d].stockPartId", i), "No such stock part."))
		case !part.Active:
			inactive = append(inactive, detail(i))
		}
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	if len(inactive) > 0 {
		return nil, errStockUnavailable(inactive)
	}
	return parts, nil
}

// submission is a new order with its work orders, not yet numbered.
type submission struct {
	order store.Order
	works []store.WorkOrder
	// actor made the submission, for the requester onBehalfOf when it is a
	// system.
	actor      string
	onBehalfOf *string
	// intake is set for a submission of another system.
	intake *store.IntakeRequest
}

// errReceived reports that the request id of a submission is already taken.
var errReceived = errors.New("api: the submission was already received")

func newOrder(workshopID, title, requesterID string, source store.OrderSource, t time.Time) store.Order {
	return store.Order{
		ID: store.NewID(), WorkshopID: workshopID, Title: title, Source: source, RequesterID: requesterID,
		Version: 1, CreatedAt: t, UpdatedAt: t,
	}
}

// add appends the work order for one item; in has passed its checks, and parts
// has the stock part it names.
func (s *submission) add(itemID *string, part store.Part, in itemInput, parts map[string]stockPart) {
	o := &s.order
	var stockID *string
	spec := in.StockSpec
	if in.StockPartID != nil {
		chosen := parts[*in.StockPartID]
		stockID, spec = &chosen.ID, chosen.Name
	}
	s.works = append(s.works, store.WorkOrder{
		ID: store.NewID(), WorkshopID: o.WorkshopID, OrderID: o.ID, Status: store.StatusSubmitted,
		Source: store.Source{System: o.Source.System, ProjectKey: o.Source.ProjectKey, ItemID: itemID, BomReleaseNo: o.Source.BomReleaseNo},
		Part:   part, Quantity: *in.Quantity, DueDate: in.DueDate, DueSort: store.DueSort(in.DueDate), Note: in.Note,
		RequesterID: o.RequesterID, Counts: store.ComputeCounts(*in.Quantity, 0, 0, 0, 0),
		ProcessID: in.ProcessID, StockPartID: stockID, StockSpec: spec, StockKey: store.StockKey(stockID, spec),
		StockSource: in.StockSource,
		Fulfillment: store.FulfillmentInHouse, Priority: store.PriorityNormal,
		Version: 1, EventSeq: 1, CreatedAt: o.CreatedAt, UpdatedAt: o.CreatedAt,
	})
}

// insert numbers and writes a submission in one transaction, and returns the
// order as written. The history names who made it.
func (a *App) insert(ctx context.Context, s submission) (store.Order, error) {
	var order store.Order
	err := a.Store.RunTxRetrying(ctx, func(ctx context.Context) error {
		if in := s.intake; in != nil {
			err := a.Store.IntakeRequests().FindOne(ctx, bson.M{"system": in.System, "requestId": in.RequestID}).Err()
			if err == nil {
				return errReceived
			}
			if !isNoDocs(err) {
				return err
			}
			if _, err := a.Store.IntakeRequests().InsertOne(ctx, in); err != nil {
				return err
			}
		}
		no, err := a.Store.ReserveNumbers(ctx, store.CounterOrders, 1)
		if err != nil {
			return err
		}
		first, err := a.Store.ReserveNumbers(ctx, store.CounterWorkOrders, len(s.works))
		if err != nil {
			return err
		}
		order = s.order
		order.No = no
		works := slices.Clone(s.works)
		events := make([]store.WorkOrderEvent, len(works))
		for i := range works {
			works[i].No = first + int64(i)
			events[i] = store.WorkOrderEvent{
				ID: store.NewID(), WorkOrderID: works[i].ID, Seq: works[i].EventSeq, Actor: s.actor, OnBehalfOf: s.onBehalfOf,
				Action: store.ActionCreate, ObjectType: store.ObjectWorkOrder, ObjectID: works[i].ID, At: order.CreatedAt,
				Changes: []store.Change{{Field: "status", From: nil, To: works[i].Status}},
			}
		}
		if _, err := a.Store.Orders().InsertOne(ctx, order); err != nil {
			return err
		}
		if _, err := a.Store.WorkOrders().InsertMany(ctx, works); err != nil {
			return err
		}
		_, err = a.Store.WorkOrderEvents().InsertMany(ctx, events)
		return err
	})
	return order, err
}
