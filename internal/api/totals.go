package api

import (
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/work-order-totals", a.handle(a.workOrderTotals))
	})
}

type totalView struct {
	ItemID   string `json:"itemId"`
	Revision string `json:"revision"`
	Ordered  int    `json:"ordered"`
	Passed   int    `json:"passed"`
}

// workOrderTotals tells a sending system how much of each revision of an item
// of a project has been ordered and has passed.
func (a *App) workOrderTotals(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.authenticateFor(r, authz.WorkOrdersView); err != nil {
		return err
	}
	projectKey := r.URL.Query().Get("projectKey")
	if projectKey == "" {
		return httpx.InvalidField("projectKey", httpx.FieldRequired, "Field is required.")
	}
	ctx := r.Context()
	// Open work counts with what it is to make, or with what passed if that is
	// more; finished work only with what passed.
	ordered := bson.M{"$cond": bson.A{
		bson.M{"$in": bson.A{"$status", bson.A{store.StatusCompleted, store.StatusCancelled}}},
		"$counts.passed",
		bson.M{"$max": bson.A{"$quantity", "$counts.passed"}},
	}}
	cur, err := a.Store.WorkOrders().Aggregate(ctx, bson.A{
		bson.M{"$match": bson.M{"source.projectKey": projectKey, "source.system": bson.M{"$ne": store.SystemManual}}},
		bson.M{"$group": bson.M{
			"_id":     bson.M{"itemId": "$source.itemId", "revision": "$part.revision"},
			"ordered": bson.M{"$sum": ordered},
			"passed":  bson.M{"$sum": "$counts.passed"},
		}},
		bson.M{"$sort": bson.D{{Key: "_id.itemId", Value: 1}, {Key: "_id.revision", Value: 1}}},
	})
	if err != nil {
		return err
	}
	var groups []struct {
		Key struct {
			ItemID   string `bson:"itemId"`
			Revision string `bson:"revision"`
		} `bson:"_id"`
		Ordered int `bson:"ordered"`
		Passed  int `bson:"passed"`
	}
	if err := cur.All(ctx, &groups); err != nil {
		return err
	}
	out := make([]totalView, len(groups))
	for i, g := range groups {
		out[i] = totalView{ItemID: g.Key.ItemID, Revision: g.Key.Revision, Ordered: g.Ordered, Passed: g.Passed}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}
