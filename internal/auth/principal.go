// Package auth verifies Keycloak access tokens, builds the caller identity, and
// keeps the user snapshots used to show and search people.
package auth

import (
	"slices"
	"time"

	"github.com/team6083/work-orders/internal/config"
	"github.com/team6083/work-orders/internal/store"
)

// Principal is an authenticated caller. Authenticate never returns one whose
// Allowed is false: it travels inside the ErrMissingRole error instead.
type Principal struct {
	Sub string
	// Name is the token "name", else "preferred_username", else the sub; for a
	// service account, its client id.
	Name  string
	Email string
	// ServiceAccount: the token was issued to a client itself, not to a person.
	ServiceAccount bool
	// Profile holds the token's name claims, nil if it has none.
	Profile store.NameProfile
	// IssuedAt is the token's "iat", zero if it has none.
	IssuedAt time.Time
	// Groups is the OIDC_GROUPS_CLAIM value, as sent.
	Groups []string
	// RealmRoles are realm_access.roles.
	RealmRoles []string
	// ClientRoles are resource_access.<client>.roles as "<client>:<role>".
	ClientRoles []string
	// IsAdmin: the token matches ADMIN_ROLES.
	IsAdmin bool
	// Allowed: ALLOWED_ROLES is unset, or the token matches it, or IsAdmin.
	Allowed bool
}

// NewPrincipal builds a Principal from token facts and applies the role
// configuration. Exported so tests build identities the same way the verifier
// does.
func NewPrincipal(cfg *config.Config, sub, name, email string, groups, realmRoles, clientRoles []string) *Principal {
	p := &Principal{Sub: sub, Name: name, Email: email, Groups: groups, RealmRoles: realmRoles, ClientRoles: clientRoles}
	p.IsAdmin = matchesAny(cfg.AdminRoles, realmRoles, clientRoles)
	p.Allowed = p.IsAdmin || cfg.AllowedRoles == nil || matchesAny(*cfg.AllowedRoles, realmRoles, clientRoles)
	return p
}

// HasAnyRole reports whether the token has at least one role in want.
func (p *Principal) HasAnyRole(want config.RoleList) bool {
	return matchesAny(want, p.RealmRoles, p.ClientRoles)
}

// matchesAny reports whether the token has at least one role in want.
func matchesAny(want config.RoleList, realm, client []string) bool {
	return slices.ContainsFunc(want.Realm, func(r string) bool { return slices.Contains(realm, r) }) ||
		slices.ContainsFunc(want.Client, func(c config.ClientRole) bool {
			return slices.Contains(client, c.Client+":"+c.Role)
		})
}
