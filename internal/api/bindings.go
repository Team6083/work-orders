package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/workshops/{key}/bindings"
		mux.HandleFunc("GET "+base, a.handle(a.listBindings))
		mux.HandleFunc("POST "+base, a.handle(a.createBinding))
		mux.HandleFunc("PATCH "+base+"/{bindingId}", a.handle(a.updateBinding))
		mux.HandleFunc("DELETE "+base+"/{bindingId}", a.handle(a.deleteBinding))
	})
}

const maxSubject = 255

type bindingView struct {
	ID             string            `json:"id"`
	ScopeType      string            `json:"scopeType"`
	ScopeKey       string            `json:"scopeKey"`
	SubjectType    string            `json:"subjectType"`
	Subject        string            `json:"subject"`
	SubjectDisplay string            `json:"subjectDisplay"`
	SubjectProfile store.NameProfile `json:"subjectProfile,omitempty"`
	Roles          []string          `json:"roles"`
	CreatedBy      actorView         `json:"createdBy"`
	CreatedAt      time.Time         `json:"createdAt"`
	Version        int64             `json:"version"`
}

// bindingViews reads the users behind all of bs at once.
func (a *App) bindingViews(ctx context.Context, scopeKey string, bs []store.Binding) []bindingView {
	var ids []string
	for _, b := range bs {
		ids = append(ids, b.CreatedByID)
		if b.SubjectType == store.SubjectUser {
			ids = append(ids, b.Subject)
		}
	}
	us := a.usersByID(ctx, ids...)
	out := make([]bindingView, len(bs))
	for i, b := range bs {
		v := bindingView{
			ID: b.ID, ScopeType: b.ScopeType, ScopeKey: scopeKey, SubjectType: b.SubjectType, Subject: b.Subject,
			SubjectDisplay: b.Subject, Roles: b.Roles, CreatedBy: us.actor(b.CreatedByID),
			CreatedAt: b.CreatedAt.UTC(), Version: b.Version,
		}
		if b.SubjectType == store.SubjectUser {
			u := us.actor(b.Subject)
			v.SubjectDisplay, v.SubjectProfile = u.Name, u.Profile
		}
		out[i] = v
	}
	return out
}

func (a *App) listBindings(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workshopAccess(r, authz.WorkshopManageMembers)
	if err != nil {
		return err
	}
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	filter := bson.M{"scopeType": store.ScopeWorkshop, "scopeId": acc.Workshop.ID}
	bs, next, err := pageByID(r.Context(), a.Store.Bindings(), filter, page, func(b *store.Binding) string { return b.ID })
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(a.bindingViews(r.Context(), acc.Workshop.Key, bs), next))
	return nil
}

type bindingCreate struct {
	SubjectType string   `json:"subjectType"`
	Subject     string   `json:"subject"`
	Roles       []string `json:"roles"`
}

// rolesError checks a requested role list.
func rolesError(roles []string) *httpx.FieldError {
	bad := func(code, message string) *httpx.FieldError {
		return &httpx.FieldError{Field: "roles", Code: code, Message: message}
	}
	if len(roles) == 0 {
		return bad(httpx.FieldRequired, "At least one role is required.")
	}
	for i, r := range roles {
		if len(authz.Canonical([]string{r})) == 0 {
			return bad(httpx.FieldInvalid, "Unknown role.")
		}
		if slices.Contains(roles[:i], r) {
			return bad(httpx.FieldDuplicate, "Roles must not repeat.")
		}
	}
	return nil
}

// subjectError validates the subject for its type, including that a user
// subject exists in the users collection.
func (a *App) subjectError(ctx context.Context, in bindingCreate) (*httpx.FieldError, error) {
	bad := func(field, code, message string) (*httpx.FieldError, error) {
		return &httpx.FieldError{Field: field, Code: code, Message: message}, nil
	}
	switch in.SubjectType {
	case store.SubjectGroup, store.SubjectRealmRole, store.SubjectClientRole, store.SubjectUser:
	case "":
		return bad("subjectType", httpx.FieldRequired, "Field is required.")
	default:
		return bad("subjectType", httpx.FieldInvalid, "Must be group, realm_role, client_role or user.")
	}
	if fe := httpx.CheckName("subject", in.Subject, 1, maxSubject); fe != nil {
		return fe, nil
	}
	switch in.SubjectType {
	case store.SubjectGroup:
		if !strings.HasPrefix(in.Subject, "/") {
			return bad("subject", httpx.FieldInvalid, "A group must be a full path starting with '/'.")
		}
	case store.SubjectClientRole:
		client, role, ok := strings.Cut(in.Subject, ":")
		if !ok || client == "" || role == "" {
			return bad("subject", httpx.FieldInvalid, "A client role must be '<client>:<role>'.")
		}
	case store.SubjectUser:
		if _, err := a.users.Get(ctx, in.Subject); err != nil {
			if errors.Is(err, auth.ErrUserNotFound) {
				return bad("subject", httpx.FieldNotFound, "No user with this sub has signed in.")
			}
			return nil, err
		}
	}
	return nil, nil
}

func (a *App) createBinding(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workshopAccess(r, authz.WorkshopManageMembers)
	if err != nil {
		return err
	}
	var in bindingCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	sfe, err := a.subjectError(r.Context(), in)
	if err != nil {
		return err
	}
	fe.Add(sfe)
	fe.Add(rolesError(in.Roles))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	b := store.Binding{
		ID: store.NewID(), ScopeType: store.ScopeWorkshop, ScopeID: acc.Workshop.ID,
		SubjectType: in.SubjectType, Subject: in.Subject, Roles: authz.Canonical(in.Roles),
		CreatedByID: acc.Principal.Sub, CreatedAt: now(), Version: 1,
	}
	if _, err := a.Store.Bindings().InsertOne(r.Context(), &b); err != nil {
		return mapDup(err, map[string]*httpx.APIError{"scope_subject_unique": httpx.Conflict("binding_exists",
			"A binding for this subject already exists; use PATCH to change its roles.")})
	}
	a.Audit.Log(r.Context(), audit.Entry{
		Actor: acc.Principal.Sub, Action: "binding_create", ObjectType: "binding", ObjectID: b.ID,
		Changes: []audit.Change{
			{Field: "scope", From: nil, To: store.ScopeWorkshop + ":" + acc.Workshop.Key},
			{Field: "subjectType", From: nil, To: b.SubjectType},
			{Field: "subject", From: nil, To: b.Subject},
			{Field: "roles", From: nil, To: b.Roles},
		},
	})
	views := a.bindingViews(r.Context(), acc.Workshop.Key, []store.Binding{b})
	writeCreated(w, apiPrefix+"/workshops/"+acc.Workshop.Key+"/bindings/"+b.ID, b.Version, views[0])
	return nil
}

// loadBinding finds the binding of the path in the workshop, and checks
// If-Match against it. A binding of another workshop is 404.
func (a *App) loadBinding(r *http.Request, workshopID string) (*store.Binding, error) {
	filter := bson.M{"_id": r.PathValue("bindingId"), "scopeType": store.ScopeWorkshop, "scopeId": workshopID}
	var b store.Binding
	if err := a.Store.Bindings().FindOne(r.Context(), filter).Decode(&b); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	if aerr := httpx.CheckIfMatch(r, b.Version); aerr != nil {
		return nil, aerr
	}
	return &b, nil
}

type bindingUpdate struct {
	Roles []string `json:"roles"`
}

func (a *App) updateBinding(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workshopAccess(r, authz.WorkshopManageMembers)
	if err != nil {
		return err
	}
	b, err := a.loadBinding(r, acc.Workshop.ID)
	if err != nil {
		return err
	}
	var in bindingUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	fe.Add(rolesError(in.Roles))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	if roles := authz.Canonical(in.Roles); !slices.Equal(roles, b.Roles) {
		res, err := a.Store.Bindings().UpdateOne(r.Context(), bson.M{"_id": b.ID, "version": b.Version},
			bson.M{"$set": bson.M{"roles": roles}, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		a.Audit.Log(r.Context(), audit.Entry{
			Actor: acc.Principal.Sub, Action: "binding_update", ObjectType: "binding", ObjectID: b.ID,
			Changes: []audit.Change{{Field: "roles", From: b.Roles, To: roles}},
		})
		b.Roles, b.Version = roles, b.Version+1
	}
	views := a.bindingViews(r.Context(), acc.Workshop.Key, []store.Binding{*b})
	writeVersioned(w, http.StatusOK, b.Version, views[0])
	return nil
}

func (a *App) deleteBinding(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workshopAccess(r, authz.WorkshopManageMembers)
	if err != nil {
		return err
	}
	b, err := a.loadBinding(r, acc.Workshop.ID)
	if err != nil {
		return err
	}
	res, err := a.Store.Bindings().DeleteOne(r.Context(), bson.M{"_id": b.ID, "version": b.Version})
	if err != nil {
		return err
	}
	if res.DeletedCount == 0 {
		return httpx.VersionConflict()
	}
	a.Audit.Log(r.Context(), audit.Entry{
		Actor: acc.Principal.Sub, Action: "binding_delete", ObjectType: "binding", ObjectID: b.ID,
		Changes: []audit.Change{
			{Field: "scope", From: store.ScopeWorkshop + ":" + acc.Workshop.Key, To: nil},
			{Field: "subjectType", From: b.SubjectType, To: nil},
			{Field: "subject", From: b.Subject, To: nil},
			{Field: "roles", From: b.Roles, To: nil},
		},
	})
	w.WriteHeader(http.StatusNoContent)
	return nil
}
