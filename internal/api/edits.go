package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

// managedFields can be set while accepting a work order and by PATCH.
type managedFields struct {
	ProcessID   optional[string] `json:"processId"`
	StockPartID optional[string] `json:"stockPartId"`
	StockSpec   optional[string] `json:"stockSpec"`
	StockSource optional[string] `json:"stockSource"`
	Machine     optional[string] `json:"machine"`
	Fulfillment optional[string] `json:"fulfillment"`
	AssigneeID  optional[string] `json:"assigneeId"`
	Priority    optional[string] `json:"priority"`
}

type workOrderPatch struct {
	Quantity optional[int]        `json:"quantity"`
	DueDate  optional[string]     `json:"dueDate"`
	Note     optional[string]     `json:"note"`
	Part     optional[manualPart] `json:"part"`
	managedFields

	// stock is the part StockPartID names, once chooseStock has looked it up.
	stock *stockPart
}

// managerOnly reports whether the patch has a field only a manager may set.
func (p *workOrderPatch) managerOnly() bool {
	return p.Machine.Set || p.Fulfillment.Set || p.AssigneeID.Set || p.Priority.Set
}

// editable reports whether the changed fields may be changed in the state of
// wo by the caller, who is its requester or a manager. Only real changes count:
// a field sent with its current value is allowed in every state.
func editable(changed map[string]bool, wo *store.WorkOrder, manage bool) bool {
	submitted, returned := wo.Status == store.StatusSubmitted, wo.Status == store.StatusReturned
	accepted, started := wo.Status == store.StatusAccepted, wo.Status == store.StatusInProgress
	request := submitted || returned
	production := request || manage && (accepted || started)
	rules := []struct {
		fields []string
		ok     bool
	}{
		{[]string{"quantity", "dueDate", "note"}, request},
		{[]string{"part"}, request && wo.Source.System == store.SystemManual},
		{[]string{"processId", "stockPartId", "stockSpec", "stockSource"}, production},
		{[]string{"machine"}, submitted || accepted || started},
		{[]string{"fulfillment"}, submitted || accepted},
		{[]string{"assigneeId", "priority"}, submitted || accepted || started},
	}
	for _, r := range rules {
		if !r.ok && slices.ContainsFunc(r.fields, func(f string) bool { return changed[f] }) {
			return false
		}
	}
	return true
}

// newStockPart reports whether the patch chooses another stock part than wo has.
func (p *workOrderPatch) newStockPart(wo *store.WorkOrder) bool {
	return p.StockPartID.Value != nil && !eqPtr(p.StockPartID.Value, wo.StockPartID)
}

// changedFields are the fields a valid patch of wo would change; changes is
// what apply returned. All fields of the part count as "part".
func (p *workOrderPatch) changedFields(wo *store.WorkOrder, changes []store.Change) map[string]bool {
	out := map[string]bool{}
	for _, c := range changes {
		field, _, _ := strings.Cut(c.Field, ".")
		out[field] = true
	}
	// apply leaves a new stock part out until it has been looked up.
	if p.newStockPart(wo) {
		out["stockPartId"] = true
	}
	return out
}

// checkText checks a text field that may be empty but not null.
func checkText(fe *httpx.FieldErrors, field string, o optional[string], check func(field, value string) *httpx.FieldError) {
	switch {
	case !o.Set:
	case o.Value == nil:
		fe.Add(nullError(field))
	default:
		fe.Add(check(field, *o.Value))
	}
}

func shortName(max int) func(string, string) *httpx.FieldError {
	return func(field, value string) *httpx.FieldError { return httpx.CheckName(field, value, 0, max) }
}

func oneOf(allowed ...string) func(string, string) *httpx.FieldError {
	return func(field, value string) *httpx.FieldError { return enumError(field, value, allowed...) }
}

// checkPatch validates the values of a patch that is to be applied to every one
// of wos; prefix is where the patch is in the request, like "set.". It returns
// the process that is new to at least one of them, nil when there is none.
func (a *App) checkPatch(ctx context.Context, prefix string, wos []store.WorkOrder, p *workOrderPatch) (*store.Process, error) {
	var fe httpx.FieldErrors
	if p.Quantity.Set {
		if p.Quantity.Value == nil {
			fe.Add(nullError(prefix + "quantity"))
		} else {
			fe.Add(quantityError(prefix+"quantity", p.Quantity.Value))
		}
	}
	fe.Add(dateError(prefix+"dueDate", p.DueDate.Value))
	checkText(&fe, prefix+"note", p.Note, func(f, v string) *httpx.FieldError { return maxLength(f, v, maxNote) })
	if p.Part.Set {
		if p.Part.Value == nil {
			fe.Add(nullError(prefix + "part"))
		} else {
			p.Part.Value.check(&fe, prefix+"part.")
		}
	}
	var process *store.Process
	if id := p.ProcessID.Value; id != nil {
		// A process belongs to one workshop, so each workshop is asked once.
		asked := map[string]bool{}
		for i := range wos {
			wo := &wos[i]
			if eqPtr(id, wo.ProcessID) || asked[wo.WorkshopID] {
				continue
			}
			asked[wo.WorkshopID] = true
			found, err := a.findProcess(ctx, wo.WorkshopID, *id)
			if err != nil {
				return nil, err
			}
			if found == nil {
				fe.Add(notFoundError(prefix+"processId", "No such process."))
				break
			}
			process = found
		}
	}
	if id := p.StockPartID.Value; id != nil && *id == "" {
		fe.Add(fieldErr(prefix+"stockPartId", httpx.FieldInvalid, "Must be an id or null."))
	}
	checkText(&fe, prefix+"stockSpec", p.StockSpec, shortName(maxStockSpec))
	if p.StockPartID.Value != nil && p.StockSpec.Value != nil && *p.StockSpec.Value != "" {
		fe.Add(fieldErr(prefix+"stockSpec", httpx.FieldInvalid, "Send either stockPartId or stockSpec, not both."))
	}
	checkText(&fe, prefix+"stockSource", p.StockSource, shortName(maxStockSource))
	checkText(&fe, prefix+"machine", p.Machine, shortName(maxMachine))
	checkText(&fe, prefix+"fulfillment", p.Fulfillment, oneOf(store.FulfillmentInHouse, store.FulfillmentOutsourced))
	checkText(&fe, prefix+"priority", p.Priority, oneOf(store.PriorityLow, store.PriorityNormal, store.PriorityHigh))
	newAssignee := func(wo store.WorkOrder) bool { return !eqPtr(p.AssigneeID.Value, wo.AssigneeID) }
	if id := p.AssigneeID.Value; id != nil && slices.ContainsFunc(wos, newAssignee) {
		_, err := a.users.Get(ctx, *id)
		switch {
		case errors.Is(err, auth.ErrUserNotFound):
			fe.Add(notFoundError(prefix+"assigneeId", "No user with this sub is known."))
		case err != nil:
			return nil, err
		}
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	return process, nil
}

// patchConflict is what still forbids a valid patch of an editable work order,
// apart from its stock part. process is what checkPatch returned.
func patchConflict(wo *store.WorkOrder, p *workOrderPatch, process *store.Process) *httpx.APIError {
	if p.ProcessID.Set && p.ProcessID.Value == nil && wo.Status == store.StatusInProgress {
		return httpx.Conflict("process_required", "Work in progress needs a process.")
	}
	if process != nil && !eqPtr(&process.ID, wo.ProcessID) && process.Status == store.ProcessRetired {
		return errProcessUnavailable([]map[string]any{{"id": wo.ID}})
	}
	// Work in an outsource job has to be taken out of it first.
	if f := p.Fulfillment.Value; wo.OutsourceJobID != nil && f != nil && *f == store.FulfillmentInHouse {
		return errInvalidTransition()
	}
	return nil
}

// apply returns wo with the patch applied, and what differs.
func (p *workOrderPatch) apply(wo store.WorkOrder) (store.WorkOrder, []store.Change) {
	var changes []store.Change
	changed := func(field string, from, to any) {
		changes = append(changes, store.Change{Field: field, From: from, To: to})
	}
	text := func(field string, o optional[string], dst *string) {
		if o.Set && *o.Value != *dst {
			changed(field, *dst, *o.Value)
			*dst = *o.Value
		}
	}
	pointer := func(field string, to *string, dst **string) {
		if !eqPtr(to, *dst) {
			changed(field, value(*dst), value(to))
			*dst = to
		}
	}
	if q := p.Quantity.Value; q != nil && *q != wo.Quantity {
		changed("quantity", wo.Quantity, *q)
		wo.Quantity = *q
		c := wo.Counts
		wo.Counts = store.ComputeCounts(*q, c.Produced, c.Passed, c.Rework, c.Scrapped)
	}
	if p.DueDate.Set {
		pointer("dueDate", p.DueDate.Value, &wo.DueDate)
		wo.DueSort = store.DueSort(wo.DueDate)
	}
	text("note", p.Note, &wo.Note)
	if part := p.Part.Value; part != nil {
		for _, f := range []struct {
			name string
			to   string
			dst  *string
		}{
			{"part.partNumber", part.PartNumber, &wo.Part.PartNumber},
			{"part.name", part.Name, &wo.Part.Name},
			{"part.revision", part.Revision, &wo.Part.Revision},
			{"part.material", part.Material, &wo.Part.Material},
			{"part.fileLocation", part.FileLocation, &wo.Part.FileLocation},
		} {
			text(f.name, optional[string]{Set: true, Value: &f.to}, f.dst)
		}
	}
	if p.ProcessID.Set {
		pointer("processId", p.ProcessID.Value, &wo.ProcessID)
	}

	partID, spec := wo.StockPartID, wo.StockSpec
	if p.StockPartID.Set && p.StockPartID.Value == nil {
		partID, spec = nil, ""
	}
	// Text replaces a chosen part only when it says something else than the name
	// of the part, or stockPartId is cleared too. The current part keeps the name
	// it had when it was chosen.
	if p.StockSpec.Set && p.StockPartID.Value == nil && (p.StockPartID.Set || *p.StockSpec.Value != wo.StockSpec) {
		partID, spec = nil, *p.StockSpec.Value
	}
	if p.stock != nil && p.newStockPart(&wo) {
		partID, spec = &p.stock.ID, p.stock.Name
	}
	pointer("stockPartId", partID, &wo.StockPartID)
	text("stockSpec", optional[string]{Set: true, Value: &spec}, &wo.StockSpec)
	wo.StockKey = store.StockKey(wo.StockPartID, wo.StockSpec)

	text("stockSource", p.StockSource, &wo.StockSource)
	text("machine", p.Machine, &wo.Machine)
	text("fulfillment", p.Fulfillment, &wo.Fulfillment)
	if p.AssigneeID.Set {
		pointer("assigneeId", p.AssigneeID.Value, &wo.AssigneeID)
	}
	text("priority", p.Priority, &wo.Priority)
	return wo, changes
}

// saveChange writes next, the new content of a work order, and one event of the
// caller in one transaction. It returns the work order as stored. jobID is the
// outsource job the work order was in, to be given when the change matters to
// the job: its status or its membership changes. The job follows in the same
// transaction.
func (a *App) saveChange(ctx context.Context, p *auth.Principal, jobID *string, next store.WorkOrder,
	action string, changes []store.Change, reason *string,
) (store.WorkOrder, error) {
	run := a.Store.RunTx
	if jobID != nil {
		// Losing the job to another of its work orders is no reason to fail.
		run = a.Store.RunTxRetrying
	}
	var saved store.WorkOrder
	err := run(ctx, func(ctx context.Context) error {
		t := now()
		next.UpdatedAt = t
		var job store.OutsourceJob
		var err error
		if jobID != nil {
			if job, err = a.Store.LockOutsourceJob(ctx, *jobID); err != nil {
				return err
			}
		}
		saved, err = a.Store.SaveWorkOrder(ctx, next, store.WorkOrderEvent{
			Actor: p.Sub, Action: action, ObjectType: store.ObjectWorkOrder, ObjectID: next.ID,
			Changes: changes, Reason: reason,
		})
		if err != nil || jobID == nil {
			return err
		}
		if next.OutsourceJobID != nil {
			_, err = a.settleJob(ctx, job, p.Sub, t)
			return err
		}
		job.UpdatedAt = t
		_, err = a.Store.SaveOutsourceJob(ctx, job, store.OutsourceJobEvent{
			Actor: p.Sub, Action: store.ActionUpdateWorkOrders,
			Changes: []store.Change{memberChange(next.ID, nil)}, Automatic: true,
		})
		return err
	})
	return saved, err
}

func (a *App) updateWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	if !acc.requester() && !acc.manage() {
		return errForbidden()
	}
	var in workOrderPatch
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if !acc.manage() && in.managerOnly() {
		return errForbidden()
	}
	ctx, wo := r.Context(), acc.WorkOrder
	if aerr := httpx.CheckIfMatch(r, wo.Version); aerr != nil {
		return aerr
	}
	process, err := a.checkPatch(ctx, "", []store.WorkOrder{*wo}, &in)
	if err != nil {
		return err
	}
	next, changes := in.apply(*wo)
	changed := in.changedFields(wo, changes)
	if !editable(changed, wo, acc.manage()) {
		return errInvalidTransition()
	}
	if aerr := patchConflict(wo, &in, process); aerr != nil {
		return aerr
	}
	if err := a.chooseStock(ctx, "", []store.WorkOrder{*wo}, &in); err != nil {
		return err
	}
	next, changes = in.apply(*wo)
	if len(changes) == 0 {
		return a.writeWorkOrder(ctx, w, *wo)
	}
	// Neither status nor counts can change here, so the job of the work order,
	// if any, stays as it is.
	saved, err := a.saveChange(ctx, acc.Principal, nil, next, store.ActionUpdate, changes, nil)
	if err != nil {
		return err
	}
	return a.writeWorkOrder(ctx, w, saved)
}
