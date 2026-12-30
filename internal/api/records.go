package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/work-orders/{id}/records"
		mux.HandleFunc("GET "+base, a.handle(a.listRecords))
		mux.HandleFunc("POST "+base, a.handle(a.createRecord))
		mux.HandleFunc("GET "+base+"/{recordId}", a.handle(a.getRecord))
		mux.HandleFunc("POST "+base+"/{recordId}/void", a.handle(a.voidRecord))
	})
}

type recordView struct {
	ID          string     `json:"id"`
	WorkOrderID string     `json:"workOrderId"`
	Kind        string     `json:"kind"`
	Quantity    *int       `json:"quantity"`
	Passed      *int       `json:"passed"`
	Rework      *int       `json:"rework"`
	Scrapped    *int       `json:"scrapped"`
	Note        string     `json:"note"`
	CreatedBy   actorView  `json:"createdBy"`
	CreatedAt   time.Time  `json:"createdAt"`
	VoidedBy    *actorView `json:"voidedBy"`
	VoidedAt    *time.Time `json:"voidedAt"`
	VoidReason  *string    `json:"voidReason"`
	// WorkOrder is the work order after a change, left out of reads.
	WorkOrder *workOrderView `json:"workOrder,omitempty"`
}

func newRecordView(rec *store.Record, us knownUsers) recordView {
	v := recordView{
		ID: rec.ID, WorkOrderID: rec.WorkOrderID, Kind: rec.Kind, Quantity: rec.Quantity,
		Passed: rec.Passed, Rework: rec.Rework, Scrapped: rec.Scrapped, Note: rec.Note,
		CreatedBy: us.actor(rec.CreatedByID), CreatedAt: rec.CreatedAt.UTC(), VoidReason: rec.VoidReason,
	}
	if rec.VoidedByID != nil {
		actor := us.actor(*rec.VoidedByID)
		v.VoidedBy = &actor
	}
	if rec.VoidedAt != nil {
		at := rec.VoidedAt.UTC()
		v.VoidedAt = &at
	}
	return v
}

// recordUsers are the people a record names.
func recordUsers(rec *store.Record) []string {
	ids := []string{rec.CreatedByID}
	if rec.VoidedByID != nil {
		ids = append(ids, *rec.VoidedByID)
	}
	return ids
}

// changedRecordView is a record together with its work order.
func (a *App) changedRecordView(ctx context.Context, rec *store.Record, wo store.WorkOrder) (recordView, error) {
	views, us, err := a.workOrderViews(ctx, []store.WorkOrder{wo}, nil, recordUsers(rec)...)
	if err != nil {
		return recordView{}, err
	}
	v := newRecordView(rec, us)
	v.WorkOrder = &views[0]
	return v, nil
}

// findRecord reads a record of the work order; one of another is not found.
func (a *App) findRecord(ctx context.Context, workOrderID, id string) (store.Record, error) {
	var rec store.Record
	err := a.Store.Records().FindOne(ctx, bson.M{"_id": id, "workOrderId": workOrderID}).Decode(&rec)
	if isNoDocs(err) {
		return rec, httpx.NotFound("Not found.")
	}
	return rec, err
}

func (a *App) listRecords(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	cur, err := a.Store.Records().Find(ctx, bson.M{"workOrderId": acc.WorkOrder.ID},
		options.Find().SetSort(bson.D{{Key: "seq", Value: 1}}))
	if err != nil {
		return err
	}
	var records []store.Record
	if err := cur.All(ctx, &records); err != nil {
		return err
	}
	var ids []string
	for i := range records {
		ids = append(ids, recordUsers(&records[i])...)
	}
	us := a.usersByID(ctx, ids...)
	out := make([]recordView, len(records))
	for i := range records {
		out[i] = newRecordView(&records[i], us)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

func (a *App) getRecord(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	rec, err := a.findRecord(ctx, acc.WorkOrder.ID, r.PathValue("recordId"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, newRecordView(&rec, a.usersByID(ctx, recordUsers(&rec)...)))
	return nil
}

// recordInput is the body of a new record of either kind.
type recordInput struct {
	Kind     *string       `json:"kind"`
	Quantity optional[int] `json:"quantity"`
	Passed   optional[int] `json:"passed"`
	Rework   optional[int] `json:"rework"`
	Scrapped optional[int] `json:"scrapped"`
	Note     string        `json:"note"`
}

// recordScope is what reporting a record of this kind needs.
func recordScope(kind string) authz.Scope {
	if kind == store.RecordInspection {
		return authz.WorkOrdersInspect
	}
	return authz.WorkOrdersProduce
}

func (in *recordInput) kindError() *httpx.FieldError {
	if in.Kind == nil {
		return fieldErr("kind", httpx.FieldRequired, "Field is required.")
	}
	return enumError("kind", *in.Kind, store.RecordProduction, store.RecordInspection)
}

// check validates the fields of a known kind.
func (in *recordInput) check() *httpx.APIError {
	var fe httpx.FieldErrors
	foreign := func(field string, o optional[int]) {
		if o.Set {
			fe.Add(fieldErr(field, httpx.FieldInvalid, "Not a field of this kind of record."))
		}
	}
	inspected := []struct {
		field string
		value optional[int]
	}{{"passed", in.Passed}, {"rework", in.Rework}, {"scrapped", in.Scrapped}}
	if *in.Kind == store.RecordProduction {
		fe.Add(quantityError("quantity", in.Quantity.Value))
		for _, f := range inspected {
			foreign(f.field, f.value)
		}
	} else {
		foreign("quantity", in.Quantity)
		total, valid := 0, true
		for _, f := range inspected {
			switch v := f.value.Value; {
			case v == nil:
				fe.Add(fieldErr(f.field, httpx.FieldRequired, "Field is required."))
				valid = false
			case *v < 0 || *v > maxQuantity:
				fe.Add(fieldErr(f.field, httpx.FieldOutOfRange, fmt.Sprintf("Must be between 0 and %d.", maxQuantity)))
				valid = false
			default:
				total += *v
			}
		}
		if valid && total == 0 {
			fe.Add(fieldErr("passed", httpx.FieldOutOfRange, "passed, rework and scrapped must add up to at least 1."))
		}
	}
	fe.Add(maxLength("note", in.Note, maxNote))
	return fe.Err()
}

// recordFields are the content of a record, for histories.
func recordFields(rec *store.Record) []store.Change {
	out := []store.Change{{Field: "kind", To: rec.Kind}}
	for _, f := range []struct {
		name  string
		value *int
	}{{"quantity", rec.Quantity}, {"passed", rec.Passed}, {"rework", rec.Rework}, {"scrapped", rec.Scrapped}} {
		if f.value != nil {
			out = append(out, store.Change{Field: f.name, To: *f.value})
		}
	}
	if rec.Note != "" {
		out = append(out, store.Change{Field: "note", To: rec.Note})
	}
	return out
}

// removedFields are recordFields of a record that no longer counts.
func removedFields(rec *store.Record) []store.Change {
	out := recordFields(rec)
	for i := range out {
		out[i].From, out[i].To = out[i].To, nil
	}
	return out
}

// count adds a record to the counts of wo, or with sign -1 takes it out again.
// It refuses to leave a negative number of parts awaiting inspection.
func count(wo *store.WorkOrder, rec *store.Record, sign int) *httpx.APIError {
	n := func(p *int) int {
		if p == nil {
			return 0
		}
		return sign * *p
	}
	c := wo.Counts
	next := store.ComputeCounts(wo.Quantity, c.Produced+n(rec.Quantity), c.Passed+n(rec.Passed),
		c.Rework+n(rec.Rework), c.Scrapped+n(rec.Scrapped))
	if next.AwaitingInspection < 0 {
		return httpx.Conflict("exceeds_awaiting", "More parts would be inspected than were produced.")
	}
	wo.Counts = next
	return nil
}

// settle completes work that has enough good parts and none left to inspect,
// and resumes work completed that way which no longer does. It returns the
// events of the change, none when the state stays.
func settle(wo *store.WorkOrder, actor string) []store.WorkOrderEvent {
	done := wo.Counts.Passed >= wo.Quantity && wo.Counts.AwaitingInspection == 0
	var name, to string
	switch {
	case wo.Status == store.StatusInProgress && done:
		name, to = store.ActionComplete, store.StatusCompleted
	case wo.Status == store.StatusCompleted && !wo.ClosedShort && !done:
		name, to = store.ActionResume, store.StatusInProgress
	default:
		return nil
	}
	e := automaticEvent(wo.ID, actor, name, []store.Change{{Field: "status", From: wo.Status, To: to}})
	wo.Status = to
	return []store.WorkOrderEvent{e}
}

func automaticEvent(workOrderID, actor, name string, changes []store.Change) store.WorkOrderEvent {
	return store.WorkOrderEvent{
		Actor: actor, Action: name, ObjectType: store.ObjectWorkOrder, ObjectID: workOrderID,
		Changes: changes, Automatic: true,
	}
}

// readWorkOrder reads a work order again, inside a transaction.
func (a *App) readWorkOrder(ctx context.Context, id string) (store.WorkOrder, error) {
	var wo store.WorkOrder
	err := a.Store.WorkOrders().FindOne(ctx, bson.M{"_id": id}).Decode(&wo)
	return wo, err
}

// mayReport reports whether g allows a record of this kind for wo. Whoever
// manages outsourced work may also record what arrived from the vendor.
func mayReport(g authz.Grant, kind string, wo *store.WorkOrder) bool {
	return g.Has(recordScope(kind)) || kind == store.RecordProduction &&
		wo.Fulfillment == store.FulfillmentOutsourced && g.Has(authz.WorkOrdersManage)
}

// addRecord adds rec to wo, which was read in the transaction of ctx: it sets
// the sequence number and time of rec, starts accepted work, counts, and writes
// the work order, its events and the record. It returns the work order as
// stored. The outsource job of wo, if any, is for the caller to lock and settle.
func (a *App) addRecord(ctx context.Context, wo store.WorkOrder, rec *store.Record, sub string, t time.Time,
) (store.WorkOrder, error) {
	accepted := wo.Status == store.StatusAccepted && rec.Kind == store.RecordProduction
	if !accepted && wo.Status != store.StatusInProgress {
		return store.WorkOrder{}, errInvalidTransition()
	}
	rec.Seq, rec.CreatedAt = wo.EventSeq+1, t
	events := []store.WorkOrderEvent{{
		Actor: sub, Action: store.ActionRecordAdd, ObjectType: store.ObjectWorkOrderRecord, ObjectID: rec.ID,
		Changes: recordFields(rec),
	}}
	// The first production record starts the work.
	if accepted {
		changes, aerr := takeUp(&wo, sub)
		if aerr != nil {
			return store.WorkOrder{}, aerr
		}
		changes = append([]store.Change{{Field: "status", From: wo.Status, To: store.StatusInProgress}}, changes...)
		wo.Status = store.StatusInProgress
		events = append(events, automaticEvent(wo.ID, sub, store.ActionStart, changes))
	}
	if aerr := count(&wo, rec, 1); aerr != nil {
		return store.WorkOrder{}, aerr
	}
	events = append(events, settle(&wo, sub)...)
	wo.UpdatedAt = t
	saved, err := a.Store.SaveWorkOrder(ctx, wo, events...)
	if err != nil {
		return store.WorkOrder{}, err
	}
	_, err = a.Store.Records().InsertOne(ctx, *rec)
	return saved, err
}

// createRecord takes no If-Match, so that people reporting at the same time do
// not block each other: everything is checked against what the transaction
// reads.
func (a *App) createRecord(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	var in recordInput
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	// The permission needed depends on the kind.
	if e := in.kindError(); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	if !mayReport(acc.Grant, *in.Kind, acc.WorkOrder) {
		return errForbidden()
	}
	if aerr := in.check(); aerr != nil {
		return aerr
	}

	ctx, sub := r.Context(), acc.Principal.Sub
	draft := store.Record{
		ID: store.NewID(), WorkOrderID: acc.WorkOrder.ID, Kind: *in.Kind, Note: in.Note, CreatedByID: sub,
		Quantity: in.Quantity.Value, Passed: in.Passed.Value, Rework: in.Rework.Value, Scrapped: in.Scrapped.Value,
	}
	var rec store.Record
	var saved store.WorkOrder
	err = a.Store.RunTxRetrying(ctx, func(ctx context.Context) error {
		wo, err := a.readWorkOrder(ctx, draft.WorkOrderID)
		if err != nil {
			return err
		}
		if !mayReport(acc.Grant, draft.Kind, &wo) {
			return errForbidden()
		}
		// The job is locked after the work order was read, which is as good as
		// before: the transaction reads one snapshot, so a change of the job or
		// its work orders committed since then makes the lock or a write fail,
		// and the callback runs again.
		var job store.OutsourceJob
		if wo.OutsourceJobID != nil {
			if job, err = a.Store.LockOutsourceJob(ctx, *wo.OutsourceJobID); err != nil {
				return err
			}
		}
		t := now()
		rec = draft
		if saved, err = a.addRecord(ctx, wo, &rec, sub, t); err != nil || wo.OutsourceJobID == nil {
			return err
		}
		_, err = a.settleJob(ctx, job, sub, t)
		return err
	})
	if err != nil {
		return err
	}
	v, err := a.changedRecordView(ctx, &rec, saved)
	if err != nil {
		return err
	}
	// A record has no version; the ETag is that of its work order.
	writeCreated(w, apiPrefix+"/work-orders/"+saved.ID+"/records/"+rec.ID, saved.Version, v)
	return nil
}

// voidRecord takes the If-Match of the work order.
func (a *App) voidRecord(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	ctx, sub := r.Context(), acc.Principal.Sub
	found, err := a.findRecord(ctx, acc.WorkOrder.ID, r.PathValue("recordId"))
	if err != nil {
		return err
	}
	if !acc.manage() && (found.CreatedByID != sub || !acc.Grant.Has(recordScope(found.Kind))) {
		return errForbidden()
	}
	if aerr := httpx.CheckIfMatch(r, acc.WorkOrder.Version); aerr != nil {
		return aerr
	}
	reason, aerr := decodeReason(w, r)
	if aerr != nil {
		return aerr
	}

	var rec store.Record
	var saved store.WorkOrder
	var voided bool
	// Work that joins or leaves a job gets a new version, so the If-Match check
	// inside covers a job id that changed since this read.
	run := a.Store.RunTx
	if acc.WorkOrder.OutsourceJobID != nil {
		run = a.Store.RunTxRetrying
	}
	err = run(ctx, func(ctx context.Context) error {
		voided = false
		wo, err := a.readWorkOrder(ctx, found.WorkOrderID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, wo.Version); aerr != nil {
			return aerr
		}
		if rec, err = a.findRecord(ctx, wo.ID, found.ID); err != nil {
			return err
		}
		if rec.VoidedByID != nil {
			saved = wo
			return nil
		}
		open := wo.Status == store.StatusInProgress || wo.Status == store.StatusCompleted && !wo.ClosedShort
		if !open {
			return errInvalidTransition()
		}
		// Locking after the reads is safe for the reason given in createRecord.
		var job store.OutsourceJob
		if wo.OutsourceJobID != nil {
			if job, err = a.Store.LockOutsourceJob(ctx, *wo.OutsourceJobID); err != nil {
				return err
			}
		}
		if aerr := count(&wo, &rec, -1); aerr != nil {
			return aerr
		}
		t := now()
		rec.VoidedByID, rec.VoidedAt, rec.VoidReason = &sub, &t, reason
		events := []store.WorkOrderEvent{{
			Actor: sub, Action: store.ActionRecordVoid, ObjectType: store.ObjectWorkOrderRecord, ObjectID: rec.ID,
			Changes: removedFields(&rec), Reason: reason,
		}}
		events = append(events, settle(&wo, sub)...)
		wo.UpdatedAt = t
		if saved, err = a.Store.SaveWorkOrder(ctx, wo, events...); err != nil {
			return err
		}
		voided = true
		if _, err = a.Store.Records().ReplaceOne(ctx, bson.M{"_id": rec.ID}, rec); err != nil || wo.OutsourceJobID == nil {
			return err
		}
		_, err = a.settleJob(ctx, job, sub, t)
		return err
	})
	if err != nil {
		return err
	}
	if voided {
		entry := audit.Entry{
			Actor: sub, Action: "work_order_record_void", ObjectType: store.ObjectWorkOrderRecord, ObjectID: rec.ID,
		}
		for _, c := range removedFields(&rec) {
			entry.Changes = append(entry.Changes, audit.Change(c))
		}
		a.Audit.Log(ctx, entry)
	}
	v, err := a.changedRecordView(ctx, &rec, saved)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, saved.Version, v)
	return nil
}
