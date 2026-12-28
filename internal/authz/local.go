package authz

import (
	"context"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/store"
)

// Local is the Authorizer backed by the bindings stored in MongoDB.
type Local struct {
	s *store.Store
}

var _ Authorizer = (*Local)(nil)

// NewLocal builds the local authorizer.
func NewLocal(s *store.Store) *Local { return &Local{s: s} }

func allowed(p *auth.Principal) bool { return p != nil && p.Allowed }

// groupCandidates returns every binding subject that matches one of the
// caller's groups: the group itself and each ancestor path (a binding path B
// covers a group G when G == B or G starts with B+"/"). Groups that are not
// full paths only match by equality.
func groupCandidates(groups []string) []string {
	var out []string
	for _, g := range groups {
		out = append(out, g)
		if !strings.HasPrefix(g, "/") {
			continue
		}
		for i := 1; i < len(g); i++ {
			if g[i] == '/' {
				out = append(out, g[:i])
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// subjectClauses are the $or clauses selecting bindings that match p.
func subjectClauses(p *auth.Principal) bson.A {
	cl := bson.A{bson.M{"subjectType": store.SubjectUser, "subject": p.Sub}}
	if len(p.RealmRoles) > 0 {
		cl = append(cl, bson.M{"subjectType": store.SubjectRealmRole, "subject": bson.M{"$in": p.RealmRoles}})
	}
	if len(p.ClientRoles) > 0 {
		cl = append(cl, bson.M{"subjectType": store.SubjectClientRole, "subject": bson.M{"$in": p.ClientRoles}})
	}
	if g := groupCandidates(p.Groups); len(g) > 0 {
		cl = append(cl, bson.M{"subjectType": store.SubjectGroup, "subject": bson.M{"$in": g}})
	}
	return cl
}

// matching returns the workshop bindings that match p and also satisfy extra.
func (l *Local) matching(ctx context.Context, p *auth.Principal, extra bson.M) ([]store.Binding, error) {
	filter := bson.M{"scopeType": store.ScopeWorkshop, "$or": subjectClauses(p)}
	for k, v := range extra {
		filter[k] = v
	}
	cur, err := l.s.Bindings().Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	var out []store.Binding
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Grant implements Authorizer.
func (l *Local) Grant(ctx context.Context, p *auth.Principal, workshopID string) (Grant, error) {
	gs, err := l.Grants(ctx, p, []string{workshopID})
	return gs[workshopID], err
}

// Grants implements Authorizer.
func (l *Local) Grants(ctx context.Context, p *auth.Principal, workshopIDs []string) (map[string]Grant, error) {
	out := make(map[string]Grant, len(workshopIDs))
	keys := map[string][]string{}
	if allowed(p) && !p.IsAdmin && len(workshopIDs) > 0 {
		bs, err := l.matching(ctx, p, bson.M{"scopeId": bson.M{"$in": workshopIDs}})
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			keys[b.ScopeID] = append(keys[b.ScopeID], b.Roles...)
		}
	}
	for _, id := range workshopIDs {
		switch {
		case !allowed(p):
			out[id] = Grant{Roles: []string{}, Scopes: []Scope{}}
		case p.IsAdmin:
			out[id] = Grant{Roles: []string{RoleAdmin}, Scopes: slices.Clone(scopes)}
		default:
			out[id] = grantOf(keys[id])
		}
	}
	return out, nil
}

// anywhere is the union of what p holds over all workshops.
func (l *Local) anywhere(ctx context.Context, p *auth.Principal) (Grant, error) {
	switch {
	case !allowed(p):
		return Grant{Roles: []string{}, Scopes: []Scope{}}, nil
	case p.IsAdmin:
		return Grant{Roles: []string{RoleAdmin}, Scopes: slices.Clone(scopes)}, nil
	}
	bs, err := l.matching(ctx, p, nil)
	if err != nil {
		return Grant{}, err
	}
	var keys []string
	for _, b := range bs {
		keys = append(keys, b.Roles...)
	}
	return grantOf(keys), nil
}

// RolesAnywhere implements Authorizer.
func (l *Local) RolesAnywhere(ctx context.Context, p *auth.Principal) ([]string, error) {
	g, err := l.anywhere(ctx, p)
	return g.Roles, err
}

// HasAnyAnywhere implements Authorizer.
func (l *Local) HasAnyAnywhere(ctx context.Context, p *auth.Principal, want ...Scope) (bool, error) {
	g, err := l.anywhere(ctx, p)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(want, g.Has), nil
}
