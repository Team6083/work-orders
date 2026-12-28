package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/testutil"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

func TestMain(m *testing.M) { testutil.TestMainWith(m, checkOperationCoverage) }

func me(t *testing.T, env *apitest.Env, token string) map[string]any {
	t.Helper()
	r := env.Do(t, "GET", "/me", token, nil)
	if r.Status != 200 {
		t.Fatalf("status %d: %s", r.Status, r.Body)
	}
	return r.JSON(t)
}

func wantJSON(t *testing.T, got map[string]any, want string) {
	t.Helper()
	var w map[string]any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, w) {
		t.Errorf("got %v, want %v", got, w)
	}
}

func TestMe(t *testing.T) {
	env := apitest.New(t, apitest.WithEnv(map[string]string{"ALLOWED_ROLES": "staff"}))
	users := auth.NewUsers(env.Store)

	wantJSON(t, me(t, env, env.Bearer(t, "alice", apitest.WithRealmRoles("staff"))), `{
		"sub": "alice", "name": "Test alice", "email": "alice@example.com",
		"roles": [], "isAdmin": false, "allowed": true, "profile": {"name": "Test alice"}}`)
	wantJSON(t, me(t, env, env.AdminToken(t, "root")), `{
		"sub": "root", "name": "Test root", "email": "root@example.com",
		"roles": ["admin"], "isAdmin": true, "allowed": true, "profile": {"name": "Test root"}}`)
	for _, sub := range []string{"alice", "root"} {
		if _, err := users.Get(context.Background(), sub); err != nil {
			t.Errorf("%s not stored: %v", sub, err)
		}
	}

	wantJSON(t, me(t, env, env.Bearer(t, "guest")), `{
		"sub": "guest", "name": "Test guest", "email": "guest@example.com",
		"roles": [], "isAdmin": false, "allowed": false, "profile": {"name": "Test guest"}}`)
	if _, err := users.Get(context.Background(), "guest"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("caller without a role was stored: %v", err)
	}

	// A token without name claims has no profile.
	bare := env.Bearer(t, "bare", func(tk *testutil.Token) { tk.Name, tk.Email = "", "" })
	wantJSON(t, me(t, env, bare), `{
		"sub": "bare", "name": "bare", "email": "", "roles": [], "isAdmin": false, "allowed": false}`)

	for name, token := range map[string]string{
		"no token":  "",
		"expired":   env.Issuer.Expired(t, "alice"),
		"bad token": "nonsense",
		"future iat": env.Bearer(t, "alice", func(tk *testutil.Token) {
			tk.IssuedAt = time.Now().Add(time.Hour)
		}),
	} {
		if r := env.Do(t, "GET", "/me", token, nil); r.Status != 401 || r.ErrorCode() != "unauthenticated" {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
}
