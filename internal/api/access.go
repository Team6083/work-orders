package api

import (
	"net/http"
	"regexp"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

var workshopKeyRe = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

func errForbidden() *httpx.APIError {
	return httpx.Forbidden("You do not have permission to do this.")
}

// workshopAccess is an authorized caller of one workshop.
type workshopAccess struct {
	Principal *auth.Principal
	Workshop  *store.Workshop
}

// workshopAccess authorizes r for scope on the workshop of the {key} path
// value. The order is fixed: 401, 403 missing_role, 404 unknown workshop, then
// 403 for the missing scope.
func (a *App) workshopAccess(r *http.Request, scope authz.Scope) (*workshopAccess, error) {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return nil, err
	}
	key := r.PathValue("key")
	if !workshopKeyRe.MatchString(key) {
		return nil, httpx.NotFound("Not found.")
	}
	var ws store.Workshop
	if err := a.Store.Workshops().FindOne(r.Context(), bson.M{"key": key}).Decode(&ws); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	g, err := a.Authorizer.Grant(r.Context(), p, ws.ID)
	if err != nil {
		return nil, err
	}
	if !g.Has(scope) {
		return nil, errForbidden()
	}
	return &workshopAccess{Principal: p, Workshop: &ws}, nil
}
