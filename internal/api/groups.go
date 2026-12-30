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
		mux.HandleFunc("GET "+apiPrefix+"/work-order-groups", a.handle(a.listWorkOrderGroups))
	})
}

type groupView struct {
	// Process is null for work without a process.
	Process         *processRef `json:"process"`
	StockKey        string      `json:"stockKey"`
	StockPartID     *string     `json:"stockPartId"`
	StockSpec       string      `json:"stockSpec"`
	WorkOrderCount  int         `json:"workOrderCount"`
	Remaining       int         `json:"remaining"`
	UnassignedCount int         `json:"unassignedCount"`
	OverdueCount    int         `json:"overdueCount"`
	EarliestDueDate *string     `json:"earliestDueDate"`
}

type workOrderGroup struct {
	Key struct {
		ProcessID *string `bson:"processId"`
		StockKey  string  `bson:"stockKey"`
	} `bson:"_id"`
	StockPartID *string `bson:"stockPartId"`
	StockSpec   string  `bson:"stockSpec"`
	Count       int     `bson:"count"`
	Remaining   int     `bson:"remaining"`
	Unassigned  int     `bson:"unassigned"`
	Overdue     int     `bson:"overdue"`
	// Earliest is a DueSort, so it is store.NoDueDate when no work order of the
	// group has a date.
	Earliest string `bson:"earliest"`
}

// compareGroups puts groups with overdue work first, then the earliest due date.
func compareGroups(a, b workOrderGroup) int {
	late := func(g workOrderGroup) int {
		if g.Overdue > 0 {
			return 0
		}
		return 1
	}
	process := func(g workOrderGroup) string {
		if g.Key.ProcessID == nil {
			return ""
		}
		return *g.Key.ProcessID
	}
	return cmp.Or(
		cmp.Compare(late(a), late(b)),
		cmp.Compare(a.Earliest, b.Earliest),
		cmp.Compare(process(a), process(b)),
		cmp.Compare(a.Key.StockKey, b.Key.StockKey),
	)
}

// countIf sums the documents for which expr holds.
func countIf(expr any) bson.M {
	return bson.M{"$sum": bson.M{"$cond": bson.A{expr, 1, 0}}}
}

// listWorkOrderGroups collects the work that can be done together: the same
// process on the same stock.
func (a *App) listWorkOrderGroups(w http.ResponseWriter, r *http.Request) error {
	p, err := a.authenticateFor(r, authz.WorkOrdersView)
	if err != nil {
		return err
	}
	ctx := r.Context()
	q := r.URL.Query()
	today := a.today()
	and, err := a.workOrderFilter(ctx, q, p, today)
	if err != nil {
		return err
	}
	if !q.Has("status") {
		and = append(and, bson.M{"status": bson.M{"$in": []string{
			store.StatusSubmitted, store.StatusAccepted, store.StatusInProgress,
		}}})
	}
	cur, err := a.Store.WorkOrders().Aggregate(ctx, bson.A{
		bson.M{"$match": bson.M{"$and": and}},
		// The newest work order of a group names its stock.
		bson.M{"$sort": bson.D{{Key: "no", Value: -1}}},
		bson.M{"$group": bson.M{
			"_id":         bson.M{"processId": "$processId", "stockKey": "$stockKey"},
			"stockPartId": bson.M{"$first": "$stockPartId"},
			"stockSpec":   bson.M{"$first": "$stockSpec"},
			"count":       bson.M{"$sum": 1},
			"remaining":   bson.M{"$sum": "$counts.remaining"},
			"unassigned":  countIf(bson.M{"$eq": bson.A{bson.M{"$ifNull": bson.A{"$assigneeId", nil}}, nil}}),
			"overdue":     countIf(overdueExpr(today)),
			"earliest":    bson.M{"$min": "$dueSort"},
		}},
	})
	if err != nil {
		return err
	}
	var groups []workOrderGroup
	if err := cur.All(ctx, &groups); err != nil {
		return err
	}
	slices.SortFunc(groups, compareGroups)
	processIDs := map[string]bool{}
	for _, g := range groups {
		if g.Key.ProcessID != nil {
			processIDs[*g.Key.ProcessID] = true
		}
	}
	processes, err := findByIDs[store.Process](ctx, a.Store.Processes(), processIDs)
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, x := range processes {
		names[x.ID] = x.Name
	}
	out := make([]groupView, len(groups))
	for i, g := range groups {
		v := groupView{
			StockKey: g.Key.StockKey, StockPartID: g.StockPartID, StockSpec: g.StockSpec,
			WorkOrderCount: g.Count, Remaining: g.Remaining,
			UnassignedCount: g.Unassigned, OverdueCount: g.Overdue,
		}
		if id := g.Key.ProcessID; id != nil {
			v.Process = &processRef{ID: *id, Name: names[*id]}
		}
		if g.Earliest != store.NoDueDate {
			v.EarliestDueDate = &g.Earliest
		}
		out[i] = v
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}
