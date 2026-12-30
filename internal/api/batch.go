package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/work-orders/"
		mux.HandleFunc("POST "+base+"batch-accept", a.handle(a.batchAcceptWorkOrders))
		mux.HandleFunc("POST "+base+"batch-update", a.handle(a.batchUpdateWorkOrders))
	})
}

// batchItem names a work order and the version the caller has read.
type batchItem struct {
	ID      string `json:"id"`
	Version *int64 `json:"version"`
}

// batchSet is what a batch can set on every work order. It is narrower than
// managedFields: how work is made is decided one work order at a time.
type batchSet struct {
	ProcessID   optional[string] `json:"processId"`
	StockPartID optional[string] `json:"stockPartId"`
	StockSpec   optional[string] `json:"stockSpec"`
	StockSource optional[string] `json:"stockSource"`
	Machine     optional[string] `json:"machine"`
	AssigneeID  optional[string] `json:"assigneeId"`
	Priority    optional[string] `json:"priority"`
}

func (s batchSet) patch() workOrderPatch {
	return workOrderPatch{managedFields: managedFields{
		ProcessID: s.ProcessID, StockPartID: s.StockPartID, StockSpec: s.StockSpec, StockSource: s.StockSource,
		Machine: s.Machine, AssigneeID: s.AssigneeID, Priority: s.Priority,
	}}
}

type batchInput struct {
	Items []batchItem `json:"items"`
	Set   *batchSet   `json:"set"`
}

// check finds what is wrong with the form of the body.
func (in *batchInput) check(setRequired bool) *httpx.APIError {
	var fe httpx.FieldErrors
	fe.Add(itemCountError(len(in.Items)))
	if len(in.Items) <= maxItems {
		seen := map[string]bool{}
		for i, item := range in.Items {
			field := fmt.Sprintf("items[%d].id", i)
			switch {
			case item.ID == "":
				fe.Add(fieldErr(field, httpx.FieldRequired, "Field is required."))
			case seen[item.ID]:
				fe.Add(fieldErr(field, httpx.FieldDuplicate, "The work order is named more than once."))
			}
			seen[item.ID] = true
		}
	}
	if setRequired && (in.Set == nil || *in.Set == batchSet{}) {
		fe.Add(fieldErr("set", httpx.FieldRequired, "At least one field is required."))
	}
	return fe.Err()
}

func (a *App) batchAcceptWorkOrders(w http.ResponseWriter, r *http.Request) error {
	return a.batchChange(w, r, store.ActionAccept)
}

func (a *App) batchUpdateWorkOrders(w http.ResponseWriter, r *http.Request) error {
	return a.batchChange(w, r, store.ActionUpdate)
}

// batchChange accepts or updates several work orders, all of them or none.
// action is store.ActionAccept or store.ActionUpdate.
func (a *App) batchChange(w http.ResponseWriter, r *http.Request, action string) error {
	p, err := a.authenticateFor(r, authz.WorkOrdersManage)
	if err != nil {
		return err
	}
	var in batchInput
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	accept := action == store.ActionAccept
	if aerr := in.check(!accept); aerr != nil {
		return aerr
	}
	ctx := r.Context()
	wos, err := a.batchWorkOrders(ctx, in.Items)
	if err != nil {
		return err
	}
	workshops := make([]string, len(wos))
	for i := range wos {
		workshops[i] = wos[i].WorkshopID
	}
	grants, err := a.Authorizer.Grants(ctx, p, workshops)
	if err != nil {
		return err
	}
	for _, id := range workshops {
		if !grants[id].Has(authz.WorkOrdersManage) {
			return errForbidden()
		}
	}
	var patch workOrderPatch
	if in.Set != nil {
		patch = in.Set.patch()
	}
	process, err := a.checkPatch(ctx, "set.", wos, &patch)
	if err != nil {
		return err
	}
	if aerr := batchProblems(in.Items, wos, accept, &patch, process); aerr != nil {
		return aerr
	}
	if err := a.chooseStock(ctx, "set.", wos, &patch); err != nil {
		// Every problem item of a batch carries its code.
		var aerr *httpx.APIError
		if errors.As(err, &aerr) && aerr.Status == http.StatusConflict {
			if items, ok := aerr.Details["items"].([]map[string]any); ok {
				for _, item := range items {
					item["code"] = aerr.Code
				}
			}
		}
		return err
	}

	// out is what the answer shows; a work order with no changes stays as read.
	out := make([]store.WorkOrder, len(wos))
	next := make([]store.WorkOrder, len(wos))
	changes := make([][]store.Change, len(wos))
	write := false
	for i := range wos {
		out[i] = wos[i]
		next[i], changes[i] = patch.apply(wos[i])
		if accept {
			status := store.Change{Field: "status", From: wos[i].Status, To: store.StatusAccepted}
			changes[i] = append([]store.Change{status}, changes[i]...)
			next[i].Status, next[i].StatusReason = store.StatusAccepted, nil
		}
		write = write || len(changes[i]) > 0
	}
	if write {
		// Neither status nor counts of work in an outsource job can change here,
		// so no job is touched.
		err := a.Store.RunTx(ctx, func(ctx context.Context) error {
			t := now()
			for i, wo := range next {
				if len(changes[i]) == 0 {
					continue
				}
				wo.UpdatedAt = t
				saved, err := a.Store.SaveWorkOrder(ctx, wo, store.WorkOrderEvent{
					Actor: p.Sub, Action: action, ObjectType: store.ObjectWorkOrder, ObjectID: wo.ID,
					Changes: changes[i],
				})
				if err != nil {
					return err
				}
				out[i] = saved
			}
			return nil
		})
		if errors.Is(err, store.ErrVersionConflict) {
			return a.batchVersionConflict(ctx, wos)
		}
		if err != nil {
			return err
		}
	}
	if accept {
		for i := range out {
			a.auditWorkOrder(ctx, p.Sub, "work_order_accept", out[i].ID, changes[i])
		}
	}
	views, _, err := a.workOrderViews(ctx, out, nil)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(views, ""))
	return nil
}

// batchWorkOrders reads the work orders of the items, in their order.
func (a *App) batchWorkOrders(ctx context.Context, items []batchItem) ([]store.WorkOrder, error) {
	ids := map[string]bool{}
	for _, item := range items {
		ids[item.ID] = true
	}
	found, err := findByIDs[store.WorkOrder](ctx, a.Store.WorkOrders(), ids)
	if err != nil {
		return nil, err
	}
	byID := map[string]store.WorkOrder{}
	for _, wo := range found {
		byID[wo.ID] = wo
	}
	var fe httpx.FieldErrors
	out := make([]store.WorkOrder, len(items))
	for i, item := range items {
		wo, ok := byID[item.ID]
		if !ok {
			fe.Add(notFoundError(fmt.Sprintf("items[%d].id", i), "No such work order."))
		}
		out[i] = wo
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	return out, nil
}

// batchProblem is what keeps one work order out of a batch, nil when nothing
// does. Only the first problem counts.
func batchProblem(item batchItem, wo *store.WorkOrder, accept bool, p *workOrderPatch, process *store.Process) *httpx.APIError {
	switch {
	case item.Version == nil:
		return httpx.NewError(http.StatusPreconditionRequired, "if_match_required", "Every item needs the version that was read.")
	case *item.Version != wo.Version:
		return httpx.VersionConflict()
	case accept && wo.Status != store.StatusSubmitted:
		return errInvalidTransition()
	case !accept:
		_, changes := p.apply(*wo)
		if !editable(p.changedFields(wo, changes), wo, true) {
			return errInvalidTransition()
		}
	}
	return patchConflict(wo, p, process)
}

// problemRank orders the answers to a batch with several problems: the caller
// has to read again before anything else is worth fixing.
func problemRank(e *httpx.APIError) int {
	switch {
	case e.Status == http.StatusPreconditionFailed:
		return 0
	case e.Status == http.StatusPreconditionRequired:
		return 1
	case e.Code == "invalid_transition":
		return 2
	}
	return 3
}

// batchProblems answers for all work orders that keep the batch from being
// done, with the strongest of their problems.
func batchProblems(items []batchItem, wos []store.WorkOrder, accept bool, p *workOrderPatch, process *store.Process) *httpx.APIError {
	var answer *httpx.APIError
	var list []map[string]any
	for i := range wos {
		e := batchProblem(items[i], &wos[i], accept, p, process)
		if e == nil {
			continue
		}
		list = append(list, map[string]any{"id": wos[i].ID, "code": e.Code})
		if answer == nil || problemRank(e) < problemRank(answer) {
			answer = e
		}
	}
	if answer == nil {
		return nil
	}
	return answer.WithDetails("items", list)
}

// batchVersionConflict is the answer to a batch that lost to another write
// after its checks. It names the work orders that changed since they were read.
func (a *App) batchVersionConflict(ctx context.Context, read []store.WorkOrder) error {
	ids := map[string]bool{}
	for _, wo := range read {
		ids[wo.ID] = true
	}
	found, err := findByIDs[store.WorkOrder](ctx, a.Store.WorkOrders(), ids)
	if err != nil {
		return err
	}
	versions := map[string]int64{}
	for _, wo := range found {
		versions[wo.ID] = wo.Version
	}
	var changed, all []map[string]any
	for _, wo := range read {
		item := map[string]any{"id": wo.ID, "code": "version_conflict"}
		all = append(all, item)
		if versions[wo.ID] != wo.Version {
			changed = append(changed, item)
		}
	}
	// The other write may not have been committed yet.
	if len(changed) == 0 {
		changed = all
	}
	return httpx.VersionConflict().WithDetails("items", changed)
}
