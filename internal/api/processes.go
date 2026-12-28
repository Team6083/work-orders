package api

import (
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/authz"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		base := apiPrefix + "/workshops/{key}/processes"
		mux.HandleFunc("GET "+base, a.handle(a.listProcesses))
		mux.HandleFunc("POST "+base, a.handle(a.createProcess))
		mux.HandleFunc("PATCH "+base+"/{processId}", a.handle(a.updateProcess))
	})
}

const maxProcessName = 50

type processView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	SortOrder int32     `json:"sortOrder"`
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func newProcessView(p *store.Process) processView {
	return processView{ID: p.ID, Name: p.Name, Status: p.Status, SortOrder: p.SortOrder, Version: p.Version,
		CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC()}
}

var processDup = map[string]*httpx.APIError{
	"workshopId_nameLower_unique": httpx.Conflict("process_exists", "A process with this name already exists."),
}

func validProcessStatus(s string) bool {
	return s == store.ProcessActive || s == store.ProcessRetired
}

func processStatusError() *httpx.FieldError {
	return &httpx.FieldError{Field: "status", Code: httpx.FieldInvalid, Message: "Must be active or retired."}
}

func (a *App) listProcesses(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workshopAccess(r, authz.WorkOrdersView)
	if err != nil {
		return err
	}
	filter := bson.M{"workshopId": acc.Workshop.ID}
	if q := r.URL.Query(); q.Has("status") {
		st := q.Get("status")
		if !validProcessStatus(st) {
			return httpx.InvalidRequest("Invalid request.", *processStatusError())
		}
		filter["status"] = st
	}
	cur, err := a.Store.Processes().Find(r.Context(), filter, options.Find().SetSort(
		bson.D{{Key: "sortOrder", Value: 1}, {Key: "nameLower", Value: 1}, {Key: "_id", Value: 1}}))
	if err != nil {
		return err
	}
	var ps []store.Process
	if err := cur.All(r.Context(), &ps); err != nil {
		return err
	}
	out := make([]processView, len(ps))
	for i := range ps {
		out[i] = newProcessView(&ps[i])
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": out})
	return nil
}

type processCreate struct {
	Name      string `json:"name"`
	SortOrder int32  `json:"sortOrder"`
}

func (a *App) createProcess(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workshopAccess(r, authz.WorkshopManageSettings)
	if err != nil {
		return err
	}
	var in processCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	fe.Add(httpx.CheckName("name", in.Name, 1, maxProcessName))
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	t := now()
	p := store.Process{
		ID: store.NewID(), WorkshopID: acc.Workshop.ID, Name: in.Name, NameLower: strings.ToLower(in.Name),
		Status: store.ProcessActive, SortOrder: in.SortOrder, Version: 1, CreatedAt: t, UpdatedAt: t,
	}
	if _, err := a.Store.Processes().InsertOne(r.Context(), &p); err != nil {
		return mapDup(err, processDup)
	}
	a.Audit.Log(r.Context(), audit.Entry{
		Actor: acc.Principal.Sub, Action: "process_create", ObjectType: "process", ObjectID: p.ID,
		Changes: []audit.Change{
			{Field: "name", From: nil, To: p.Name},
			{Field: "status", From: nil, To: p.Status},
			{Field: "sortOrder", From: nil, To: p.SortOrder},
		},
	})
	writeCreated(w, apiPrefix+"/workshops/"+acc.Workshop.Key+"/processes/"+p.ID, p.Version, newProcessView(&p))
	return nil
}

type processUpdate struct {
	Name      *string `json:"name"`
	Status    *string `json:"status"`
	SortOrder *int32  `json:"sortOrder"`
}

func (a *App) updateProcess(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.workshopAccess(r, authz.WorkshopManageSettings)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var p store.Process
	filter := bson.M{"_id": r.PathValue("processId"), "workshopId": acc.Workshop.ID}
	if err := a.Store.Processes().FindOne(ctx, filter).Decode(&p); err != nil {
		if isNoDocs(err) {
			return httpx.NotFound("Not found.")
		}
		return err
	}
	if aerr := httpx.CheckIfMatch(r, p.Version); aerr != nil {
		return aerr
	}
	var in processUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Name != nil {
		fe.Add(httpx.CheckName("name", *in.Name, 1, maxProcessName))
	}
	if in.Status != nil && !validProcessStatus(*in.Status) {
		fe.Add(processStatusError())
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	set := bson.M{}
	var changes []audit.Change
	if in.Name != nil && *in.Name != p.Name {
		changes = append(changes, audit.Change{Field: "name", From: p.Name, To: *in.Name})
		set["name"], set["nameLower"] = *in.Name, strings.ToLower(*in.Name)
		p.Name = *in.Name
	}
	if in.Status != nil && *in.Status != p.Status {
		changes = append(changes, audit.Change{Field: "status", From: p.Status, To: *in.Status})
		set["status"], p.Status = *in.Status, *in.Status
	}
	if in.SortOrder != nil && *in.SortOrder != p.SortOrder {
		changes = append(changes, audit.Change{Field: "sortOrder", From: p.SortOrder, To: *in.SortOrder})
		set["sortOrder"], p.SortOrder = *in.SortOrder, *in.SortOrder
	}
	if len(set) > 0 {
		t := now()
		set["updatedAt"] = t
		res, err := a.Store.Processes().UpdateOne(ctx, bson.M{"_id": p.ID, "version": p.Version},
			bson.M{"$set": set, "$inc": bson.M{"version": 1}})
		if err != nil {
			return mapDup(err, processDup)
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		p.UpdatedAt, p.Version = t, p.Version+1
		a.Audit.Log(ctx, audit.Entry{
			Actor: acc.Principal.Sub, Action: "process_update", ObjectType: "process", ObjectID: p.ID, Changes: changes,
		})
	}
	writeVersioned(w, http.StatusOK, p.Version, newProcessView(&p))
	return nil
}
