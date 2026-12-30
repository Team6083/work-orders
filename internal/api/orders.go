package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/orders"
		mux.HandleFunc("GET "+base, a.handle(a.listOrders))
		mux.HandleFunc("POST "+base, a.handle(a.createOrder))
		mux.HandleFunc("GET "+base+"/{id}", a.handle(a.getOrder))
		mux.HandleFunc("PATCH "+base+"/{id}", a.handle(a.updateOrder))
	})
}

type manualPart struct {
	PartNumber   string `json:"partNumber"`
	Name         string `json:"name"`
	Revision     string `json:"revision"`
	Material     string `json:"material"`
	FileLocation string `json:"fileLocation"`
}

// check collects the format errors of a part entered by a person; prefix is
// like "items[2].part.".
func (p *manualPart) check(fe *httpx.FieldErrors, prefix string) {
	fe.Add(maxLength(prefix+"partNumber", p.PartNumber, maxPartNumber))
	fe.Add(httpx.CheckName(prefix+"name", p.Name, 1, maxPartName))
	fe.Add(maxLength(prefix+"revision", p.Revision, maxRevision))
	fe.Add(maxLength(prefix+"material", p.Material, maxMaterial))
	fe.Add(maxLength(prefix+"fileLocation", p.FileLocation, maxFileLocation))
}

// manualItem has only what a requester may set.
type manualItem struct {
	Part manualPart `json:"part"`
	itemInput
}

type orderCreate struct {
	Title    string       `json:"title"`
	Workshop *string      `json:"workshop"`
	Items    []manualItem `json:"items"`
	// Requester is refused: only a system may order for someone else.
	Requester json.RawMessage `json:"requester"`
}

// authenticateFor admits a caller who holds scope on some workshop. Orders and
// work orders of every workshop are visible to whoever may view any.
func (a *App) authenticateFor(r *http.Request, scope authz.Scope) (*auth.Principal, error) {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return nil, err
	}
	ok, err := a.Authorizer.HasAnyAnywhere(r.Context(), p, scope)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errForbidden()
	}
	return p, nil
}

func (a *App) createOrder(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var in orderCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if in.Requester != nil {
		return errForbidden()
	}
	var fe httpx.FieldErrors
	fe.Add(httpx.CheckName("title", in.Title, 1, maxTitle))
	fe.Add(itemCountError(len(in.Items)))
	if len(in.Items) <= maxItems {
		for i := range in.Items {
			prefix := fmt.Sprintf("items[%d].", i)
			in.Items[i].Part.check(&fe, prefix+"part.")
			in.Items[i].check(&fe, prefix)
		}
	}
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
	if !g.Has(authz.WorkOrdersCreate) {
		return errForbidden()
	}
	items := make([]itemInput, len(in.Items))
	for i, item := range in.Items {
		items[i] = item.itemInput
	}
	parts, err := a.checkReferences(ctx, ws.ID, items, nil)
	if err != nil {
		return err
	}
	s := submission{order: newOrder(ws.ID, in.Title, p.Sub, store.OrderSource{System: store.SystemManual}, now()), actor: p.Sub}
	for _, item := range in.Items {
		s.add(nil, store.Part(item.Part), item.itemInput, parts)
	}
	order, err := a.insert(ctx, s)
	if err != nil {
		return err
	}
	view, err := a.fullOrderView(ctx, &order)
	if err != nil {
		return err
	}
	writeCreated(w, apiPrefix+"/orders/"+order.ID, order.Version, view)
	return nil
}

func (a *App) findOrder(ctx context.Context, id string) (*store.Order, error) {
	var o store.Order
	if err := a.Store.Orders().FindOne(ctx, bson.M{"_id": id}).Decode(&o); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	return &o, nil
}

func (a *App) getOrder(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return err
	}
	o, err := a.findOrder(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	g, err := a.Authorizer.Grant(r.Context(), p, o.WorkshopID)
	if err != nil {
		return err
	}
	if !g.Has(authz.WorkOrdersView) {
		return errForbidden()
	}
	view, err := a.fullOrderView(r.Context(), o)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, o.Version, view)
	return nil
}

type orderUpdate struct {
	Title optional[string] `json:"title"`
}

func (a *App) updateOrder(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	o, err := a.findOrder(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	g, err := a.Authorizer.Grant(ctx, p, o.WorkshopID)
	if err != nil {
		return err
	}
	if o.RequesterID != p.Sub && !g.Has(authz.WorkOrdersManage) {
		return errForbidden()
	}
	if aerr := httpx.CheckIfMatch(r, o.Version); aerr != nil {
		return aerr
	}
	var in orderUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	switch {
	case !in.Title.Set:
	case in.Title.Value == nil:
		fe.Add(nullError("title"))
	default:
		fe.Add(httpx.CheckName("title", *in.Title.Value, 1, maxTitle))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	if in.Title.Set && *in.Title.Value != o.Title {
		old, title, t := o.Title, *in.Title.Value, now()
		res, err := a.Store.Orders().UpdateOne(ctx, bson.M{"_id": o.ID, "version": o.Version},
			bson.M{"$set": bson.M{"title": title, "updatedAt": t}, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		o.Title, o.UpdatedAt, o.Version = title, t, o.Version+1
		a.Audit.Log(ctx, audit.Entry{
			Actor: p.Sub, Action: "order_update", ObjectType: "order", ObjectID: o.ID,
			Changes: []audit.Change{{Field: "title", From: old, To: title}},
		})
	}
	view, err := a.fullOrderView(ctx, o)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, o.Version, view)
	return nil
}

// numberCursor continues a list ordered by number, newest first.
type numberCursor struct {
	Before int64 `json:"before"`
}

// orderProgress counts the work orders of the orders with one aggregation.
func (a *App) orderProgress(ctx context.Context, ids bson.A) (map[string]progressView, error) {
	count := func(status string) bson.M {
		return bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$status", status}}, 1, 0}}}
	}
	cur, err := a.Store.WorkOrders().Aggregate(ctx, mongo.Pipeline{
		{{Key: "$match", Value: bson.M{"orderId": bson.M{"$in": ids}}}},
		{{Key: "$group", Value: bson.M{
			"_id": "$orderId", "total": bson.M{"$sum": 1},
			"completed": count(store.StatusCompleted), "cancelled": count(store.StatusCancelled),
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
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	out := map[string]progressView{}
	for _, x := range rows {
		out[x.ID] = progressView{Total: x.Total, Completed: x.Completed, Cancelled: x.Cancelled}
	}
	return out, nil
}

func (a *App) listOrders(w http.ResponseWriter, r *http.Request) error {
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
	match := bson.M{}
	if q.Has("requester") {
		match["requesterId"] = personFilter(q.Get("requester"), p)
	}
	if q.Has("projectKey") {
		match["source.projectKey"] = q.Get("projectKey")
	}
	if q.Has("open") && q.Get("open") != "true" {
		return httpx.InvalidField("open", httpx.FieldInvalid, "Only true is supported.")
	}
	var c numberCursor
	ok, aerr := httpx.DecodeCursor(page.Cursor, &c)
	if aerr != nil {
		return aerr
	}
	if ok {
		match["no"] = bson.M{"$lt": c.Before}
	}
	pipeline := mongo.Pipeline{
		{{Key: "$match", Value: match}},
		{{Key: "$sort", Value: bson.D{{Key: "no", Value: -1}}}},
	}
	if q.Has("open") {
		pipeline = append(pipeline,
			bson.D{{Key: "$lookup", Value: bson.M{
				"from": store.CollWorkOrders, "localField": "_id", "foreignField": "orderId", "as": "open",
				"pipeline": bson.A{
					bson.M{"$match": bson.M{"status": bson.M{"$in": store.UnfinishedStatuses()}}},
					bson.M{"$limit": 1},
					bson.M{"$project": bson.M{"_id": 1}},
				},
			}}},
			bson.D{{Key: "$match", Value: bson.M{"open": bson.M{"$ne": bson.A{}}}}},
		)
	}
	pipeline = append(pipeline, bson.D{{Key: "$limit", Value: page.Limit + 1}})
	cur, err := a.Store.Orders().Aggregate(ctx, pipeline)
	if err != nil {
		return err
	}
	var orders []store.Order
	if err := cur.All(ctx, &orders); err != nil {
		return err
	}
	next := ""
	if len(orders) > page.Limit {
		orders = orders[:page.Limit]
		next = httpx.EncodeCursor(numberCursor{Before: orders[len(orders)-1].No})
	}
	ids, workshopIDs := bson.A{}, map[string]bool{}
	var userIDs []string
	for _, o := range orders {
		ids = append(ids, o.ID)
		workshopIDs[o.WorkshopID] = true
		userIDs = append(userIDs, o.RequesterID)
	}
	progress := map[string]progressView{}
	if len(ids) > 0 {
		if progress, err = a.orderProgress(ctx, ids); err != nil {
			return err
		}
	}
	keys, err := a.workshopKeys(ctx, workshopIDs)
	if err != nil {
		return err
	}
	us := a.usersByID(ctx, userIDs...)
	out := make([]orderView, len(orders))
	for i := range orders {
		out[i] = newOrderView(&orders[i], keys[orders[i].WorkshopID], us, progress[orders[i].ID])
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(out, next))
	return nil
}

// personFilter resolves "me" in a filter on a person.
func personFilter(v string, p *auth.Principal) string {
	if v == "me" {
		return p.Sub
	}
	return v
}
