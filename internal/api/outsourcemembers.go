package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("POST "+apiPrefix+"/outsource-jobs/{id}/work-orders", a.handle(a.changeJobWorkOrders))
	})
}

// memberChange is the history entry of a work order joining or leaving a job.
func memberChange(from, to any) store.Change {
	return store.Change{Field: "workOrderIds", From: from, To: to}
}

// detachWorkOrder takes wo, which is in a job, out of it and returns the change
// for its history.
func detachWorkOrder(wo *store.WorkOrder) store.Change {
	change := store.Change{Field: "outsourceJobId", From: value(wo.OutsourceJobID), To: nil}
	wo.OutsourceJobID = nil
	return change
}

// namedWorkOrders reads the work orders a request field names, in its order.
// It adds to fe those that are not of the workshop and the ids that are in seen
// already, and records the others there.
func (a *App) namedWorkOrders(ctx context.Context, workshopID string, ids []string, field string,
	seen map[string]bool, fe *httpx.FieldErrors,
) ([]store.WorkOrder, error) {
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[id] = true
	}
	found, err := findByIDs[store.WorkOrder](ctx, a.Store.WorkOrders(), wanted)
	if err != nil {
		return nil, err
	}
	byID := map[string]store.WorkOrder{}
	for _, wo := range found {
		if wo.WorkshopID == workshopID {
			byID[wo.ID] = wo
		}
	}
	var out []store.WorkOrder
	for i, id := range ids {
		name := fmt.Sprintf("%s[%d]", field, i)
		wo, ok := byID[id]
		switch {
		case seen[id]:
			fe.Add(fieldErr(name, httpx.FieldDuplicate, "The work order is named more than once."))
		case !ok:
			fe.Add(notFoundError(name, "No such work order."))
		default:
			out = append(out, wo)
		}
		seen[id] = true
	}
	return out, nil
}

// addToJob puts the named work orders into the job; those in it already stay as
// they are. It must run in a transaction. It writes the work orders and returns
// the changes for the history of the job, which the caller saves. field names
// the request field in errors.
func (a *App) addToJob(ctx context.Context, job *store.OutsourceJob, ids []string, field, sub string,
	t time.Time,
) ([]store.Change, error) {
	var fe httpx.FieldErrors
	named, err := a.namedWorkOrders(ctx, job.WorkshopID, ids, field, map[string]bool{}, &fe)
	if err != nil {
		return nil, err
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	var added []store.WorkOrder
	var blocked []map[string]any
	for _, wo := range named {
		switch {
		case wo.OutsourceJobID != nil && *wo.OutsourceJobID == job.ID:
		case wo.Status != store.StatusAccepted || wo.OutsourceJobID != nil:
			blocked = append(blocked, map[string]any{"id": wo.ID, "code": "invalid_transition"})
		default:
			added = append(added, wo)
		}
	}
	if len(blocked) > 0 {
		return nil, errInvalidTransition().WithDetails("items", blocked)
	}
	if len(added) == 0 {
		return nil, nil
	}
	members, err := a.jobWorkOrders(ctx, job.ID)
	if err != nil {
		return nil, err
	}
	if len(members)+len(added) > maxItems {
		return nil, httpx.Conflict("invalid_transition", fmt.Sprintf("A job holds at most %d work orders.", maxItems))
	}
	changes := make([]store.Change, 0, len(added))
	for _, wo := range added {
		var own []store.Change
		if wo.Fulfillment != store.FulfillmentOutsourced {
			own = append(own, store.Change{Field: "fulfillment", From: wo.Fulfillment, To: store.FulfillmentOutsourced})
			wo.Fulfillment = store.FulfillmentOutsourced
		}
		own = append(own, store.Change{Field: "outsourceJobId", From: nil, To: job.ID})
		id := job.ID
		wo.OutsourceJobID = &id
		wo.UpdatedAt = t
		if _, err := a.Store.SaveWorkOrder(ctx, wo, automaticEvent(wo.ID, sub, store.ActionUpdate, own)); err != nil {
			return nil, err
		}
		changes = append(changes, memberChange(nil, wo.ID))
	}
	return changes, nil
}

// beginJobChange authorizes a change of a job and checks If-Match, before the
// body is read; allowed decides the permission.
func (a *App) beginJobChange(r *http.Request, allowed func(*outsourceJobAccess) bool) (*outsourceJobAccess, error) {
	acc, err := a.outsourceJobAccess(r)
	if err != nil {
		return nil, err
	}
	if !allowed(acc) {
		return nil, errForbidden()
	}
	if aerr := httpx.CheckIfMatch(r, acc.Job.Version); aerr != nil {
		return nil, aerr
	}
	return acc, nil
}

// jobChange decides a change from the job as read in the transaction, writes
// the work orders it affects and returns the event of the job, nil when nothing
// changes.
type jobChange func(ctx context.Context, job *store.OutsourceJob, sub string, t time.Time) (*store.OutsourceJobEvent, error)

// changeJob runs a change of the job under its lock and If-Match, and saves the
// job when something changed. It returns the job as stored and the event.
func (a *App) changeJob(r *http.Request, acc *outsourceJobAccess, change jobChange) (store.OutsourceJob, *store.OutsourceJobEvent, error) {
	var saved store.OutsourceJob
	var event *store.OutsourceJobEvent
	err := a.Store.RunTxRetrying(r.Context(), func(ctx context.Context) error {
		job, err := a.Store.LockOutsourceJob(ctx, acc.Job.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, job.Version); aerr != nil {
			return aerr
		}
		t, sub := now(), acc.Principal.Sub
		if event, err = change(ctx, &job, sub, t); err != nil || event == nil {
			saved = job
			return err
		}
		event.Actor = sub
		job.UpdatedAt = t
		saved, err = a.Store.SaveOutsourceJob(ctx, job, *event)
		return err
	})
	return saved, event, err
}

// membersInput is the body of a change of the work orders of a job.
type membersInput struct {
	Add    optional[[]string] `json:"add"`
	Remove optional[[]string] `json:"remove"`
}

// lists checks the form of the body and returns what it names.
func (in *membersInput) lists() (add, remove []string, aerr *httpx.APIError) {
	var fe httpx.FieldErrors
	list := func(field string, o optional[[]string]) []string {
		switch {
		case !o.Set:
			return nil
		case o.Value == nil:
			fe.Add(nullError(field))
			return nil
		case len(*o.Value) > maxItems:
			fe.Add(fieldErr(field, httpx.FieldTooLong, fmt.Sprintf("At most %d work orders.", maxItems)))
		}
		return *o.Value
	}
	add, remove = list("add", in.Add), list("remove", in.Remove)
	return add, remove, fe.Err()
}

func (a *App) changeJobWorkOrders(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.beginJobChange(r, (*outsourceJobAccess).manage)
	if err != nil {
		return err
	}
	var in membersInput
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	add, remove, aerr := in.lists()
	if aerr != nil {
		return aerr
	}
	ctx := r.Context()
	saved, _, err := a.changeJob(r, acc, func(ctx context.Context, job *store.OutsourceJob, sub string, t time.Time) (*store.OutsourceJobEvent, error) {
		return a.changeMembers(ctx, job, add, remove, sub, t)
	})
	if err != nil {
		return err
	}
	return a.writeOutsourceJob(ctx, w, saved)
}

// changeMembers is the jobChange that adds and removes work orders.
func (a *App) changeMembers(ctx context.Context, job *store.OutsourceJob, add, remove []string, sub string,
	t time.Time,
) (*store.OutsourceJobEvent, error) {
	// Both lists are checked first, so that one answer names every bad id.
	var fe httpx.FieldErrors
	seen := map[string]bool{}
	adding, err := a.namedWorkOrders(ctx, job.WorkshopID, add, "add", seen, &fe)
	if err != nil {
		return nil, err
	}
	removing, err := a.namedWorkOrders(ctx, job.WorkshopID, remove, "remove", seen, &fe)
	if err != nil {
		return nil, err
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	member := func(wo store.WorkOrder) bool { return wo.OutsourceJobID != nil && *wo.OutsourceJobID == job.ID }
	var leaving []store.WorkOrder
	for _, wo := range removing {
		if member(wo) {
			leaving = append(leaving, wo)
		}
	}
	joins := slices.ContainsFunc(adding, func(wo store.WorkOrder) bool { return !member(wo) })
	if !joins && len(leaving) == 0 {
		return nil, nil
	}
	if isConfirmed(job.Stage) || isJobOver(job.Stage) {
		return nil, errInvalidTransition()
	}
	// Removals come first, so that they make room for the additions.
	var changes []store.Change
	for _, wo := range leaving {
		own := detachWorkOrder(&wo)
		wo.UpdatedAt = t
		if _, err := a.Store.SaveWorkOrder(ctx, wo, automaticEvent(wo.ID, sub, store.ActionUpdate, []store.Change{own})); err != nil {
			return nil, err
		}
		changes = append(changes, memberChange(wo.ID, nil))
	}
	added, err := a.addToJob(ctx, job, add, "add", sub, t)
	if err != nil {
		return nil, err
	}
	return &store.OutsourceJobEvent{Action: store.ActionUpdateWorkOrders, Changes: append(changes, added...)}, nil
}
