package api

import (
	"net/http"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/stock-specs", a.handle(a.listStockSpecs))
	})
}

// maxStockSpecs is the most suggestions returned, and the default.
const maxStockSpecs = 20

// textKeyPrefix starts the stockKey of every stock named by text.
const textKeyPrefix = "text:"

type stockSpecView struct {
	StockKey  string `json:"stockKey" bson:"_id"`
	StockSpec string `json:"stockSpec" bson:"stockSpec"`
}

// prefixEnd is the smallest string after every string that starts with s, which
// must hold a character other than the last code point.
func prefixEnd(s string) string {
	r := []rune(s)
	for r[len(r)-1] == utf8.MaxRune {
		r = r[:len(r)-1]
	}
	r[len(r)-1]++
	// Surrogates are not characters; go on after them.
	if r[len(r)-1] == 0xD800 {
		r[len(r)-1] = 0xE000
	}
	return string(r)
}

// listStockSpecs suggests stock texts that were used before, so that the same
// stock gets written the same way.
func (a *App) listStockSpecs(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.authenticateFor(r, authz.WorkOrdersView); err != nil {
		return err
	}
	ctx := r.Context()
	page, aerr := httpx.ParsePage(r, maxStockSpecs)
	if aerr != nil {
		return aerr
	}
	query := r.URL.Query().Get("query")
	if e := maxLength("query", query, maxStockSpec); e != nil {
		return httpx.InvalidRequest("Invalid request.", *e)
	}
	// An empty or blank query gives no key: it matches every text.
	prefix := store.StockKey(nil, query)
	if prefix == "" {
		prefix = textKeyPrefix
	}
	cur, err := a.Store.WorkOrders().Aggregate(ctx, bson.A{
		// A range, not a regular expression, which cannot hold every character.
		bson.M{"$match": bson.M{"stockPartId": nil, "stockKey": bson.M{"$gte": prefix, "$lt": prefixEnd(prefix)}}},
		bson.M{"$sort": bson.D{{Key: "no", Value: -1}}},
		bson.M{"$group": bson.M{"_id": "$stockKey", "stockSpec": bson.M{"$first": "$stockSpec"}, "no": bson.M{"$first": "$no"}}},
		bson.M{"$sort": bson.D{{Key: "no", Value: -1}}},
		bson.M{"$limit": page.Limit},
	})
	if err != nil {
		return err
	}
	out := []stockSpecView{}
	if err := cur.All(ctx, &out); err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}
