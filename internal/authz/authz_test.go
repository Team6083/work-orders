package authz_test

import (
	"context"
	"slices"
	"testing"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
)

func TestMain(m *testing.M) { testutil.TestMain(m) }

func bind(t *testing.T, s *store.Store, workshop, subjectType, subject string, roles ...string) {
	t.Helper()
	_, err := s.Bindings().InsertOne(context.Background(), store.Binding{
		ID: store.NewID(), ScopeType: store.ScopeWorkshop, ScopeID: workshop,
		SubjectType: subjectType, Subject: subject, Roles: roles, Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSubjectMatching(t *testing.T) {
	s := testutil.NewStore(t)
	l := authz.NewLocal(s)
	bind(t, s, "w", store.SubjectGroup, "/a", authz.RoleMaker)
	bind(t, s, "w", store.SubjectGroup, "flat", authz.RoleInspector)
	bind(t, s, "w", store.SubjectRealmRole, "r", authz.RoleProductionManager)
	bind(t, s, "w", store.SubjectClientRole, "c:r", authz.RoleAdmin)

	for name, tc := range map[string]struct {
		p    auth.Principal
		want []string
	}{
		"the group":                        {auth.Principal{Groups: []string{"/a"}}, []string{"maker"}},
		"a subgroup":                       {auth.Principal{Groups: []string{"/a/b/c"}}, []string{"maker"}},
		"a longer name":                    {auth.Principal{Groups: []string{"/ab"}}, []string{}},
		"a flat group":                     {auth.Principal{Groups: []string{"flat"}}, []string{"inspector"}},
		"a flat group has no parents":      {auth.Principal{Groups: []string{"flat/sub"}}, []string{}},
		"realm role":                       {auth.Principal{RealmRoles: []string{"r"}}, []string{"production_manager"}},
		"client role":                      {auth.Principal{ClientRoles: []string{"c:r"}}, []string{"admin"}},
		"types do not mix":                 {auth.Principal{Sub: "r", RealmRoles: []string{"/a"}, Groups: []string{"r"}}, []string{}},
		"several bindings, in table order": {auth.Principal{RealmRoles: []string{"r"}, Groups: []string{"/a"}}, []string{"maker", "production_manager"}},
	} {
		p := tc.p
		p.Allowed = true
		g, err := l.Grant(context.Background(), &p, "w")
		if err != nil || !slices.Equal(g.Roles, tc.want) {
			t.Errorf("%s: %v %v, want %v", name, err, g.Roles, tc.want)
		}
	}
}

func TestGrantsPerWorkshop(t *testing.T) {
	s := testutil.NewStore(t)
	l := authz.NewLocal(s)
	ctx := context.Background()
	bind(t, s, "one", store.SubjectUser, "u", authz.RoleAdmin)

	u := &auth.Principal{Sub: "u", Allowed: true}
	gs, err := l.Grants(ctx, u, []string{"one", "two"})
	if err != nil {
		t.Fatal(err)
	}
	base := []authz.Scope{authz.WorkOrdersView, authz.WorkOrdersCreate}
	if len(gs["one"].Scopes) != 7 || !slices.Equal(gs["two"].Scopes, base) || len(gs["two"].Roles) != 0 {
		t.Fatalf("%+v", gs)
	}

	for name, p := range map[string]*auth.Principal{"nil": nil, "not allowed": {Sub: "u"}} {
		g, err := l.Grant(ctx, p, "one")
		ok, err2 := l.HasAnyAnywhere(ctx, p, authz.WorkOrdersView)
		if err != nil || err2 != nil || len(g.Scopes) != 0 || len(g.Roles) != 0 || ok {
			t.Errorf("%s: %+v %v", name, g, ok)
		}
	}

	root := &auth.Principal{Sub: "root", Allowed: true, IsAdmin: true}
	g, err := l.Grant(ctx, root, "two")
	if err != nil || len(g.Scopes) != 7 || !slices.Equal(g.Roles, []string{"admin"}) {
		t.Fatalf("%v %+v", err, g)
	}
}
