package auth

import (
	"log/slog"
	"net/http"
)

// Authenticator authenticates HTTP requests: it verifies the bearer token and
// records a snapshot of the caller. It implements api.Authenticator.
type Authenticator struct {
	Verifier *Verifier
	Users    *Users // optional; nil skips user snapshots
	Logger   *slog.Logger
}

// Authenticate returns the caller of r. A missing or bad token, a caller
// without an allowed role, or an unreachable IdP yields an *Error; map it with
// AsAPIError. Only allowed callers are recorded in the user snapshots.
func (a *Authenticator) Authenticate(r *http.Request) (*Principal, error) {
	raw, err := bearerToken(r)
	if err != nil {
		return nil, err
	}
	p, err := a.Verifier.Verify(r.Context(), raw)
	if err != nil {
		return nil, err
	}
	if a.Users != nil {
		if err := a.Users.Touch(r.Context(), p); err != nil {
			// The snapshot only feeds search and display; do not fail the request.
			l := a.Logger
			if l == nil {
				l = slog.Default()
			}
			l.Warn("user snapshot write failed", slog.String("error", err.Error()))
		}
	}
	return p, nil
}
