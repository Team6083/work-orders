package api_test

import (
	"context"
	"testing"

	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

var (
	baseScopes = []string{"work_orders:view", "work_orders:create"}
	allScopes  = []string{
		"work_orders:view", "work_orders:create", "work_orders:produce", "work_orders:inspect", "work_orders:manage",
		"workshop:manage_members", "workshop:manage_settings",
	}
)

func TestListWorkshops(t *testing.T) {
	w := newWorld(t, nil)
	w.addWorkshop("annex")

	got := w.status(w.do("GET", "/workshops", w.user("alice"), nil), 200).JSON(t)
	items := got["items"].([]any)
	// The default workshop comes first, then the others by key.
	if len(items) != 2 || items[0].(m)["key"] != "main" || items[1].(m)["key"] != "annex" {
		t.Fatalf("%v", items)
	}
	first := items[0].(m)
	if first["name"] != "Main" || first["isDefault"] != true || first["stockPartsEnabled"] != false {
		t.Fatalf("%v", first)
	}

	roles, scopes := w.workshop(w.user("alice"), "main")
	w.wantStrings("roles without a binding", roles)
	w.wantStrings("scopes without a binding", scopes, baseScopes...)
	w.wantStrings("/me without a binding", w.meRoles(w.user("alice")))

	roles, scopes = w.workshop(w.admin, "annex")
	w.wantStrings("server admin roles", roles, "admin")
	w.wantStrings("server admin scopes", scopes, allScopes...)
	w.wantStrings("server admin /me", w.meRoles(w.admin), "admin")
}

func TestRolesAddUp(t *testing.T) {
	w := newWorld(t, nil)
	alice := w.signIn("alice", apitest.WithGroups("/example/mech"))
	w.bind("user", "alice", "inspector")
	w.bind("group", "/example/mech", "maker")

	roles, scopes := w.workshop(alice, "main")
	w.wantStrings("roles", roles, "maker", "inspector")
	w.wantStrings("scopes", scopes,
		"work_orders:view", "work_orders:create", "work_orders:produce", "work_orders:inspect")
	w.wantStrings("/me", w.meRoles(alice), "maker", "inspector")
}

func TestSubjectsThroughTheAPI(t *testing.T) {
	w := newWorld(t, nil)
	w.bind("group", "/a", "maker")
	w.bind("realm_role", "qc", "inspector")
	w.bind("client_role", "portal:lead", "production_manager")

	for name, tc := range map[string]struct {
		token string
		want  []string
	}{
		"the group":   {w.user("u", apitest.WithGroups("/a")), []string{"maker"}},
		"a subgroup":  {w.user("u", apitest.WithGroups("/a/b")), []string{"maker"}},
		"/ab":         {w.user("u", apitest.WithGroups("/ab")), nil},
		"flat group":  {w.user("u", apitest.WithGroups("a")), nil},
		"realm role":  {w.user("u", apitest.WithRealmRoles("qc")), []string{"inspector"}},
		"client role": {w.user("u", func(tk *testutil.Token) { tk.ResourceAccess = map[string][]string{"portal": {"lead"}} }), []string{"production_manager"}},
	} {
		roles, _ := w.workshop(tc.token, "main")
		w.wantStrings(name, roles, tc.want...)
	}
}

func TestRoleList(t *testing.T) {
	w := newWorld(t, nil)
	var out struct {
		Items []struct {
			Key     string   `json:"key"`
			Name    string   `json:"name"`
			BuiltIn bool     `json:"builtIn"`
			Scopes  []string `json:"scopes"`
		} `json:"items"`
	}
	w.status(w.do("GET", "/roles", w.user("alice"), nil), 200).Decode(t, &out)

	names := map[string]string{"maker": "Maker", "inspector": "Inspector", "production_manager": "Production manager", "admin": "Admin"}
	var keys []string
	for _, r := range out.Items {
		keys = append(keys, r.Key)
		if r.Name != names[r.Key] || !r.BuiltIn {
			t.Errorf("%+v", r)
		}
		// What the role is said to grant is what it grants.
		tok := w.signIn("has-" + r.Key)
		w.bind("user", "has-"+r.Key, r.Key)
		_, scopes := w.workshop(tok, "main")
		w.wantStrings(r.Key, scopes, r.Scopes...)
	}
	w.wantStrings("keys", keys, "maker", "inspector", "production_manager", "admin")
}

func TestUnknownRoleKeyGrantsNothing(t *testing.T) {
	w := newWorld(t, nil)
	var ws store.Workshop
	if err := w.env.Store.Workshops().FindOne(context.Background(), m{"key": "main"}).Decode(&ws); err != nil {
		t.Fatal(err)
	}
	_, err := w.env.Store.Bindings().InsertOne(context.Background(), store.Binding{
		ID: store.NewID(), ScopeType: store.ScopeWorkshop, ScopeID: ws.ID, SubjectType: store.SubjectUser, Subject: "alice",
		Roles: []string{"superuser"}, CreatedByID: "root", Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	alice := w.user("alice")
	roles, scopes := w.workshop(alice, "main")
	w.wantStrings("roles", roles)
	w.wantStrings("scopes", scopes, baseScopes...)
	w.wantStrings("/me", w.meRoles(alice))
	w.code(w.do("GET", bindingsPath, alice, nil), 403, "forbidden")
	w.code(w.do("GET", "/users", alice, nil), 403, "forbidden")
}

func TestRolesStayOnTheirWorkshop(t *testing.T) {
	w := newWorld(t, nil)
	w.addWorkshop("annex")
	alice := w.signIn("alice")
	binding := w.bind("user", "alice", "admin").JSON(t)
	process := w.status(w.do("POST", processesPath, alice, m{"name": "Milling"}), 201).JSON(t)

	roles, scopes := w.workshop(alice, "annex")
	w.wantStrings("annex roles", roles)
	w.wantStrings("annex scopes", scopes, baseScopes...)
	w.wantStrings("/me is the union", w.meRoles(alice), "admin")
	w.code(w.do("POST", "/workshops/annex/processes", alice, m{"name": "Milling"}), 403, "forbidden")
	w.code(w.do("GET", "/workshops/annex/bindings", alice, nil), 403, "forbidden")

	// Things of one workshop do not exist under another.
	processInAnnex := "/workshops/annex/processes/" + process["id"].(string)
	w.code(w.do("PATCH", processInAnnex, w.admin, m{"name": "x"}, apitest.IfMatch(`"1"`)), 404, "not_found")
	bindingInAnnex := "/workshops/annex/bindings/" + binding["id"].(string)
	w.code(w.do("PATCH", bindingInAnnex, w.admin, m{"roles": []string{"maker"}}, apitest.IfMatch(`"1"`)), 404, "not_found")
	w.code(w.do("DELETE", bindingInAnnex, w.admin, nil, apitest.IfMatch(`"1"`)), 404, "not_found")
}

func TestWhoMayCall(t *testing.T) {
	w := newWorld(t, map[string]string{"ALLOWED_ROLES": "staff"})
	guest := w.user("guest")
	for _, path := range []string{"/workshops", "/roles", processesPath, bindingsPath, "/users"} {
		w.code(w.do("GET", path, "", nil), 401, "unauthenticated")
		w.code(w.do("GET", path, guest, nil), 403, "missing_role")
	}
	w.status(w.do("GET", "/workshops", w.user("alice", apitest.WithRealmRoles("staff")), nil), 200)
	// A binding does not let a caller without an allowed role in.
	w.bind("realm_role", "outsider", "admin")
	outsider := w.user("outsider", apitest.WithRealmRoles("outsider"))
	w.code(w.do("GET", bindingsPath, outsider, nil), 403, "missing_role")
	w.wantStrings("/me of a disallowed caller", w.meRoles(outsider))
}
