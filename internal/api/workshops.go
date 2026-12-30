package api

import (
	"net/http"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/workshops", a.handle(a.listWorkshops))
		mux.HandleFunc("GET "+apiPrefix+"/roles", a.handle(a.listRoles))
	})
}

type workshopView struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	IsDefault bool   `json:"isDefault"`
	// StockPartsEnabled tells a client whether stock parts can be searched.
	StockPartsEnabled bool          `json:"stockPartsEnabled"`
	MyRoles           []string      `json:"myRoles"`
	MyScopes          []authz.Scope `json:"myScopes"`
}

func (a *App) listWorkshops(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	cur, err := a.Store.Workshops().Find(ctx, bson.M{}, options.Find().SetSort(
		bson.D{{Key: "isDefault", Value: -1}, {Key: "key", Value: 1}}))
	if err != nil {
		return err
	}
	var ws []store.Workshop
	if err := cur.All(ctx, &ws); err != nil {
		return err
	}
	ids := make([]string, len(ws))
	for i := range ws {
		ids[i] = ws[i].ID
	}
	grants, err := a.Authorizer.Grants(ctx, p, ids)
	if err != nil {
		return err
	}
	out := make([]workshopView, len(ws))
	for i, x := range ws {
		g := grants[x.ID]
		out[i] = workshopView{Key: x.Key, Name: x.Name, IsDefault: x.IsDefault,
			StockPartsEnabled: a.Partbook.Configured(), MyRoles: g.Roles, MyScopes: g.Scopes}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

type roleView struct {
	Key     string        `json:"key"`
	Name    string        `json:"name"`
	BuiltIn bool          `json:"builtIn"`
	Scopes  []authz.Scope `json:"scopes"`
}

func (a *App) listRoles(w http.ResponseWriter, r *http.Request) error {
	if _, err := a.Authenticator.Authenticate(r); err != nil {
		return err
	}
	var out []roleView
	for _, x := range authz.Roles() {
		out = append(out, roleView{Key: x.Key, Name: x.Name, BuiltIn: true, Scopes: x.Scopes})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}
