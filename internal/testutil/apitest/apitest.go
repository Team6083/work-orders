// Package apitest builds the complete HTTP handler for end-to-end tests. It is
// separate from testutil because it imports internal/api; tests inside package
// api must therefore be external (package api_test).
package apitest

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/team6083/work-orders/internal/api"
	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/config"
	"github.com/team6083/work-orders/internal/metrics"
	"github.com/team6083/work-orders/internal/partbook"
	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
)

// Env is a running test service.
type Env struct {
	Handler http.Handler // the full API handler with middleware
	Server  *httptest.Server
	Store   *store.Store
	Issuer  *testutil.Issuer
	Config  *config.Config
	Metrics *metrics.Metrics
	Deps    api.Deps
	Logs    *LogBuffer
}

// Option adjusts the environment before the handler is built.
type Option func(*options)

type options struct {
	env    map[string]string
	mutate func(*api.Deps)
}

// WithEnv overrides configuration variables (see testutil.Config).
func WithEnv(kv map[string]string) Option { return func(o *options) { o.env = kv } }

// WithDeps lets a test fill in or replace dependencies,
// for example the Authenticator.
func WithDeps(f func(*api.Deps)) Option {
	return func(o *options) {
		prev := o.mutate
		o.mutate = func(d *api.Deps) {
			if prev != nil {
				prev(d)
			}
			f(d)
		}
	}
}

// New starts MongoDB (shared per package), an OIDC issuer and the API handler
// with a test configuration. Close is registered with t.Cleanup.
func New(t *testing.T, opts ...Option) *Env {
	t.Helper()
	var o options
	for _, f := range opts {
		f(&o)
	}
	st := testutil.NewStore(t)
	if err := st.EnsureDefaultWorkshop(t.Context()); err != nil {
		t.Fatalf("default workshop: %v", err)
	}
	iss := testutil.NewIssuer(t)
	cfg := testutil.Config(t, iss.URL, o.env)
	logs := &LogBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	m := metrics.New()
	deps := api.Deps{
		Store: st, Logger: logger, Audit: audit.New(logger), Config: cfg, Metrics: m,
		Authorizer: authz.NewLocal(st),
		Partbook: partbook.New(partbook.Options{
			BaseURL: cfg.PartbookBaseURL, Issuer: cfg.OIDCIssuer, Timeout: cfg.PartbookTimeout,
			ClientID: cfg.ServiceClientID, ClientSecret: cfg.ServiceClientSecret,
		}),
		Version: "test", Commit: "test",
	}
	deps.Authenticator = &auth.Authenticator{
		Verifier: auth.NewVerifier(cfg, auth.VerifierOptions{Logger: logger}),
		Users:    auth.NewUsers(st),
		Logger:   logger,
	}
	if o.mutate != nil {
		o.mutate(&deps)
	}
	h := api.NewRouter(deps)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Env{Handler: h, Server: srv, Store: st, Issuer: iss, Config: cfg, Metrics: m, Deps: deps, Logs: logs}
}
