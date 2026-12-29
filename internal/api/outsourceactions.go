package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/outsource-jobs/{id}/"
		mux.HandleFunc("POST "+base+"set-stage", a.handle(a.setOutsourceJobStage))
		mux.HandleFunc("POST "+base+"receive", a.handle(a.receiveOutsourceJob))
		mux.HandleFunc("POST "+base+"cancel", a.handle(a.cancelOutsourceJob))
	})
}

// canProduce reports whether the caller may report the work of a job.
func canProduce(acc *outsourceJobAccess) bool {
	return acc.Grant.Has(authz.WorkOrdersProduce) || acc.manage()
}

// stageInput is the body of set-stage.
type stageInput struct {
	Stage      *string          `json:"stage"`
	ExpectedAt optional[string] `json:"expectedAt"`
}

// stageError checks the stage; the others are reached by the work or by cancel.
func (in *stageInput) stageError() *httpx.FieldError {
	if in.Stage == nil {
		return fieldErr("stage", httpx.FieldRequired, "Field is required.")
	}
	return enumError("stage", *in.Stage, store.StageDraft, store.StageDesignSent, store.StageQuoted,
		store.StageConfirmed, store.StageMaterialSent, store.StageMaking, store.StageReady)
}

// mayReach reports whether the caller may set this stage.
func mayReach(acc *outsourceJobAccess, stage string) bool {
	if slices.Contains([]string{store.StageMaterialSent, store.StageMaking, store.StageReady}, stage) {
		return canProduce(acc)
	}
	return acc.manage()
}

// setExpectedAt gives the job another expected date and returns the change, or
// nothing when the field was not sent or says the same.
func setExpectedAt(job *store.OutsourceJob, o optional[string]) []store.Change {
	if !o.Set || eqPtr(o.Value, job.ExpectedAt) {
		return nil
	}
	change := store.Change{Field: "expectedAt", From: value(job.ExpectedAt), To: value(o.Value)}
	job.ExpectedAt, job.ExpectedSort = o.Value, store.DueSort(o.Value)
	return []store.Change{change}
}

func (a *App) setOutsourceJobStage(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.outsourceJobAccess(r)
	if err != nil {
		return err
	}
	var in stageInput
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	// The permission needed depends on the stage.
	if e := in.stageError(); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	if !mayReach(acc, *in.Stage) {
		return errForbidden()
	}
	if aerr := httpx.CheckIfMatch(r, acc.Job.Version); aerr != nil {
		return aerr
	}
	if e := dateError("expectedAt", in.ExpectedAt.Value); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}

	ctx := r.Context()
	saved, event, err := a.changeJob(r, acc, func(ctx context.Context, job *store.OutsourceJob, sub string, t time.Time) (*store.OutsourceJobEvent, error) {
		from, to := job.Stage, *in.Stage
		switch {
		case from == to:
			current := *acc
			current.Job = job
			return changeExpectedAt(&current, in.ExpectedAt)
		case from == store.StageReceived || isJobOver(from):
			return nil, errInvalidTransition()
		}
		event, err := a.changeStage(ctx, job, to, sub, t)
		if err != nil {
			return nil, err
		}
		event.Changes = append(event.Changes, setExpectedAt(job, in.ExpectedAt)...)
		return event, nil
	})
	if err != nil {
		return err
	}
	if event != nil {
		switch event.Action {
		case store.ActionConfirm:
			a.auditJob(ctx, acc.Principal.Sub, "outsource_job_confirm", saved.ID, event.Changes)
		case store.ActionRevert:
			a.auditJob(ctx, acc.Principal.Sub, "outsource_job_revert", saved.ID, event.Changes)
		}
	}
	return a.writeOutsourceJob(ctx, w, saved)
}

// changeExpectedAt is what set-stage does when the job is in the stage already.
func changeExpectedAt(acc *outsourceJobAccess, o optional[string]) (*store.OutsourceJobEvent, error) {
	changes := setExpectedAt(acc.Job, o)
	if len(changes) == 0 {
		return nil, nil
	}
	if !acc.manage() && !acc.assignee() {
		return nil, errForbidden()
	}
	return &store.OutsourceJobEvent{Action: store.ActionUpdate, Changes: changes}, nil
}

// changeStage moves the job to another stage it can be set to.
func (a *App) changeStage(ctx context.Context, job *store.OutsourceJob, to, sub string, t time.Time) (*store.OutsourceJobEvent, error) {
	was, will := isConfirmed(job.Stage), isConfirmed(to)
	switch {
	case !was && to == store.StageConfirmed:
		return a.confirmJob(ctx, job, sub, t)
	case !was && will:
		// Confirming cannot be skipped.
		return nil, errInvalidTransition()
	case was && !will:
		return a.revertJob(ctx, job, to, sub, t)
	}
	return &store.OutsourceJobEvent{Action: store.ActionSetStage, Changes: moveStage(job, to, t)}, nil
}

// confirmJob tells the vendor to make the job: its work starts.
func (a *App) confirmJob(ctx context.Context, job *store.OutsourceJob, sub string, t time.Time) (*store.OutsourceJobEvent, error) {
	wos, err := a.jobWorkOrders(ctx, job.ID)
	if err != nil {
		return nil, err
	}
	if len(wos) == 0 {
		return nil, httpx.Conflict("job_empty", "The job has no work orders.")
	}
	var missing []map[string]any
	for _, wo := range wos {
		if wo.ProcessID == nil {
			missing = append(missing, map[string]any{"id": wo.ID, "code": "process_required"})
		}
	}
	if len(missing) > 0 {
		return nil, httpx.Conflict("process_required", "Choose a process before starting.").WithDetails("items", missing)
	}
	for _, wo := range wos {
		changes := []store.Change{{Field: "status", From: wo.Status, To: store.StatusInProgress}}
		wo.Status, wo.StatusReason, wo.UpdatedAt = store.StatusInProgress, nil, t
		if wo.AssigneeID == nil && job.AssigneeID != nil {
			wo.AssigneeID = job.AssigneeID
			changes = append(changes, store.Change{Field: "assigneeId", From: nil, To: *job.AssigneeID})
		}
		if _, err := a.Store.SaveWorkOrder(ctx, wo, automaticEvent(wo.ID, sub, store.ActionStart, changes)); err != nil {
			return nil, err
		}
	}
	return &store.OutsourceJobEvent{Action: store.ActionConfirm, Changes: moveStage(job, store.StageConfirmed, t)}, nil
}

// revertJob takes a confirmation back. Cancelled work leaves the job, so that
// before confirmation a job only ever holds accepted work.
func (a *App) revertJob(ctx context.Context, job *store.OutsourceJob, to, sub string, t time.Time) (*store.OutsourceJobEvent, error) {
	members, err := a.takeBack(ctx, job.ID, sub, t, func(status string) bool { return status == store.StatusCancelled })
	if err != nil {
		return nil, err
	}
	return &store.OutsourceJobEvent{Action: store.ActionRevert, Changes: append(moveStage(job, to, t), members...)}, nil
}

// takeBack undoes the start of the work of a job: work in progress becomes
// accepted again, and the work orders whose status leaves matches leave the
// job. It refuses when anything has been made. It returns the member changes of
// the job.
func (a *App) takeBack(ctx context.Context, jobID, sub string, t time.Time, leaves func(status string) bool) ([]store.Change, error) {
	wos, err := a.jobWorkOrders(ctx, jobID)
	if err != nil {
		return nil, err
	}
	made := func(wo store.WorkOrder) bool { return wo.Counts.Produced > 0 || wo.Status == store.StatusCompleted }
	if slices.ContainsFunc(wos, made) {
		return nil, errInvalidTransition()
	}
	var members []store.Change
	for _, wo := range wos {
		leaving := leaves(wo.Status)
		name := store.ActionUpdate
		var changes []store.Change
		if wo.Status == store.StatusInProgress {
			name = store.ActionRevert
			changes = append(changes, store.Change{Field: "status", From: wo.Status, To: store.StatusAccepted})
			wo.Status, wo.StatusReason = store.StatusAccepted, nil
		}
		if leaving {
			changes = append(changes, detachWorkOrder(&wo))
			members = append(members, memberChange(wo.ID, nil))
		}
		if len(changes) == 0 {
			continue
		}
		wo.UpdatedAt = t
		if _, err := a.Store.SaveWorkOrder(ctx, wo, automaticEvent(wo.ID, sub, name, changes)); err != nil {
			return nil, err
		}
	}
	return members, nil
}

func (a *App) cancelOutsourceJob(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.beginJobChange(r, (*outsourceJobAccess).manage)
	if err != nil {
		return err
	}
	var in reasonBody
	if aerr := decodeOptionalJSON(w, r, &in); aerr != nil {
		return aerr
	}
	ctx := r.Context()
	saved, event, err := a.changeJob(r, acc, func(ctx context.Context, job *store.OutsourceJob, sub string, t time.Time) (*store.OutsourceJobEvent, error) {
		// Whether a reason is needed depends on the stage.
		required := isConfirmed(job.Stage) && !isJobOver(job.Stage)
		if e := reasonError(in.Reason, required); e != nil {
			return nil, httpx.InvalidRequest("Invalid request.", *e)
		}
		if isJobOver(job.Stage) {
			return nil, errInvalidTransition()
		}
		members, err := a.takeBack(ctx, job.ID, sub, t, func(status string) bool { return status != store.StatusCancelled })
		if err != nil {
			return nil, err
		}
		changes := append(moveStage(job, store.StageCancelled, t), members...)
		return &store.OutsourceJobEvent{Action: store.ActionCancel, Changes: changes, Reason: in.Reason}, nil
	})
	if err != nil {
		return err
	}
	a.auditJob(ctx, acc.Principal.Sub, "outsource_job_cancel", saved.ID, event.Changes)
	return a.writeOutsourceJob(ctx, w, saved)
}

// receiveItem is the parts of one work order that came back from the vendor.
type receiveItem struct {
	WorkOrderID string `json:"workOrderId"`
	Quantity    *int   `json:"quantity"`
	Note        string `json:"note"`
}

type receiveInput struct {
	Items []receiveItem `json:"items"`
}

func (in *receiveInput) check() *httpx.APIError {
	if e := itemCountError(len(in.Items)); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	var fe httpx.FieldErrors
	seen := map[string]bool{}
	for i, item := range in.Items {
		prefix := itemPrefix(i)
		if seen[item.WorkOrderID] {
			fe.Add(fieldErr(prefix+"workOrderId", httpx.FieldDuplicate, "The work order is named more than once."))
		}
		seen[item.WorkOrderID] = true
		fe.Add(quantityError(prefix+"quantity", item.Quantity))
		fe.Add(maxLength(prefix+"note", item.Note, maxNote))
	}
	return fe.Err()
}

func itemPrefix(i int) string { return fmt.Sprintf("items[%d].", i) }

// receivable returns the work orders of the items, in their order, if all of
// them can take a production record.
func (a *App) receivable(ctx context.Context, job store.OutsourceJob, items []receiveItem) ([]store.WorkOrder, error) {
	members, err := a.jobWorkOrders(ctx, job.ID)
	if err != nil {
		return nil, err
	}
	byID := map[string]store.WorkOrder{}
	for _, wo := range members {
		byID[wo.ID] = wo
	}
	var fe httpx.FieldErrors
	var blocked []map[string]any
	wos := make([]store.WorkOrder, len(items))
	for i, item := range items {
		wo, ok := byID[item.WorkOrderID]
		switch {
		case !ok:
			fe.Add(notFoundError(itemPrefix(i)+"workOrderId", "No such work order in this job."))
		case wo.Status != store.StatusInProgress:
			blocked = append(blocked, map[string]any{"id": wo.ID, "code": "invalid_transition"})
		}
		wos[i] = wo
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	if !isConfirmed(job.Stage) || isJobOver(job.Stage) {
		return nil, errInvalidTransition()
	}
	if len(blocked) > 0 {
		return nil, errInvalidTransition().WithDetails("items", blocked)
	}
	return wos, nil
}

// receiveOutsourceJob records the parts the vendor handed over. Like a single
// record it takes no If-Match.
func (a *App) receiveOutsourceJob(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.outsourceJobAccess(r)
	if err != nil {
		return err
	}
	if !canProduce(acc) {
		return errForbidden()
	}
	var in receiveInput
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if aerr := in.check(); aerr != nil {
		return aerr
	}

	ctx, sub := r.Context(), acc.Principal.Sub
	var saved store.OutsourceJob
	var records []store.Record
	err = a.Store.RunTxRetrying(ctx, func(ctx context.Context) error {
		records = nil
		job, err := a.Store.LockOutsourceJob(ctx, acc.Job.ID)
		if err != nil {
			return err
		}
		wos, err := a.receivable(ctx, job, in.Items)
		if err != nil {
			return err
		}
		t := now()
		for i, item := range in.Items {
			rec := store.Record{
				ID: store.NewID(), WorkOrderID: item.WorkOrderID, Kind: store.RecordProduction,
				Quantity: item.Quantity, Note: item.Note, CreatedByID: sub,
			}
			if _, err := a.addRecord(ctx, wos[i], &rec, sub, t); err != nil {
				return err
			}
			records = append(records, rec)
		}
		saved, err = a.settleJob(ctx, job, sub, t)
		return err
	})
	if err != nil {
		return err
	}
	view, us, err := a.fullOutsourceJobView(ctx, saved, sub)
	if err != nil {
		return err
	}
	items := make([]recordView, len(records))
	for i := range records {
		items[i] = newRecordView(&records[i], us)
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"items": items, "outsourceJob": view})
	return nil
}
