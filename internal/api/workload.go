package api

import (
	"cmp"
	"net/http"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/assignee-workload", a.handle(a.assigneeWorkload))
	})
}

type workloadCounts struct {
	AcceptedCount   int `json:"acceptedCount" bson:"accepted"`
	InProgressCount int `json:"inProgressCount" bson:"inProgress"`
	OverdueCount    int `json:"overdueCount" bson:"overdue"`
	Remaining       int `json:"remaining" bson:"remaining"`
}

type workloadView struct {
	Assignee actorView `json:"assignee"`
	workloadCounts
}

// assigneeWorkload tells how much accepted and started work each person has,
// and how much has nobody.
func (a *App) assigneeWorkload(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.authenticateFor(r, authz.WorkOrdersView); err != nil {
		return err
	}
	ctx := r.Context()
	cur, err := a.Store.WorkOrders().Aggregate(ctx, bson.A{
		bson.M{"$match": bson.M{"status": bson.M{"$in": []string{store.StatusAccepted, store.StatusInProgress}}}},
		bson.M{"$group": bson.M{
			"_id":        "$assigneeId",
			"accepted":   countIf(bson.M{"$eq": bson.A{"$status", store.StatusAccepted}}),
			"inProgress": countIf(bson.M{"$eq": bson.A{"$status", store.StatusInProgress}}),
			"overdue":    countIf(overdueExpr(a.today())),
			"remaining":  bson.M{"$sum": "$counts.remaining"},
		}},
	})
	if err != nil {
		return err
	}
	var groups []struct {
		AssigneeID *string        `bson:"_id"`
		Counts     workloadCounts `bson:",inline"`
	}
	if err := cur.All(ctx, &groups); err != nil {
		return err
	}
	var unassigned workloadCounts
	items := []workloadView{}
	ids := []string{}
	for _, g := range groups {
		if g.AssigneeID == nil {
			unassigned = g.Counts
			continue
		}
		ids = append(ids, *g.AssigneeID)
		items = append(items, workloadView{Assignee: actorView{ID: *g.AssigneeID}, workloadCounts: g.Counts})
	}
	us := a.usersByID(ctx, ids...)
	for i := range items {
		items[i].Assignee = us.actor(items[i].Assignee.ID)
	}
	total := func(v workloadView) int { return v.AcceptedCount + v.InProgressCount }
	slices.SortFunc(items, func(x, y workloadView) int {
		return cmp.Or(cmp.Compare(total(y), total(x)), cmp.Compare(x.Assignee.ID, y.Assignee.ID))
	})
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "unassigned": unassigned})
	return nil
}
