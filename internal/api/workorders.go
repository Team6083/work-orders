package api

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/work-orders"
		mux.HandleFunc("GET "+base, a.handle(a.listWorkOrders))
		mux.HandleFunc("GET "+base+"/{id}", a.handle(a.getWorkOrder))
		mux.HandleFunc("PATCH "+base+"/{id}", a.handle(a.updateWorkOrder))
		mux.HandleFunc("GET "+base+"/{id}/events", a.handle(a.listWorkOrderEvents))
	})
}

// workOrderAccess is a caller who may see one work order, and what else the
// caller may do with it.
type workOrderAccess struct {
	Principal *auth.Principal
	WorkOrder *store.WorkOrder
	Grant     authz.Grant
}

func (w *workOrderAccess) requester() bool { return w.WorkOrder.RequesterID == w.Principal.Sub }

func (w *workOrderAccess) manage() bool { return w.Grant.Has(authz.WorkOrdersManage) }

// workOrderAccess authorizes r for the work order of the {id} path value: 401,
// 403 missing_role, 404, then 403.
func (a *App) workOrderAccess(r *http.Request) (*workOrderAccess, error) {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return nil, err
	}
	var wo store.WorkOrder
	if err := a.Store.WorkOrders().FindOne(r.Context(), bson.M{"_id": r.PathValue("id")}).Decode(&wo); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	g, err := a.Authorizer.Grant(r.Context(), p, wo.WorkshopID)
	if err != nil {
		return nil, err
	}
	if !g.Has(authz.WorkOrdersView) {
		return nil, errForbidden()
	}
	return &workOrderAccess{Principal: p, WorkOrder: &wo, Grant: g}, nil
}

// writeWorkOrder sends one work order with its ETag.
func (a *App) writeWorkOrder(ctx context.Context, w http.ResponseWriter, wo store.WorkOrder) error {
	views, _, err := a.workOrderViews(ctx, []store.WorkOrder{wo}, nil)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, wo.Version, views[0])
	return nil
}

func (a *App) getWorkOrder(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	return a.writeWorkOrder(r.Context(), w, *acc.WorkOrder)
}

// Sort orders of the work order list.
const (
	sortNewest = "newest"
	sortDue    = "due"
	sortUrgent = "urgent"
)

// workOrderCursor continues a work order list; it belongs to one sort order.
type workOrderCursor struct {
	Sort string `json:"sort"`
	Due  string `json:"due,omitempty"`
	No   int64  `json:"no"`
	// Set by sortUrgent only. Today is the date of the first page, so that
	// work does not turn overdue, and move, while the pages are read.
	Today string `json:"today,omitempty"`
	Late  int    `json:"late,omitempty"`
	Rank  int    `json:"rank,omitempty"`
}

// validUrgent reports whether the values of an urgent cursor can be continued.
func (c workOrderCursor) validUrgent() bool {
	return isDate(c.Today) && (c.Due == store.NoDueDate || isDate(c.Due)) &&
		c.Late >= 0 && c.Late <= 1 && c.Rank >= 0 && c.Rank <= 2 && c.No > 0
}

// urgentKeys are computed per work order for sortUrgent, smaller first: whether
// it is overdue and its priority.
type urgentKeys struct {
	Late int `bson:"urgentLate"`
	Rank int `bson:"urgentRank"`
}

// overdueExpr is the aggregation test for unfinished work that was due before
// today. dueSort is used because a null dueDate would compare as earlier.
func overdueExpr(today string) bson.M {
	return bson.M{"$and": bson.A{
		bson.M{"$in": bson.A{"$status", store.UnfinishedStatuses()}},
		bson.M{"$lt": bson.A{"$dueSort", today}},
	}}
}

// workOrderFilter turns the query into the clauses the work orders must match.
// today decides what is overdue.
func (a *App) workOrderFilter(ctx context.Context, q url.Values, p *auth.Principal, today string) (bson.A, error) {
	and := bson.A{}
	var fe httpx.FieldErrors
	eq := func(field string, v any) { and = append(and, bson.M{field: v}) }
	// Plain values: the parameter and the field it must equal.
	for _, f := range [][2]string{
		{"orderId", "orderId"}, {"machine", "machine"},
		{"projectKey", "source.projectKey"}, {"itemId", "source.itemId"},
	} {
		if q.Has(f[0]) {
			eq(f[1], q.Get(f[0]))
		}
	}
	// Enumerations.
	for _, f := range []struct {
		param, field string
		allowed      []string
	}{
		{"priority", "priority", []string{store.PriorityLow, store.PriorityNormal, store.PriorityHigh}},
		{"fulfillment", "fulfillment", []string{store.FulfillmentInHouse, store.FulfillmentOutsourced}},
		{"system", "source.system", []string{store.SystemPartNumbers, store.SystemManual}},
	} {
		if q.Has(f.param) {
			fe.Add(enumError(f.param, q.Get(f.param), f.allowed...))
			eq(f.field, q.Get(f.param))
		}
	}
	if q.Has("status") {
		statuses := strings.Split(q.Get("status"), ",")
		for _, s := range statuses {
			if e := enumError("status", s, store.Statuses()...); e != nil {
				fe.Add(e)
				break
			}
		}
		eq("status", bson.M{"$in": statuses})
	}
	if q.Has("requester") {
		eq("requesterId", personFilter(q.Get("requester"), p))
	}
	if q.Has("assignee") {
		if v := q.Get("assignee"); v == "none" {
			eq("assigneeId", nil)
		} else {
			eq("assigneeId", personFilter(v, p))
		}
	}
	if q.Has("processId") {
		if v := q.Get("processId"); v == "none" {
			eq("processId", nil)
		} else {
			eq("processId", v)
		}
	}
	if q.Has("stockKey") {
		if v := q.Get("stockKey"); v == "none" {
			eq("stockKey", "")
		} else {
			eq("stockKey", v)
		}
	}
	if q.Has("outsourceJobId") {
		if v := q.Get("outsourceJobId"); v == "none" {
			eq("outsourceJobId", nil)
		} else {
			eq("outsourceJobId", v)
		}
	}
	if q.Has("outsourceStage") {
		fe.Add(enumError("outsourceStage", q.Get("outsourceStage"), store.Stages()...))
	}
	if q.Has("overdue") {
		if q.Get("overdue") != "true" {
			fe.Add(fieldErr("overdue", httpx.FieldInvalid, "Only true is supported."))
		}
		eq("status", bson.M{"$in": store.UnfinishedStatuses()})
		// A comparison with a string never matches a null due date.
		eq("dueDate", bson.M{"$lt": today})
	}
	if q.Has("dueBefore") {
		v := q.Get("dueBefore")
		fe.Add(dateError("dueBefore", &v))
		eq("dueDate", bson.M{"$lte": v})
	}
	if aerr := fe.Err(); aerr != nil {
		return nil, aerr
	}
	// Only the job knows its stage.
	if q.Has("outsourceStage") {
		ids, err := a.outsourceJobIDs(ctx, q.Get("outsourceStage"))
		if err != nil {
			return nil, err
		}
		// A clause of its own, to combine with outsourceJobId.
		eq("outsourceJobId", bson.M{"$in": ids})
	}
	return and, nil
}

// outsourceJobIDs are the ids of the jobs in the stage.
func (a *App) outsourceJobIDs(ctx context.Context, stage string) (bson.A, error) {
	cur, err := a.Store.OutsourceJobs().Find(ctx, bson.M{"stage": stage},
		options.Find().SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	var jobs []store.OutsourceJob
	if err := cur.All(ctx, &jobs); err != nil {
		return nil, err
	}
	// $in needs an array, also when there is no such job.
	ids := bson.A{}
	for _, j := range jobs {
		ids = append(ids, j.ID)
	}
	return ids, nil
}

func (a *App) listWorkOrders(w http.ResponseWriter, r *http.Request) error {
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
	if e := enumError("sort", order, sortNewest, sortDue, sortUrgent); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	var c workOrderCursor
	ok, aerr := httpx.DecodeCursor(page.Cursor, &c)
	if aerr != nil {
		return aerr
	}
	if ok && c.Sort != order {
		return httpx.InvalidField("cursor", httpx.FieldInvalid, "cursor belongs to another sort order.")
	}
	today := a.today()
	if ok && order == sortUrgent {
		if !c.validUrgent() {
			return httpx.InvalidField("cursor", httpx.FieldInvalid, "cursor is not valid.")
		}
		today = c.Today
	}
	and, err := a.workOrderFilter(ctx, q, p, today)
	if err != nil {
		return err
	}
	var by bson.D
	switch order {
	case sortNewest:
		by = bson.D{{Key: "no", Value: -1}}
		if ok {
			and = append(and, bson.M{"no": bson.M{"$lt": c.No}})
		}
	case sortDue:
		by = bson.D{{Key: "dueSort", Value: 1}, {Key: "no", Value: 1}}
		if ok {
			and = append(and, bson.M{"$or": bson.A{
				bson.M{"dueSort": bson.M{"$gt": c.Due}},
				bson.M{"dueSort": c.Due, "no": bson.M{"$gt": c.No}},
			}})
		}
	case sortUrgent:
		if !q.Has("status") {
			and = append(and, bson.M{"status": bson.M{"$in": store.UnfinishedStatuses()}})
		}
	}
	filter := bson.M{}
	if len(and) > 0 {
		filter["$and"] = and
	}
	var wos []store.WorkOrder
	var keys []urgentKeys
	if order == sortUrgent {
		var after *workOrderCursor
		if ok {
			after = &c
		}
		wos, keys, err = a.urgentWorkOrders(ctx, filter, today, after, page.Limit+1)
	} else {
		var cur *mongo.Cursor
		cur, err = a.Store.WorkOrders().Find(ctx, filter, options.Find().SetSort(by).SetLimit(int64(page.Limit+1)))
		if err == nil {
			err = cur.All(ctx, &wos)
		}
	}
	if err != nil {
		return err
	}
	next := ""
	if len(wos) > page.Limit {
		wos = wos[:page.Limit]
		last := wos[len(wos)-1]
		c = workOrderCursor{Sort: order, No: last.No}
		switch order {
		case sortDue:
			c.Due = last.DueSort
		case sortUrgent:
			k := keys[len(wos)-1]
			c.Due, c.Today, c.Late, c.Rank = last.DueSort, today, k.Late, k.Rank
		}
		next = httpx.EncodeCursor(c)
	}
	views, _, err := a.workOrderViews(ctx, wos, nil)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(views, next))
	return nil
}

// urgentWorkOrders reads up to limit work orders matching filter, the most
// urgent first, starting after the cursor if there is one. The keys of each are
// returned beside it, for the next cursor.
func (a *App) urgentWorkOrders(ctx context.Context, filter bson.M, today string, after *workOrderCursor, limit int) ([]store.WorkOrder, []urgentKeys, error) {
	pipeline := bson.A{
		bson.M{"$match": filter},
		bson.M{"$set": bson.M{
			"urgentLate": bson.M{"$cond": bson.A{overdueExpr(today), 0, 1}},
			"urgentRank": bson.M{"$switch": bson.M{
				"branches": bson.A{
					bson.M{"case": bson.M{"$eq": bson.A{"$priority", store.PriorityHigh}}, "then": 0},
					bson.M{"case": bson.M{"$eq": bson.A{"$priority", store.PriorityLow}}, "then": 2},
				},
				"default": 1,
			}},
		}},
	}
	sort := bson.D{{Key: "urgentLate", Value: 1}, {Key: "urgentRank", Value: 1}, {Key: "dueSort", Value: 1}, {Key: "no", Value: 1}}
	if after != nil {
		// Later in that order: equal in the first keys and greater in the next.
		values := []any{after.Late, after.Rank, after.Due, after.No}
		later := bson.A{}
		for i, key := range sort {
			clause := bson.M{key.Key: bson.M{"$gt": values[i]}}
			for j := range i {
				clause[sort[j].Key] = values[j]
			}
			later = append(later, clause)
		}
		pipeline = append(pipeline, bson.M{"$match": bson.M{"$or": later}})
	}
	pipeline = append(pipeline, bson.M{"$sort": sort}, bson.M{"$limit": limit})
	cur, err := a.Store.WorkOrders().Aggregate(ctx, pipeline)
	if err != nil {
		return nil, nil, err
	}
	var rows []struct {
		WorkOrder store.WorkOrder `bson:",inline"`
		Keys      urgentKeys      `bson:",inline"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, nil, err
	}
	wos, keys := make([]store.WorkOrder, len(rows)), make([]urgentKeys, len(rows))
	for i, r := range rows {
		wos[i], keys[i] = r.WorkOrder, r.Keys
	}
	return wos, keys, nil
}

type eventView struct {
	ID          string         `json:"id"`
	WorkOrderID string         `json:"workOrderId"`
	Action      string         `json:"action"`
	ObjectType  string         `json:"objectType"`
	ObjectID    string         `json:"objectId"`
	At          time.Time      `json:"at"`
	Actor       actorView      `json:"actor"`
	OnBehalfOf  *actorView     `json:"onBehalfOf"`
	Changes     []store.Change `json:"changes"`
	Reason      *string        `json:"reason"`
	Automatic   bool           `json:"automatic"`
}

// eventCursor continues a history, newest first.
type eventCursor struct {
	Before int64 `json:"before"`
}

func (a *App) listWorkOrderEvents(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workOrderAccess(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	filter := bson.M{"workOrderId": acc.WorkOrder.ID}
	var c eventCursor
	ok, aerr := httpx.DecodeCursor(page.Cursor, &c)
	if aerr != nil {
		return aerr
	}
	if ok {
		filter["seq"] = bson.M{"$lt": c.Before}
	}
	cur, err := a.Store.WorkOrderEvents().Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "seq", Value: -1}}).SetLimit(int64(page.Limit+1)))
	if err != nil {
		return err
	}
	var events []store.WorkOrderEvent
	if err := cur.All(ctx, &events); err != nil {
		return err
	}
	next := ""
	if len(events) > page.Limit {
		events = events[:page.Limit]
		next = httpx.EncodeCursor(eventCursor{Before: events[len(events)-1].Seq})
	}
	var ids []string
	for _, e := range events {
		ids = append(ids, e.Actor)
		if e.OnBehalfOf != nil {
			ids = append(ids, *e.OnBehalfOf)
		}
	}
	us := a.usersByID(ctx, ids...)
	out := make([]eventView, len(events))
	for i, e := range events {
		out[i] = eventView{
			ID: e.ID, WorkOrderID: e.WorkOrderID, Action: e.Action, ObjectType: e.ObjectType, ObjectID: e.ObjectID,
			At: e.At.UTC(), Actor: us.actor(e.Actor), Changes: e.Changes, Reason: e.Reason,
			Automatic: e.Automatic,
		}
		if e.OnBehalfOf != nil {
			person := us.actor(*e.OnBehalfOf)
			out[i].OnBehalfOf = &person
		}
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(out, next))
	return nil
}
