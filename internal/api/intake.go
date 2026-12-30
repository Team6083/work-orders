package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/audit"
	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("POST "+apiPrefix+"/intake/work-orders", a.handle(a.intake))
	})
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type intakeRequester struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Profile map[string]string `json:"profile"`
}

type intakeItem struct {
	ItemID     string `json:"itemId"`
	PartNumber string `json:"partNumber"`
	Name       string `json:"name"`
	Revision   string `json:"revision"`
	Material   string `json:"material"`
	// FileLocation must be sent, but is empty for a part at the root.
	FileLocation *string `json:"fileLocation"`
	itemInput
}

type intakeBody struct {
	RequestID    string          `json:"requestId"`
	System       string          `json:"system"`
	Workshop     *string         `json:"workshop"`
	Title        string          `json:"title"`
	Requester    intakeRequester `json:"requester"`
	ProjectKey   string          `json:"projectKey"`
	BomReleaseNo *string         `json:"bomReleaseNo"`
	Items        []intakeItem    `json:"items"`
}

func (b *intakeBody) check() *httpx.APIError {
	var fe httpx.FieldErrors
	switch {
	case b.RequestID == "":
		fe.Add(fieldErr("requestId", httpx.FieldRequired, "Field is required."))
	case !uuidRe.MatchString(b.RequestID):
		fe.Add(fieldErr("requestId", httpx.FieldInvalid, "Must be a UUID."))
	}
	switch b.System {
	case store.SystemPartNumbers:
	case "":
		fe.Add(fieldErr("system", httpx.FieldRequired, "Field is required."))
	default:
		fe.Add(fieldErr("system", httpx.FieldInvalid, "Must be part-numbers."))
	}
	fe.Add(httpx.CheckName("title", b.Title, 1, maxTitle))
	fe.Add(requiredText("requester.id", b.Requester.ID, maxID))
	fe.Add(requiredText("requester.name", b.Requester.Name, maxPersonName))
	for _, claim := range slices.Sorted(maps.Keys(b.Requester.Profile)) {
		field := "requester.profile." + claim
		if !auth.IsNameClaim(claim) {
			fe.Add(fieldErr(field, httpx.FieldUnknown, "Unknown field."))
			continue
		}
		fe.Add(maxLength(field, b.Requester.Profile[claim], auth.MaxNameClaim))
	}
	fe.Add(requiredText("projectKey", b.ProjectKey, maxID))
	if b.BomReleaseNo != nil {
		fe.Add(requiredText("bomReleaseNo", *b.BomReleaseNo, maxBomReleaseNo))
	}
	fe.Add(itemCountError(len(b.Items)))
	if len(b.Items) <= maxItems {
		seen := map[string]bool{}
		for i := range b.Items {
			b.Items[i].check(&fe, fmt.Sprintf("items[%d].", i), seen)
		}
	}
	return fe.Err()
}

func (in *intakeItem) check(fe *httpx.FieldErrors, prefix string, seen map[string]bool) {
	if e := requiredText(prefix+"itemId", in.ItemID, maxID); e != nil {
		fe.Add(e)
	} else if seen[in.ItemID] {
		fe.Add(fieldErr(prefix+"itemId", httpx.FieldDuplicate, "Items must not repeat."))
	}
	seen[in.ItemID] = true
	fe.Add(requiredText(prefix+"partNumber", in.PartNumber, maxPartNumber))
	fe.Add(httpx.CheckName(prefix+"name", in.Name, 1, maxPartName))
	fe.Add(requiredText(prefix+"revision", in.Revision, maxRevision))
	fe.Add(requiredText(prefix+"material", in.Material, maxMaterial))
	if in.FileLocation == nil {
		fe.Add(fieldErr(prefix+"fileLocation", httpx.FieldRequired, "Field is required."))
	} else {
		fe.Add(maxLength(prefix+"fileLocation", *in.FileLocation, maxFileLocation))
	}
	in.itemInput.check(fe, prefix)
}

// contentHash covers what the user entered, with defaults filled in, and not
// what the sending system reads anew each time: names and part data. The order
// of the items does not matter.
func (b *intakeBody) contentHash(workshopKey string) string {
	type item struct {
		ItemID string `json:"itemId"`
		itemInput
	}
	items := make([]item, len(b.Items))
	for i, in := range b.Items {
		items[i] = item{in.ItemID, in.itemInput}
	}
	slices.SortFunc(items, func(x, y item) int { return cmp.Compare(x.ItemID, y.ItemID) })
	// Marshalling strings, numbers and structs of them cannot fail.
	raw, _ := json.Marshal(struct {
		RequesterID  string  `json:"requesterId"`
		Workshop     string  `json:"workshop"`
		Title        string  `json:"title"`
		ProjectKey   string  `json:"projectKey"`
		BomReleaseNo *string `json:"bomReleaseNo"`
		Items        []item  `json:"items"`
	}{b.Requester.ID, workshopKey, b.Title, b.ProjectKey, b.BomReleaseNo, items})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// intakeAccess authorizes a system that submits orders: a service account with
// one of INTAKE_ROLES. Neither bindings nor being a server admin count, and a
// person is refused whatever their roles, as the request names its requester.
func (a *App) intakeAccess(r *http.Request) (*auth.Principal, error) {
	p, err := a.Authenticator.Authenticate(r)
	if err != nil {
		return nil, err
	}
	if !p.ServiceAccount || !p.HasAnyRole(a.Config.IntakeRoles) {
		return nil, errForbidden()
	}
	return p, nil
}

// received returns the earlier submission with this request id, or nil.
func (a *App) received(ctx context.Context, system, requestID string) (*store.IntakeRequest, error) {
	var out store.IntakeRequest
	err := a.Store.IntakeRequests().FindOne(ctx, bson.M{"system": system, "requestId": requestID}).Decode(&out)
	if isNoDocs(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// replay answers a repeated submission with the order as it is now.
func (a *App) replay(w http.ResponseWriter, r *http.Request, earlier *store.IntakeRequest, hash string) error {
	if earlier.ContentHash != hash {
		return httpx.Conflict("request_conflict", "This requestId was already used for a different submission.")
	}
	var o store.Order
	if err := a.Store.Orders().FindOne(r.Context(), bson.M{"_id": earlier.OrderID}).Decode(&o); err != nil {
		return err
	}
	view, err := a.fullOrderView(r.Context(), &o)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, o.Version, view)
	return nil
}

func (a *App) intake(w http.ResponseWriter, r *http.Request) error {
	caller, err := a.intakeAccess(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var in intakeBody
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	if aerr := in.check(); aerr != nil {
		return aerr
	}
	in.RequestID = strings.ToLower(in.RequestID)

	// An omitted workshop compares equal to the key of the default one.
	var workshopKey string
	if in.Workshop != nil {
		workshopKey = *in.Workshop
	} else {
		ws, err := a.defaultWorkshop(ctx)
		if err != nil {
			return err
		}
		workshopKey = ws.Key
	}
	hash := in.contentHash(workshopKey)
	earlier, err := a.received(ctx, in.System, in.RequestID)
	if err != nil {
		return err
	}
	if earlier != nil {
		return a.replay(w, r, earlier, hash)
	}

	ws, err := a.requestedWorkshop(ctx, &workshopKey)
	if err != nil {
		return err
	}
	items, itemIDs := make([]itemInput, len(in.Items)), make([]string, len(in.Items))
	for i, item := range in.Items {
		items[i], itemIDs[i] = item.itemInput, item.ItemID
	}
	parts, err := a.checkReferences(ctx, ws.ID, items, itemIDs)
	if err != nil {
		return err
	}

	t := now()
	s := submission{order: newOrder(ws.ID, in.Title, in.Requester.ID,
		store.OrderSource{System: in.System, ProjectKey: &in.ProjectKey, BomReleaseNo: in.BomReleaseNo}, t)}
	for _, item := range in.Items {
		s.add(&item.ItemID, store.Part{
			PartNumber: item.PartNumber, Name: item.Name, Revision: item.Revision, Material: item.Material,
			FileLocation: *item.FileLocation,
		}, item.itemInput, parts)
	}
	s.intake = &store.IntakeRequest{
		ID: store.NewID(), System: in.System, RequestID: in.RequestID, ContentHash: hash, OrderID: s.order.ID, CreatedAt: t,
	}
	order, err := a.insert(ctx, s)
	if err != nil {
		// A concurrent request with the same id may have been first.
		if errors.Is(err, errReceived) || errors.Is(err, store.ErrBusy) || store.IsDuplicateKey(err) {
			earlier, rerr := a.received(ctx, in.System, in.RequestID)
			if rerr != nil {
				return rerr
			}
			if earlier != nil {
				return a.replay(w, r, earlier, hash)
			}
		}
		return err
	}

	a.Audit.Log(ctx, audit.Entry{
		Actor: caller.Sub, OnBehalfOf: in.Requester.ID, Action: "order_submit", ObjectType: "order", ObjectID: order.ID,
	})
	a.addRequester(ctx, in.Requester)
	view, err := a.fullOrderView(ctx, &order)
	if err != nil {
		return err
	}
	writeCreated(w, apiPrefix+"/orders/"+order.ID, order.Version, view)
	return nil
}

// addRequester makes a requester who has never used the service known by name.
// The order exists already, so a failure is only logged.
func (a *App) addRequester(ctx context.Context, p intakeRequester) {
	var profile store.NameProfile
	for claim, v := range p.Profile {
		if v == "" {
			continue
		}
		if profile == nil {
			profile = store.NameProfile{}
		}
		profile[claim] = v
	}
	if err := a.users.AddMissing(ctx, p.ID, p.Name, profile); err != nil {
		a.Logger.WarnContext(ctx, "writing the requester snapshot failed", slog.String("error", err.Error()))
	}
}
