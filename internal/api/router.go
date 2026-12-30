// Package api holds the business HTTP handlers. Each resource lives in its own
// file and registers its routes from an init function through register, so
// adding a resource never requires editing this file.
//
// Tests that use testutil/apitest must be external (package api_test) because
// it imports this package.
package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/config"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/metrics"
	"github.com/team6083/work-orders/internal/partbook"
	"github.com/team6083/work-orders/internal/store"
)

// Authenticator turns a request's credentials into a caller identity
// (implemented by auth.Authenticator).
type Authenticator interface {
	// Authenticate verifies the bearer token of r. There is no anonymous
	// access: a request without a token fails. Failures are *auth.Error
	// values; map them with auth.AsAPIError.
	Authenticate(r *http.Request) (*auth.Principal, error)
}

// Deps is everything handlers need.
type Deps struct {
	Store         *store.Store
	Logger        *slog.Logger
	Audit         *audit.Logger
	Config        *config.Config
	Metrics       *metrics.Metrics
	Authenticator Authenticator
	Authorizer    authz.Authorizer
	// Partbook reads the parts catalog; nil, like an unconfigured one, means
	// there is none.
	Partbook *partbook.Client
	Version  string
	Commit   string
	// Clock tells the time that decides what is overdue; nil means time.Now.
	Clock func() time.Time
}

type registrar func(mux *httpx.Mux, a *App)

var registrars []registrar

// register is called from init functions in the per-resource files.
func register(r registrar) { registrars = append(registrars, r) }

// NewRouter builds the full API handler: every registered route wrapped in the
// standard middleware chain.
func NewRouter(d Deps) http.Handler {
	mux := httpx.NewMux()
	a := newApp(d)
	for _, r := range registrars {
		r(mux, a)
	}
	var origins []string
	if d.Config != nil {
		origins = d.Config.CORSAllowedOrigins
	}
	return httpx.Wrap(mux, httpx.Options{
		Logger: d.Logger, Metrics: d.Metrics, Version: d.Version, Commit: d.Commit, CORSOrigins: origins,
	})
}

// RoutePatterns returns the ServeMux pattern ("GET /api/v1/me") of every
// registered route. Used by the OpenAPI contract test.
func RoutePatterns() []string {
	mux := httpx.NewMux()
	a := newApp(Deps{})
	for _, r := range registrars {
		r(mux, a)
	}
	return mux.Patterns()
}
