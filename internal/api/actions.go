package api

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/work-orders/{id}/"
		mux.HandleFunc("POST "+base+"accept", a.handle(a.acceptWorkOrder))
		mux.HandleFunc("POST "+base+"return", a.handle(a.returnWorkOrder))
		mux.HandleFunc("POST "+base+"resubmit", a.handle(a.resubmitWorkOrder))
		mux.HandleFunc("POST "+base+"start", a.handle(a.startWorkOrder))
		mux.HandleFunc("POST "+base+"cancel", a.handle(a.cancelWorkOrder))
	})
}

func errInvalidTransition() *httpx.APIError {
	return httpx.Conflict("invalid_transition", "This is not possible in the current state of the work order.")
}

// action is one state change of a work order.
type action struct {
	name string
	// next is the content the work order gets, apart from status and reason,
	// and changes is how it differs from what was read.
	next    store.WorkOrder
	to      string
	changes []store.Change
	reason  *string
	// audit is the action of the audit record, empty for none.
	audit string
}

// perform changes the state, records it and answers with the work order.
func (a *App) perform(ctx context.Context, w http.ResponseWriter, acc *workOrderAccess, x action) error {
	from := acc.WorkOrder.Status
	x.next.Status = x.to
	// A status reason belongs to the status it was given for.
	x.next.StatusReason = x.reason
	changes := append([]store.Change{{Field: "status", From: from, To: x.to}}, x.changes...)
	saved, err := a.saveChange(ctx, acc.Principal, x.next, x.name, changes, x.reason)
	if err != nil {
		return err
	}
	if x.audit != "" {
		entry := audit.Entry{Actor: acc.Principal.Sub, Action: x.audit, ObjectType: store.ObjectWorkOrder, ObjectID: saved.ID}
		for _, c := range changes {
			entry.Changes = append(entry.Changes, audit.Change(c))
		}
		a.Audit.Log(ctx, entry)
	}
	return a.writeWorkOrder(ctx, w, saved)
}

// beginAction authorizes a state change and checks If-Match; allowed decides
// the permission.
func (a *App) beginAction(r *http.Request, allowed func(*workOrderAccess) bool) (*workOrderAccess, error) {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return nil, err
	}
	if !allowed(acc) {
		return nil, errForbidden()
	}
	if aerr := httpx.CheckIfMatch(r, acc.WorkOrder.Version); aerr != nil {
		return nil, aerr
	}
	return acc, nil
}

func (a *App) acceptWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	var in managedFields
	if aerr := decodeOptionalJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if !acc.manage() {
		return errForbidden()
	}
	ctx, wo := r.Context(), acc.WorkOrder
	if aerr := httpx.CheckIfMatch(r, wo.Version); aerr != nil {
		return aerr
	}
	patch := workOrderPatch{managedFields: in}
	process, err := a.checkPatch(ctx, wo, &patch)
	if err != nil {
		return err
	}
	if wo.Status != store.StatusSubmitted {
		return errInvalidTransition()
	}
	if aerr := patchConflict(wo, &patch, process); aerr != nil {
		return aerr
	}
	next, changes := patch.apply(*wo)
	return a.perform(ctx, w, acc, action{
		name: store.ActionAccept, next: next, to: store.StatusAccepted, changes: changes, audit: "work_order_accept",
	})
}

type reasonBody struct {
	Reason *string `json:"reason"`
}

// reasonError checks a reason; a blank one counts as missing.
func reasonError(reason *string, required bool) *httpx.FieldError {
	switch {
	case reason == nil && !required:
		return nil
	case reason == nil || strings.TrimSpace(*reason) == "":
		return fieldErr("reason", httpx.FieldRequired, "A reason is required.")
	}
	return maxLength("reason", *reason, maxReason)
}

func (a *App) returnWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.beginAction(r, (*workOrderAccess).manage)
	if err != nil {
		return err
	}
	var in reasonBody
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if e := reasonError(in.Reason, true); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	wo := acc.WorkOrder
	if wo.Status != store.StatusSubmitted && wo.Status != store.StatusAccepted {
		return errInvalidTransition()
	}
	return a.perform(r.Context(), w, acc, action{
		name: store.ActionReturn, next: *wo, to: store.StatusReturned, reason: in.Reason, audit: "work_order_return",
	})
}

func (a *App) resubmitWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.beginAction(r, func(x *workOrderAccess) bool { return x.requester() || x.manage() })
	if err != nil {
		return err
	}
	wo := acc.WorkOrder
	if wo.Status != store.StatusReturned {
		return errInvalidTransition()
	}
	return a.perform(r.Context(), w, acc, action{name: store.ActionResubmit, next: *wo, to: store.StatusSubmitted})
}

func (a *App) startWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.beginAction(r, func(x *workOrderAccess) bool { return x.Grant.Has(authz.WorkOrdersProduce) })
	if err != nil {
		return err
	}
	next := *acc.WorkOrder
	switch {
	case next.Status != store.StatusAccepted:
		return errInvalidTransition()
	case next.Fulfillment == store.FulfillmentOutsourced:
		return httpx.Conflict("outsource_job_required", "Outsourced work is started through its outsource job.")
	case next.ProcessID == nil:
		return httpx.Conflict("process_required", "Choose a process before starting.")
	}
	var changes []store.Change
	if next.AssigneeID == nil {
		next.AssigneeID = &acc.Principal.Sub
		changes = []store.Change{{Field: "assigneeId", From: nil, To: acc.Principal.Sub}}
	}
	return a.perform(r.Context(), w, acc, action{name: store.ActionStart, next: next, to: store.StatusInProgress, changes: changes})
}

func (a *App) cancelWorkOrder(w http.ResponseWriter, r *http.Request) error {
	// A requester may cancel only until the work is accepted. For finished work
	// there is nothing to allow, so the answer is about the state.
	acc, err := a.beginAction(r, func(x *workOrderAccess) bool {
		started := []string{store.StatusAccepted, store.StatusInProgress}
		return x.manage() || x.requester() && !slices.Contains(started, x.WorkOrder.Status)
	})
	if err != nil {
		return err
	}
	var in reasonBody
	if aerr := decodeOptionalJSON(w, r, &in); aerr != nil {
		return aerr
	}
	wo := acc.WorkOrder
	required := wo.Status == store.StatusAccepted || wo.Status == store.StatusInProgress
	if e := reasonError(in.Reason, required); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	if isFinished(wo.Status) {
		return errInvalidTransition()
	}
	return a.perform(r.Context(), w, acc, action{
		name: store.ActionCancel, next: *wo, to: store.StatusCancelled, reason: in.Reason, audit: "work_order_cancel",
	})
}
