package api_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

type m = map[string]any

const (
	processesPath = "/workshops/main/processes"
	bindingsPath  = "/workshops/main/bindings"
)

// world is a test environment with a server admin token.
type world struct {
	t     *testing.T
	env   *apitest.Env
	admin string
}

func newWorld(t *testing.T, env map[string]string) *world {
	t.Helper()
	e := apitest.New(t, apitest.WithEnv(env))
	return &world{t: t, env: e, admin: e.AdminToken(t, "root")}
}

func (w *world) do(method, path, token string, body any, opts ...apitest.CallOption) *apitest.Resp {
	w.t.Helper()
	return w.env.Do(w.t, method, path, token, body, opts...)
}

// status fails the test unless r has the wanted status, and returns r.
func (w *world) status(r *apitest.Resp, want int) *apitest.Resp {
	w.t.Helper()
	if r.Status != want {
		w.t.Fatalf("status %d, want %d: %s", r.Status, want, r.Body)
	}
	return r
}

// code asserts an error response with the status and error code.
func (w *world) code(r *apitest.Resp, status int, code string) *apitest.Resp {
	w.t.Helper()
	if r.Status != status || r.ErrorCode() != code {
		w.t.Fatalf("got %d %q, want %d %q: %s", r.Status, r.ErrorCode(), status, code, r.Body)
	}
	return r
}

// fieldError asserts a 400 naming the field with the field code.
func (w *world) fieldError(r *apitest.Resp, field, code string) {
	w.t.Helper()
	w.code(r, 400, "invalid_request")
	if got := r.FieldErrors()[field]; got != code {
		w.t.Fatalf("field %s: %q, want %q: %s", field, got, code, r.Body)
	}
}

func (w *world) user(sub string, mods ...func(*testutil.Token)) string {
	return w.env.Bearer(w.t, sub, mods...)
}

// signIn makes the user known to the users collection and returns the token.
func (w *world) signIn(sub string, mods ...func(*testutil.Token)) string {
	w.t.Helper()
	tok := w.user(sub, mods...)
	w.status(w.do("GET", "/me", tok, nil), 200)
	return tok
}

// bind creates a binding on the default workshop as the server admin.
func (w *world) bind(subjectType, subject string, roles ...string) *apitest.Resp {
	w.t.Helper()
	return w.status(w.do("POST", bindingsPath, w.admin,
		m{"subjectType": subjectType, "subject": subject, "roles": roles}), 201)
}

// addWorkshop inserts a second workshop; the API cannot create one.
func (w *world) addWorkshop(key string) {
	w.t.Helper()
	_, err := w.env.Store.Workshops().InsertOne(context.Background(),
		store.Workshop{ID: store.NewID(), Key: key, Name: "Workshop " + key})
	if err != nil {
		w.t.Fatal(err)
	}
}

// workshop returns the entry of key in GET /workshops as the caller sees it.
func (w *world) workshop(token, key string) (roles, scopes []string) {
	w.t.Helper()
	var out struct {
		Items []struct {
			Key      string   `json:"key"`
			MyRoles  []string `json:"myRoles"`
			MyScopes []string `json:"myScopes"`
		} `json:"items"`
	}
	w.status(w.do("GET", "/workshops", token, nil), 200).Decode(w.t, &out)
	for _, x := range out.Items {
		if x.Key == key {
			return x.MyRoles, x.MyScopes
		}
	}
	w.t.Fatalf("no workshop %q", key)
	return nil, nil
}

func (w *world) meRoles(token string) []string {
	w.t.Helper()
	var out struct {
		Roles []string `json:"roles"`
	}
	w.status(w.do("GET", "/me", token, nil), 200).Decode(w.t, &out)
	return out.Roles
}

func (w *world) wantStrings(what string, got []string, want ...string) {
	w.t.Helper()
	if !slices.Equal(got, want) {
		w.t.Errorf("%s: %v, want %v", what, got, want)
	}
}

// auditLines returns the audit log lines that contain every needle.
func (w *world) auditLines(needles ...string) []string {
	var out []string
	for _, l := range strings.Split(w.env.Logs.String(), "\n") {
		if !strings.Contains(l, `"msg":"audit"`) {
			continue
		}
		if !slices.ContainsFunc(needles, func(n string) bool { return !strings.Contains(l, n) }) {
			out = append(out, l)
		}
	}
	return out
}

func etag(r *apitest.Resp) string { return r.Header.Get("ETag") }
