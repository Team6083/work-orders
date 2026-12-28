package api

import (
	"net/http"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("GET "+apiPrefix+"/users", a.handle(a.searchUsers))
	})
}

type userView struct {
	ID      string            `json:"id"`
	Email   string            `json:"email"`
	Name    string            `json:"name"`
	Profile store.NameProfile `json:"profile,omitempty"`
}

// searchUsers serves GET /users?query=&limit= for those who choose people: to
// assign work or to bind individuals. The result is capped at
// auth.MaxSearchResults.
func (a *App) searchUsers(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return err
	}
	ok, err := a.Authorizer.HasAnyAnywhere(r.Context(), p, authz.WorkOrdersManage, authz.WorkshopManageMembers)
	if err != nil {
		return err
	}
	if !ok {
		return errForbidden()
	}
	page, aerr := httpx.ParsePage(r, auth.MaxSearchResults)
	if aerr != nil {
		return aerr
	}
	us, err := a.users.Search(r.Context(), r.URL.Query().Get("query"), page.Limit)
	if err != nil {
		return err
	}
	items := make([]userView, 0, len(us))
	for _, u := range us {
		items = append(items, userView{ID: u.ID, Email: u.Email, Name: u.Name, Profile: u.Profile})
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}
