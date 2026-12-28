// Package authz answers what a caller may do on a workshop. It is the only
// place that knows how bindings, roles and server admins combine; handlers
// check scopes, never role names.
package authz

import (
	"context"
	"slices"

	"github.com/team6083/work-orders/internal/auth"
)

// Scope names one kind of permission on a workshop.
type Scope string

const (
	WorkOrdersView         Scope = "work_orders:view"
	WorkOrdersCreate       Scope = "work_orders:create"
	WorkOrdersProduce      Scope = "work_orders:produce"
	WorkOrdersInspect      Scope = "work_orders:inspect"
	WorkOrdersManage       Scope = "work_orders:manage"
	WorkshopManageMembers  Scope = "workshop:manage_members"
	WorkshopManageSettings Scope = "workshop:manage_settings"
)

// scopes lists every scope in the order they are reported.
var scopes = []Scope{
	WorkOrdersView, WorkOrdersCreate, WorkOrdersProduce, WorkOrdersInspect, WorkOrdersManage,
	WorkshopManageMembers, WorkshopManageSettings,
}

// base is what every allowed caller holds without a binding.
var base = []Scope{WorkOrdersView, WorkOrdersCreate}

// Role keys.
const (
	RoleMaker             = "maker"
	RoleInspector         = "inspector"
	RoleProductionManager = "production_manager"
	RoleAdmin             = "admin"
)

// Role is a named set of scopes. Roles have no rank: they only add up.
type Role struct {
	Key    string
	Name   string
	Scopes []Scope
}

// roles is the only definition of what each role grants.
var roles = []Role{
	{RoleMaker, "Maker", with(WorkOrdersProduce)},
	{RoleInspector, "Inspector", with(WorkOrdersInspect)},
	{RoleProductionManager, "Production manager", with(WorkOrdersManage)},
	{RoleAdmin, "Admin", scopes},
}

func with(s ...Scope) []Scope { return append(slices.Clone(base), s...) }

// Roles returns the built-in roles in table order.
func Roles() []Role {
	out := slices.Clone(roles)
	for i := range out {
		out[i].Scopes = slices.Clone(out[i].Scopes)
	}
	return out
}

// Canonical returns the known role keys among keys, without repeats, in table
// order. It is never nil.
func Canonical(keys []string) []string {
	out := []string{}
	for _, r := range roles {
		if slices.Contains(keys, r.Key) {
			out = append(out, r.Key)
		}
	}
	return out
}

// Grant is what a caller holds on a workshop. Both lists are in table order
// and never nil.
type Grant struct {
	Roles  []string
	Scopes []Scope
}

// Has reports whether the grant includes s.
func (g Grant) Has(s Scope) bool { return slices.Contains(g.Scopes, s) }

// grantOf is the grant of an allowed caller bound to the roles keys. Unknown
// keys grant nothing.
func grantOf(keys []string) Grant {
	g := Grant{Roles: Canonical(keys), Scopes: []Scope{}}
	for _, s := range scopes {
		held := slices.Contains(base, s) || slices.ContainsFunc(roles, func(r Role) bool {
			return slices.Contains(g.Roles, r.Key) && slices.Contains(r.Scopes, s)
		})
		if held {
			g.Scopes = append(g.Scopes, s)
		}
	}
	return g
}

// Authorizer is the single authorization seam. A caller that is nil or not
// allowed holds nothing; a server admin holds every scope on every workshop.
type Authorizer interface {
	// Grant is what p holds on the workshop.
	Grant(ctx context.Context, p *auth.Principal, workshopID string) (Grant, error)
	// Grants is Grant for several workshops with a single read.
	Grants(ctx context.Context, p *auth.Principal, workshopIDs []string) (map[string]Grant, error)
	// RolesAnywhere lists the roles p holds on any workshop.
	RolesAnywhere(ctx context.Context, p *auth.Principal) ([]string, error)
	// HasAnyAnywhere reports whether p holds one of want on any workshop.
	HasAnyAnywhere(ctx context.Context, p *auth.Principal, want ...Scope) (bool, error)
}
