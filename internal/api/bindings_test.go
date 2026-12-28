package api_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/team6083/work-orders/internal/testutil"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

// renamed gives the token a new name and a later "iat", so that the user
// snapshot is replaced.
func renamed(name string) func(*testutil.Token) {
	return func(tk *testutil.Token) {
		tk.Name = name
		tk.IssuedAt = time.Now().Add(10 * time.Second)
	}
}

func TestBindingLifecycle(t *testing.T) {
	w := newWorld(t, nil)
	w.signIn("root", func(tk *testutil.Token) {
		tk.RealmRoles = []string{testutil.AdminRole}
		tk.IssuedAt = time.Now().Add(-10 * time.Second)
	})
	w.signIn("alice", func(tk *testutil.Token) { tk.IssuedAt = time.Now().Add(-10 * time.Second) })

	// Roles are stored in table order.
	r := w.bind("user", "alice", "inspector", "maker")
	b := r.JSON(t)
	path := bindingsPath + "/" + b["id"].(string)
	if r.Header.Get("Location") != "/api/v1"+path || etag(r) != `"1"` || b["scopeType"] != "workshop" || b["scopeKey"] != "main" ||
		b["subject"] != "alice" || b["subjectDisplay"] != "Test alice" || b["createdBy"].(m)["id"] != "root" ||
		b["createdBy"].(m)["name"] != "Test root" || b["subjectProfile"].(m)["name"] != "Test alice" {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	if roles := b["roles"].([]any); len(roles) != 2 || roles[0] != "maker" || roles[1] != "inspector" {
		t.Fatalf("roles: %v", roles)
	}
	group := w.bind("group", "/example", "maker").JSON(t)
	if group["subjectDisplay"] != "/example" || group["subjectProfile"] != nil {
		t.Fatalf("%v", group)
	}
	w.code(w.do("POST", bindingsPath, w.admin, m{"subjectType": "user", "subject": "alice", "roles": []string{"admin"}}),
		409, "binding_exists")

	// Names follow the users, also on bindings made before a rename.
	w.signIn("alice", renamed("Alice B"))
	w.signIn("root", renamed("Root B"), func(tk *testutil.Token) { tk.RealmRoles = []string{testutil.AdminRole} })
	list := func(query string) (items []any, next string) {
		out := w.status(w.do("GET", bindingsPath+query, w.admin, nil), 200).JSON(t)
		next, _ = out["nextCursor"].(string)
		return out["items"].([]any), next
	}
	items, next := list("?limit=1")
	if len(items) != 1 || next == "" || items[0].(m)["subjectDisplay"] != "Alice B" ||
		items[0].(m)["createdBy"].(m)["name"] != "Root B" {
		t.Fatalf("%v %q", items, next)
	}
	items, next = list("?limit=1&cursor=" + next)
	if len(items) != 1 || next != "" || items[0].(m)["id"] != group["id"] {
		t.Fatalf("second page: %v %q", items, next)
	}
	w.fieldError(w.do("GET", bindingsPath+"?limit=0", w.admin, nil, apitest.InvalidRequest()), "limit", "invalid")

	// The same set in another order changes nothing.
	r = w.status(w.do("PATCH", path, w.admin, m{"roles": []string{"inspector", "maker"}}, apitest.IfMatch(`"1"`)), 200)
	if etag(r) != `"1"` || len(w.auditLines(`"action":"binding_update"`)) != 0 {
		t.Fatalf("no-op: %s %v", etag(r), w.auditLines(`"action":"binding_update"`))
	}
	w.code(w.do("PATCH", path, w.admin, m{"roles": []string{"maker", "inspector"}}, apitest.IfMatch(`"9"`)),
		412, "version_conflict")

	r = w.status(w.do("PATCH", path, w.admin, m{"roles": []string{"production_manager"}}, apitest.IfMatch(`"1"`)), 200)
	if etag(r) != `"2"` || r.JSON(t)["version"] != float64(2) {
		t.Fatalf("%s", r.Body)
	}
	// The group binding adds to the personal one.
	roles, _ := w.workshop(w.user("alice", apitest.WithGroups("/example/mech")), "main")
	w.wantStrings("after PATCH", roles, "maker", "production_manager")

	w.code(w.do("DELETE", path, w.admin, nil, apitest.InvalidRequest()), 428, "if_match_required")
	w.code(w.do("DELETE", path, w.admin, nil, apitest.IfMatch(`"1"`)), 412, "version_conflict")
	w.fieldError(w.do("DELETE", path, w.admin, nil, apitest.IfMatch("2"), apitest.InvalidRequest()), "If-Match", "invalid")
	w.status(w.do("DELETE", path, w.admin, nil, apitest.IfMatch(`"2"`)), 204)
	w.code(w.do("DELETE", path, w.admin, nil, apitest.IfMatch(`"2"`)), 404, "not_found")

	for _, want := range [][]string{
		{`"action":"binding_create"`, `"actor":"root"`, `{"field":"scope","from":null,"to":"workshop:main"}`,
			`{"field":"roles","from":null,"to":["maker","inspector"]}`},
		{`"action":"binding_update"`, `{"field":"roles","from":["maker","inspector"],"to":["production_manager"]}`},
		{`"action":"binding_delete"`, `{"field":"subject","from":"alice","to":null}`},
	} {
		if len(w.auditLines(want...)) != 1 {
			t.Errorf("no record with %v in %v", want, w.auditLines())
		}
	}
}

func TestBindingValidation(t *testing.T) {
	w := newWorld(t, nil)
	post := func(subjectType, subject string, roles any) *apitest.Resp {
		return w.do("POST", bindingsPath, w.admin,
			m{"subjectType": subjectType, "subject": subject, "roles": roles}, apitest.InvalidRequest())
	}
	ok := []string{"maker"}
	w.fieldError(post("group", "/a", []string{}), "roles", "required")
	w.fieldError(post("group", "/a", nil), "roles", "required")
	w.fieldError(post("group", "/a", []string{"maker", "maker"}), "roles", "duplicate")
	w.fieldError(post("group", "/a", []string{"maker", "viewer"}), "roles", "invalid")
	w.fieldError(post("", "/a", ok), "subjectType", "required")
	w.fieldError(post("team", "/a", ok), "subjectType", "invalid")
	w.fieldError(post("group", "", ok), "subject", "required")
	w.fieldError(post("group", "a", ok), "subject", "invalid")
	w.fieldError(post("group", "/a ", ok), "subject", "surrounding_whitespace")
	w.fieldError(post("realm_role", strings.Repeat("r", 256), ok), "subject", "too_long")
	w.fieldError(post("client_role", "no-colon", ok), "subject", "invalid")
	w.fieldError(post("client_role", ":role", ok), "subject", "invalid")
	w.fieldError(post("user", "never-signed-in", ok), "subject", "not_found")

	b := w.bind("group", "/a", "maker").JSON(t)
	path := bindingsPath + "/" + b["id"].(string)
	patch := func(body m) *apitest.Resp {
		return w.do("PATCH", path, w.admin, body, apitest.IfMatch(`"1"`), apitest.InvalidRequest())
	}
	w.fieldError(patch(m{}), "roles", "required")
	w.fieldError(patch(m{"roles": []string{}}), "roles", "required")
	w.fieldError(patch(m{"roles": []string{"nope"}}), "roles", "invalid")
	w.fieldError(patch(m{"subject": "/b"}), "subject", "unknown_field")
}

func TestBindingPermissions(t *testing.T) {
	w := newWorld(t, nil)
	b := w.bind("group", "/a", "maker").JSON(t)
	path := bindingsPath + "/" + b["id"].(string)

	boss := w.signIn("boss")
	w.bind("user", "boss", "production_manager")
	body := m{"subjectType": "group", "subject": "/b", "roles": []string{"maker"}}
	w.code(w.do("GET", bindingsPath, boss, nil), 403, "forbidden")
	w.code(w.do("POST", bindingsPath, boss, body), 403, "forbidden")
	w.code(w.do("PATCH", path, boss, m{"roles": []string{"admin"}}, apitest.IfMatch(`"1"`)), 403, "forbidden")
	w.code(w.do("DELETE", path, boss, nil, apitest.IfMatch(`"1"`)), 403, "forbidden")

	// The admin role on the workshop is enough.
	lead := w.signIn("lead")
	w.bind("user", "lead", "admin")
	w.status(w.do("POST", bindingsPath, lead, body), 201)

	w.code(w.do("GET", "/workshops/nope/bindings", boss, nil), 404, "not_found")
	w.code(w.do("POST", "/workshops/nope/bindings", boss, body), 404, "not_found")
}

func TestConcurrentBindingPatch(t *testing.T) {
	w := newWorld(t, nil)
	for i, subject := range []string{"/a", "/b", "/c", "/d", "/e"} {
		b := w.bind("group", subject, "maker").JSON(t)
		path := bindingsPath + "/" + b["id"].(string)
		var wg sync.WaitGroup
		res := make([]*apitest.Resp, 2)
		for j, role := range []string{"inspector", "admin"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res[j] = w.env.Do(t, "PATCH", path, w.admin, m{"roles": []string{role}}, apitest.IfMatch(`"1"`))
			}()
		}
		wg.Wait()
		a, c := res[0], res[1]
		if a.Status > c.Status {
			a, c = c, a
		}
		w.status(a, 200)
		w.code(c, 412, "version_conflict")
		if got := len(w.auditLines(`"action":"binding_update"`)); got != i+1 {
			t.Fatalf("records: %d after %d rounds", got, i+1)
		}
	}
}
