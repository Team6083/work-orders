package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/outsource-jobs"
		mux.HandleFunc("GET "+base, a.handle(a.listOutsourceJobs))
		mux.HandleFunc("POST "+base, a.handle(a.createOutsourceJob))
		mux.HandleFunc("GET "+base+"/{id}", a.handle(a.getOutsourceJob))
		mux.HandleFunc("PATCH "+base+"/{id}", a.handle(a.updateOutsourceJob))
		mux.HandleFunc("GET "+base+"/{id}/events", a.handle(a.listOutsourceJobEvents))
	})
}

// Limits of outsource job fields, in characters.
const (
	maxVendorName    = 100
	maxVendorContact = 200
)

// outsourceJobAccess is a caller who may see one outsource job, and what else
// the caller may do with it.
type outsourceJobAccess struct {
	Principal *auth.Principal
	Job       *store.OutsourceJob
	Grant     authz.Grant
}

func (j *outsourceJobAccess) manage() bool { return j.Grant.Has(authz.WorkOrdersManage) }

func (j *outsourceJobAccess) assignee() bool {
	return j.Job.AssigneeID != nil && *j.Job.AssigneeID == j.Principal.Sub
}

// outsourceJobAccess authorizes r for the job of the {id} path value: 401, 403
// missing_role, 404, then 403.
func (a *App) outsourceJobAccess(r *http.Request) (*outsourceJobAccess, error) {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return nil, err
	}
	var job store.OutsourceJob
	if err := a.Store.OutsourceJobs().FindOne(r.Context(), bson.M{"_id": r.PathValue("id")}).Decode(&job); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	g, err := a.Authorizer.Grant(r.Context(), p, job.WorkshopID)
	if err != nil {
		return nil, err
	}
	if !g.Has(authz.WorkOrdersView) {
		return nil, errForbidden()
	}
	return &outsourceJobAccess{Principal: p, Job: &job, Grant: g}, nil
}

type vendorView struct {
	Name    string `json:"name"`
	Contact string `json:"contact"`
}

type stageTimesView struct {
	DesignSentAt   *time.Time `json:"designSentAt"`
	QuotedAt       *time.Time `json:"quotedAt"`
	ConfirmedAt    *time.Time `json:"confirmedAt"`
	MaterialSentAt *time.Time `json:"materialSentAt"`
	StartedAt      *time.Time `json:"startedAt"`
	ReadyAt        *time.Time `json:"readyAt"`
	ReceivedAt     *time.Time `json:"receivedAt"`
}

type jobProgressView struct {
	Total     int `json:"total"`
	Completed int `json:"completed"`
	Cancelled int `json:"cancelled"`
	// Remaining is what the unfinished work orders still have to make.
	Remaining int `json:"remaining"`
}

type outsourceJobView struct {
	ID         string          `json:"id"`
	Workshop   string          `json:"workshop"`
	No         int64           `json:"no"`
	Vendor     vendorView      `json:"vendor"`
	Stage      string          `json:"stage"`
	ExpectedAt *string         `json:"expectedAt"`
	StageTimes stageTimesView  `json:"stageTimes"`
	Assignee   *actorView      `json:"assignee"`
	Note       string          `json:"note"`
	Overdue    bool            `json:"overdue"`
	Progress   jobProgressView `json:"progress"`
	Version    int64           `json:"version"`
	CreatedBy  actorView       `json:"createdBy"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
	// WorkOrders is nil in lists, which leaves it out; a pointer keeps the
	// empty list of a job without work orders.
	WorkOrders *[]workOrderView `json:"workOrders,omitempty"`
}

// jobUserIDs are the people the view of a job names.
func jobUserIDs(job store.OutsourceJob) []string {
	ids := []string{job.CreatedByID}
	if job.AssigneeID != nil {
		ids = append(ids, *job.AssigneeID)
	}
	return ids
}

func (a *App) newOutsourceJobView(job store.OutsourceJob, workshopKey string, us knownUsers, p jobProgressView) outsourceJobView {
	utc := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		u := t.UTC()
		return &u
	}
	st := job.StageTimes
	v := outsourceJobView{
		ID: job.ID, Workshop: workshopKey, No: job.No, Vendor: vendorView(job.Vendor), Stage: job.Stage,
		ExpectedAt: job.ExpectedAt,
		StageTimes: stageTimesView{
			DesignSentAt: utc(st.DesignSentAt), QuotedAt: utc(st.QuotedAt), ConfirmedAt: utc(st.ConfirmedAt),
			MaterialSentAt: utc(st.MaterialSentAt), StartedAt: utc(st.StartedAt), ReadyAt: utc(st.ReadyAt),
			ReceivedAt: utc(st.ReceivedAt),
		},
		Note: job.Note,
		// Once everything is back the vendor cannot be late.
		Overdue: job.ExpectedAt != nil && *job.ExpectedAt < a.today() &&
			job.Stage != store.StageReceived && !isJobOver(job.Stage),
		Progress: p, Version: job.Version, CreatedBy: us.actor(job.CreatedByID),
		CreatedAt: job.CreatedAt.UTC(), UpdatedAt: job.UpdatedAt.UTC(),
	}
	if job.AssigneeID != nil {
		actor := us.actor(*job.AssigneeID)
		v.Assignee = &actor
	}
	return v
}

// fullOutsourceJobView is one job with its progress and all of its work orders,
// by number. The users moreUsers are read along.
func (a *App) fullOutsourceJobView(ctx context.Context, job store.OutsourceJob, moreUsers ...string) (outsourceJobView, knownUsers, error) {
	wos, err := a.jobWorkOrders(ctx, job.ID)
	if err != nil {
		return outsourceJobView{}, nil, err
	}
	views, us, err := a.workOrderViews(ctx, wos, nil, append(jobUserIDs(job), moreUsers...)...)
	if err != nil {
		return outsourceJobView{}, nil, err
	}
	p := jobProgressView{Total: len(wos)}
	for _, w := range wos {
		switch w.Status {
		case store.StatusCompleted:
			p.Completed++
		case store.StatusCancelled:
			p.Cancelled++
		default:
			p.Remaining += w.Counts.Remaining
		}
	}
	// The work orders of a job are in its workshop, so their views already have
	// the key.
	var key string
	if len(views) > 0 {
		key = views[0].Workshop
	} else {
		keys, err := a.workshopKeys(ctx, map[string]bool{job.WorkshopID: true})
		if err != nil {
			return outsourceJobView{}, nil, err
		}
		key = keys[job.WorkshopID]
	}
	v := a.newOutsourceJobView(job, key, us, p)
	v.WorkOrders = &views
	return v, us, nil
}

// writeOutsourceJob sends one outsource job with its ETag.
func (a *App) writeOutsourceJob(ctx context.Context, w http.ResponseWriter, job store.OutsourceJob) error {
	view, _, err := a.fullOutsourceJobView(ctx, job)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, job.Version, view)
	return nil
}

// auditJob writes the audit record of an action on an outsource job.
func (a *App) auditJob(ctx context.Context, sub, action, id string, changes []store.Change) {
	entry := audit.Entry{Actor: sub, Action: action, ObjectType: store.ObjectOutsourceJob, ObjectID: id}
	for _, c := range changes {
		entry.Changes = append(entry.Changes, audit.Change(c))
	}
	a.Audit.Log(ctx, entry)
}

func (a *App) getOutsourceJob(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.outsourceJobAccess(r)
	if err != nil {
		return err
	}
	return a.writeOutsourceJob(r.Context(), w, *acc.Job)
}

// Sort orders of the outsource job list, next to sortNewest.
const sortExpected = "expected"

// outsourceJobCursor continues an outsource job list; it belongs to one sort
// order.
type outsourceJobCursor struct {
	Sort     string `json:"sort"`
	Expected string `json:"expected,omitempty"`
	No       int64  `json:"no"`
}

// outsourceJobFilter turns the query into the clauses the jobs must match.
func (a *App) outsourceJobFilter(r *http.Request, p *auth.Principal) (bson.A, *httpx.APIError) {
	q := r.URL.Query()
	and := bson.A{}
	var fe httpx.FieldErrors
	if q.Has("stage") {
		stages := strings.Split(q.Get("stage"), ",")
		for _, s := range stages {
			if e := enumError("stage", s, store.Stages()...); e != nil {
				fe.Add(e)
				break
			}
		}
		and = append(and, bson.M{"stage": bson.M{"$in": stages}})
	}
	if q.Has("assignee") {
		and = append(and, bson.M{"assigneeId": personFilter(q.Get("assignee"), p)})
	}
	if q.Has("overdue") {
		if q.Get("overdue") != "true" {
			fe.Add(fieldErr("overdue", httpx.FieldInvalid, "Only true is supported."))
		}
		and = append(and,
			bson.M{"stage": bson.M{"$nin": bson.A{store.StageReceived, store.StageClosed, store.StageCancelled}}},
			// A comparison with a string never matches a null date.
			bson.M{"expectedAt": bson.M{"$lt": a.today()}})
	}
	return and, fe.Err()
}

// jobProgress counts the work orders of the jobs with one aggregation.
func (a *App) jobProgress(ctx context.Context, ids bson.A) (map[string]jobProgressView, error) {
	when := func(cond bson.M, then any) bson.M {
		return bson.M{"$sum": bson.M{"$cond": bson.A{cond, then, 0}}}
	}
	is := func(status string) bson.M { return bson.M{"$eq": bson.A{"$status", status}} }
	unfinished := bson.M{"$in": bson.A{"$status", store.UnfinishedStatuses()}}
	cur, err := a.Store.WorkOrders().Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"outsourceJobId": bson.M{"$in": ids}}}},
		{{Key: "$group", Value: bson.M{
			"_id": "$outsourceJobId", "total": bson.M{"$sum": 1},
			"completed": when(is(store.StatusCompleted), 1), "cancelled": when(is(store.StatusCancelled), 1),
			"remaining": when(unfinished, "$counts.remaining"),
		}}},
	})
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID        string `bson:"_id"`
		Total     int    `bson:"total"`
		Completed int    `bson:"completed"`
		Cancelled int    `bson:"cancelled"`
		Remaining int    `bson:"remaining"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := map[string]jobProgressView{}
	for _, x := range rows {
		out[x.ID] = jobProgressView{Total: x.Total, Completed: x.Completed, Cancelled: x.Cancelled, Remaining: x.Remaining}
	}
	return out, nil
}

func (a *App) listOutsourceJobs(w http.ResponseWriter, r *http.Request) error {
	p, err := a.authenticateFor(r, authz.WorkOrdersView)
	if err != nil {
		return err
	}
	ctx := r.Context()
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	q := r.URL.Query()
	order := sortNewest
	if q.Has("sort") {
		order = q.Get("sort")
	}
	if e := enumError("sort", order, sortNewest, sortExpected); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	and, aerr := a.outsourceJobFilter(r, p)
	if aerr != nil {
		return aerr
	}
	var c outsourceJobCursor
	ok, aerr := httpx.DecodeCursor(page.Cursor, &c)
	if aerr != nil {
		return aerr
	}
	if ok && c.Sort != order {
		return httpx.InvalidField("cursor", httpx.FieldInvalid, "cursor belongs to another sort order.")
	}
	var by bson.D
	switch order {
	case sortNewest:
		by = bson.D{{Key: "no", Value: -1}}
		if ok {
			and = append(and, bson.M{"no": bson.M{"$lt": c.No}})
		}
	case sortExpected:
		by = bson.D{{Key: "expectedSort", Value: 1}, {Key: "no", Value: 1}}
		if ok {
			and = append(and, bson.M{"$or": bson.A{
				bson.M{"expectedSort": bson.M{"$gt": c.Expected}},
				bson.M{"expectedSort": c.Expected, "no": bson.M{"$gt": c.No}},
			}})
		}
	}
	filter := bson.M{}
	if len(and) > 0 {
		filter["$and"] = and
	}
	cur, err := a.Store.OutsourceJobs().Find(ctx, filter, options.Find().SetSort(by).SetLimit(int64(page.Limit+1)))
	if err != nil {
		return err
	}
	var jobs []store.OutsourceJob
	if err := cur.All(ctx, &jobs); err != nil {
		return err
	}
	next := ""
	if len(jobs) > page.Limit {
		jobs = jobs[:page.Limit]
		last := jobs[len(jobs)-1]
		c = outsourceJobCursor{Sort: order, No: last.No}
		if order == sortExpected {
			c.Expected = last.ExpectedSort
		}
		next = httpx.EncodeCursor(c)
	}
	ids, workshopIDs := bson.A{}, map[string]bool{}
	var userIDs []string
	for _, j := range jobs {
		ids = append(ids, j.ID)
		workshopIDs[j.WorkshopID] = true
		userIDs = append(userIDs, jobUserIDs(j)...)
	}
	progress := map[string]jobProgressView{}
	if len(ids) > 0 {
		if progress, err = a.jobProgress(ctx, ids); err != nil {
			return err
		}
	}
	keys, err := a.workshopKeys(ctx, workshopIDs)
	if err != nil {
		return err
	}
	us := a.usersByID(ctx, userIDs...)
	out := make([]outsourceJobView, len(jobs))
	for i, j := range jobs {
		out[i] = a.newOutsourceJobView(j, keys[j.WorkshopID], us, progress[j.ID])
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(out, next))
	return nil
}

type vendorInput struct {
	Name    string `json:"name"`
	Contact string `json:"contact"`
}

func (v *vendorInput) check(fe *httpx.FieldErrors) {
	fe.Add(httpx.CheckName("vendor.name", v.Name, 1, maxVendorName))
	fe.Add(maxLength("vendor.contact", v.Contact, maxVendorContact))
}

// checkAssignee adds an error when no user with the sub id is known.
func (a *App) checkAssignee(ctx context.Context, fe *httpx.FieldErrors, id string) error {
	_, err := a.users.Get(ctx, id)
	if errors.Is(err, auth.ErrUserNotFound) {
		fe.Add(notFoundError("assigneeId", "No user with this sub is known."))
		return nil
	}
	return err
}

type outsourceJobCreate struct {
	Vendor       *vendorInput       `json:"vendor"`
	WorkOrderIDs optional[[]string] `json:"workOrderIds"`
	ExpectedAt   *string            `json:"expectedAt"`
	AssigneeID   optional[string]   `json:"assigneeId"`
	Note         optional[string]   `json:"note"`
	Workshop     *string            `json:"workshop"`
}

// check collects the format errors of a new job.
func (in *outsourceJobCreate) check() httpx.FieldErrors {
	var fe httpx.FieldErrors
	if in.Vendor == nil {
		fe.Add(fieldErr("vendor", httpx.FieldRequired, "Field is required."))
	} else {
		in.Vendor.check(&fe)
	}
	switch ids := in.WorkOrderIDs.Value; {
	case !in.WorkOrderIDs.Set:
	case ids == nil:
		fe.Add(nullError("workOrderIds"))
	case len(*ids) > maxItems:
		fe.Add(fieldErr("workOrderIds", httpx.FieldTooLong, fmt.Sprintf("At most %d work orders.", maxItems)))
	default:
		seen := map[string]bool{}
		for i, id := range *ids {
			if seen[id] {
				fe.Add(fieldErr(fmt.Sprintf("workOrderIds[%d]", i), httpx.FieldDuplicate, "Listed more than once."))
			}
			seen[id] = true
		}
	}
	fe.Add(dateError("expectedAt", in.ExpectedAt))
	checkText(&fe, "note", in.Note, func(f, v string) *httpx.FieldError { return maxLength(f, v, maxNote) })
	return fe
}

func (a *App) createOutsourceJob(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var in outsourceJobCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	fe := in.check()
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	ws, err := a.requestedWorkshop(ctx, in.Workshop)
	if err != nil {
		return err
	}
	g, err := a.Authorizer.Grant(ctx, p, ws.ID)
	if err != nil {
		return err
	}
	if !g.Has(authz.WorkOrdersManage) {
		return errForbidden()
	}
	if id := in.AssigneeID.Value; id != nil {
		if err := a.checkAssignee(ctx, &fe, *id); err != nil {
			return err
		}
		if aerr := fe.Err(); aerr != nil {
			return aerr
		}
	}

	draft := store.OutsourceJob{
		ID: store.NewID(), WorkshopID: ws.ID, Vendor: store.Vendor(*in.Vendor), Stage: store.StageDraft,
		ExpectedAt: in.ExpectedAt, ExpectedSort: store.DueSort(in.ExpectedAt),
		AssigneeID: in.AssigneeID.Value, CreatedByID: p.Sub,
	}
	if !in.AssigneeID.Set {
		draft.AssigneeID = &p.Sub
	}
	if in.Note.Value != nil {
		draft.Note = *in.Note.Value
	}
	given := []store.Change{{Field: "vendor.name", From: nil, To: draft.Vendor.Name}}
	add := func(field, to string) {
		if to != "" {
			given = append(given, store.Change{Field: field, From: nil, To: to})
		}
	}
	add("vendor.contact", draft.Vendor.Contact)
	if in.ExpectedAt != nil {
		add("expectedAt", *in.ExpectedAt)
	}
	if id := in.AssigneeID.Value; id != nil {
		add("assigneeId", *id)
	}
	add("note", draft.Note)
	var ids []string
	if in.WorkOrderIDs.Value != nil {
		ids = *in.WorkOrderIDs.Value
	}

	var job store.OutsourceJob
	var changes []store.Change
	err = a.Store.RunTxRetrying(ctx, func(ctx context.Context) error {
		t := now()
		next := draft
		next.CreatedAt, next.UpdatedAt = t, t
		changes = append([]store.Change(nil), given...)
		no, err := a.Store.ReserveNumbers(ctx, store.CounterOutsourceJobs, 1)
		if err != nil {
			return err
		}
		next.No = no
		// The history is only ever added to, so the one event of the creation
		// has to name the work orders already.
		if len(ids) > 0 {
			members, err := a.addToJob(ctx, &next, ids, "workOrderIds", p.Sub, t)
			if err != nil {
				return err
			}
			changes = append(changes, members...)
		}
		job, err = a.Store.InsertOutsourceJob(ctx, next, store.OutsourceJobEvent{
			Actor: p.Sub, Action: store.ActionCreate, Changes: changes,
		})
		return err
	})
	if err != nil {
		return err
	}
	a.auditJob(ctx, p.Sub, "outsource_job_create", job.ID, changes)
	view, _, err := a.fullOutsourceJobView(ctx, job)
	if err != nil {
		return err
	}
	writeCreated(w, apiPrefix+"/outsource-jobs/"+job.ID, job.Version, view)
	return nil
}

type outsourceJobPatch struct {
	Vendor     optional[vendorInput] `json:"vendor"`
	ExpectedAt optional[string]      `json:"expectedAt"`
	AssigneeID optional[string]      `json:"assigneeId"`
	Note       optional[string]      `json:"note"`
}

// checkJobPatch validates the values of a patch of job.
func (a *App) checkJobPatch(ctx context.Context, job *store.OutsourceJob, p *outsourceJobPatch) error {
	var fe httpx.FieldErrors
	if p.Vendor.Set {
		if p.Vendor.Value == nil {
			fe.Add(nullError("vendor"))
		} else {
			p.Vendor.Value.check(&fe)
		}
	}
	fe.Add(dateError("expectedAt", p.ExpectedAt.Value))
	if id := p.AssigneeID.Value; id != nil && !eqPtr(id, job.AssigneeID) {
		if err := a.checkAssignee(ctx, &fe, *id); err != nil {
			return err
		}
	}
	checkText(&fe, "note", p.Note, func(f, v string) *httpx.FieldError { return maxLength(f, v, maxNote) })
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	return nil
}

// apply returns job with the valid patch applied, and what differs.
func (p *outsourceJobPatch) apply(job store.OutsourceJob) (store.OutsourceJob, []store.Change) {
	var changes []store.Change
	changed := func(field string, from, to any) {
		changes = append(changes, store.Change{Field: field, From: from, To: to})
	}
	text := func(field, to string, dst *string) {
		if to != *dst {
			changed(field, *dst, to)
			*dst = to
		}
	}
	if v := p.Vendor.Value; v != nil {
		text("vendor.name", v.Name, &job.Vendor.Name)
		text("vendor.contact", v.Contact, &job.Vendor.Contact)
	}
	if p.ExpectedAt.Set && !eqPtr(p.ExpectedAt.Value, job.ExpectedAt) {
		changed("expectedAt", value(job.ExpectedAt), value(p.ExpectedAt.Value))
		job.ExpectedAt = p.ExpectedAt.Value
		job.ExpectedSort = store.DueSort(job.ExpectedAt)
	}
	if p.AssigneeID.Set && !eqPtr(p.AssigneeID.Value, job.AssigneeID) {
		changed("assigneeId", value(job.AssigneeID), value(p.AssigneeID.Value))
		job.AssigneeID = p.AssigneeID.Value
	}
	if p.Note.Value != nil {
		text("note", *p.Note.Value, &job.Note)
	}
	return job, changes
}

func (a *App) updateOutsourceJob(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.outsourceJobAccess(r)
	if err != nil {
		return err
	}
	// Who may send the request depends on the fields it has.
	var in outsourceJobPatch
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if !acc.manage() && (!acc.assignee() || in.Vendor.Set || in.AssigneeID.Set) {
		return errForbidden()
	}
	ctx := r.Context()
	if aerr := httpx.CheckIfMatch(r, acc.Job.Version); aerr != nil {
		return aerr
	}
	if err := a.checkJobPatch(ctx, acc.Job, &in); err != nil {
		return err
	}
	// A request that changes nothing must not even take the lock, which writes.
	if _, changes := in.apply(*acc.Job); len(changes) == 0 {
		return a.writeOutsourceJob(ctx, w, *acc.Job)
	}
	var saved store.OutsourceJob
	err = a.Store.RunTxRetrying(ctx, func(ctx context.Context) error {
		job, err := a.Store.LockOutsourceJob(ctx, acc.Job.ID)
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, job.Version); aerr != nil {
			return aerr
		}
		next, changes := in.apply(job)
		// The order was placed with the vendor the job names.
		if isJobOver(job.Stage) || next.Vendor.Name != job.Vendor.Name && isConfirmed(job.Stage) {
			return httpx.Conflict("invalid_transition", "This is not possible in the current stage of the outsource job.")
		}
		next.UpdatedAt = now()
		saved, err = a.Store.SaveOutsourceJob(ctx, next, store.OutsourceJobEvent{
			Actor: acc.Principal.Sub, Action: store.ActionUpdate, Changes: changes,
		})
		return err
	})
	if err != nil {
		return err
	}
	return a.writeOutsourceJob(ctx, w, saved)
}

type outsourceJobEventView struct {
	ID             string         `json:"id"`
	OutsourceJobID string         `json:"outsourceJobId"`
	Action         string         `json:"action"`
	ObjectType     string         `json:"objectType"`
	ObjectID       string         `json:"objectId"`
	At             time.Time      `json:"at"`
	Actor          actorView      `json:"actor"`
	Changes        []store.Change `json:"changes"`
	Reason         *string        `json:"reason"`
	Automatic      bool           `json:"automatic"`
}

func (a *App) listOutsourceJobEvents(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.outsourceJobAccess(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	filter := bson.M{"outsourceJobId": acc.Job.ID}
	var c eventCursor
	ok, aerr := httpx.DecodeCursor(page.Cursor, &c)
	if aerr != nil {
		return aerr
	}
	if ok {
		filter["seq"] = bson.M{"$lt": c.Before}
	}
	cur, err := a.Store.OutsourceJobEvents().Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "seq", Value: -1}}).SetLimit(int64(page.Limit+1)))
	if err != nil {
		return err
	}
	var events []store.OutsourceJobEvent
	if err := cur.All(ctx, &events); err != nil {
		return err
	}
	next := ""
	if len(events) > page.Limit {
		events = events[:page.Limit]
		next = httpx.EncodeCursor(eventCursor{Before: events[len(events)-1].Seq})
	}
	ids := make([]string, len(events))
	for i, e := range events {
		ids[i] = e.Actor
	}
	us := a.usersByID(ctx, ids...)
	out := make([]outsourceJobEventView, len(events))
	for i, e := range events {
		out[i] = outsourceJobEventView{
			ID: e.ID, OutsourceJobID: e.OutsourceJobID, Action: e.Action, ObjectType: e.ObjectType, ObjectID: e.ObjectID,
			At: e.At.UTC(), Actor: us.actor(e.Actor), Changes: e.Changes, Reason: e.Reason,
			Automatic: e.Automatic,
		}
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(out, next))
	return nil
}
