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
		mux.HandleFunc("POST "+base+"close-short", a.handle(a.closeShortWorkOrder))
		mux.HandleFunc("POST "+base+"reopen", a.handle(a.reopenWorkOrder))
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
	// historyOnly keeps the reason out of the status reason.
	historyOnly bool
	// audit is the action of the audit record, empty for none.
	audit string
}

// perform changes the state, records it and answers with the work order.
func (a *App) perform(ctx context.Context, w http.ResponseWriter, acc *workOrderAccess, x action) error {
	from := acc.WorkOrder.Status
	x.next.Status = x.to
	// A status reason belongs to the status it was given for.
	x.next.StatusReason = x.reason
	if x.historyOnly {
		x.next.StatusReason = nil
	}
	changes := append([]store.Change{{Field: "status", From: from, To: x.to}}, x.changes...)
	jobID := x.next.OutsourceJobID
	// Work nobody has started leaves its outsource job when it is returned or
	// cancelled; started work stays in it.
	if jobID != nil && from == store.StatusAccepted && (x.to == store.StatusReturned || x.to == store.StatusCancelled) {
		changes = append(changes, detachWorkOrder(&x.next))
	}
	saved, err := a.saveChange(ctx, acc.Principal, jobID, x.next, x.name, changes, x.reason)
	if err != nil {
		return err
	}
	if x.audit != "" {
		a.auditWorkOrder(ctx, acc.Principal.Sub, x.audit, saved.ID, changes)
	}
	return a.writeWorkOrder(ctx, w, saved)
}

// auditWorkOrder writes the audit record of a state change of a work order.
func (a *App) auditWorkOrder(ctx context.Context, actor, action, id string, changes []store.Change) {
	entry := audit.Entry{Actor: actor, Action: action, ObjectType: store.ObjectWorkOrder, ObjectID: id}
	for _, c := range changes {
		entry.Changes = append(entry.Changes, audit.Change(c))
	}
	a.Audit.Log(ctx, entry)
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
	process, err := a.checkPatch(ctx, "", []store.WorkOrder{*wo}, &patch)
	if err != nil {
		return err
	}
	if wo.Status != store.StatusSubmitted {
		return errInvalidTransition()
	}
	if aerr := patchConflict(wo, &patch, process); aerr != nil {
		return aerr
	}
	if err := a.chooseStock(ctx, "", []store.WorkOrder{*wo}, &patch); err != nil {
		return err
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
	reason, aerr := decodeReason(w, r)
	if aerr != nil {
		return aerr
	}
	wo := acc.WorkOrder
	if wo.Status != store.StatusSubmitted && wo.Status != store.StatusAccepted {
		return errInvalidTransition()
	}
	return a.perform(r.Context(), w, acc, action{
		name: store.ActionReturn, next: *wo, to: store.StatusReturned, reason: reason, audit: "work_order_return",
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
	if next.Status != store.StatusAccepted {
		return errInvalidTransition()
	}
	changes, aerr := takeUp(&next, acc.Principal.Sub)
	if aerr != nil {
		return aerr
	}
	return a.perform(r.Context(), w, acc, action{name: store.ActionStart, next: next, to: store.StatusInProgress, changes: changes})
}

// takeUp checks that the work of wo, which is accepted, can start, and makes
// sub its assignee when there is none. It returns what else than the status
// changes.
func takeUp(wo *store.WorkOrder, sub string) ([]store.Change, *httpx.APIError) {
	switch {
	case wo.Fulfillment == store.FulfillmentOutsourced:
		return nil, httpx.Conflict("outsource_job_required", "Outsourced work is started through its outsource job.")
	case wo.ProcessID == nil:
		return nil, httpx.Conflict("process_required", "Choose a process before starting.")
	case wo.AssigneeID != nil:
		return nil, nil
	}
	wo.AssigneeID = &sub
	return []store.Change{{Field: "assigneeId", From: nil, To: sub}}, nil
}

// decodeReason reads a body whose reason is required.
func decodeReason(w http.ResponseWriter, r *http.Request) (*string, *httpx.APIError) {
	var in reasonBody
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return nil, aerr
	}
	if e := reasonError(in.Reason, true); e != nil {
		return nil, httpx.InvalidRequest("Invalid request.", *e)
	}
	return in.Reason, nil
}

// closeShortWorkOrder finishes work although too few parts passed.
func (a *App) closeShortWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.beginAction(r, (*workOrderAccess).manage)
	if err != nil {
		return err
	}
	reason, aerr := decodeReason(w, r)
	if aerr != nil {
		return aerr
	}
	next := *acc.WorkOrder
	switch {
	case next.Status != store.StatusInProgress:
		return errInvalidTransition()
	case next.Counts.AwaitingInspection > 0:
		return httpx.Conflict("inspection_pending", "Parts are still awaiting inspection.")
	}
	next.ClosedShort = true
	return a.perform(r.Context(), w, acc, action{
		name: store.ActionCloseShort, next: next, to: store.StatusCompleted, reason: reason,
		changes: []store.Change{{Field: "closedShort", From: false, To: true}}, audit: "work_order_close_short",
	})
}

func (a *App) reopenWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.beginAction(r, (*workOrderAccess).manage)
	if err != nil {
		return err
	}
	reason, aerr := decodeReason(w, r)
	if aerr != nil {
		return aerr
	}
	next := *acc.WorkOrder
	if next.Status != store.StatusCompleted || !next.ClosedShort {
		return errInvalidTransition()
	}
	next.ClosedShort = false
	return a.perform(r.Context(), w, acc, action{
		name: store.ActionReopen, next: next, to: store.StatusInProgress, reason: reason, historyOnly: true,
		changes: []store.Change{{Field: "closedShort", From: true, To: false}}, audit: "work_order_reopen",
	})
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
