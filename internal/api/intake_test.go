package api_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

const (
	intakePath = "/intake/work-orders"
	requestID  = "0b8e6d2c-5a43-4f0e-9a55-1f7d3c1e2b90"
)

func intakeItem(id string) m {
	return m{
		"itemId": id, "partNumber": "PN-" + id, "name": "Part " + id, "revision": "2", "material": "PC",
		"fileLocation": "dir/" + id, "quantity": 10,
	}
}

func intakeBody(items ...m) m {
	return m{
		"requestId": requestID, "system": "part-numbers", "title": "First batch",
		"requester":  m{"id": "carol", "name": "Carol Lin", "profile": m{"given_name": "Carol", "nickname": "C"}},
		"projectKey": "a/b", "bomReleaseNo": "1.1", "items": items,
	}
}

func TestIntake(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	lathe := s.process("Lathe")
	full := intakeItem("i1")
	full["processId"], full["dueDate"], full["stockSpec"], full["stockSource"], full["note"] =
		lathe, "2027-01-20", "3 mm PC", "Team", "soon"
	root := intakeItem("i2")
	root["fileLocation"] = ""
	body := intakeBody(full, root, intakeItem("i3"))

	r := s.status(s.do("POST", intakePath, s.svc, body), 201)
	var o order
	r.Decode(t, &o)
	if r.Header.Get("Location") != "/api/v1/orders/"+o.ID || etag(r) != `"1"` || o.No != 1 || o.Workshop != "main" ||
		o.Requester.ID != "carol" || o.Requester.Name != "Carol Lin" || o.Progress.Total != 3 || len(o.WorkOrders) != 3 {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	for i, w := range o.WorkOrders {
		id := []string{"i1", "i2", "i3"}[i]
		if w.No != i+1 || *w.Source.ItemID != id || *w.Source.ProjectKey != "a/b" || *w.Source.BomReleaseNo != "1.1" ||
			w.Source.System != "part-numbers" || w.Part["name"] != "Part "+id || w.Status != "submitted" ||
			w.Counts["remaining"] != 10 || w.Requester.ID != "carol" {
			t.Fatalf("item %d: %+v", i, w)
		}
	}
	first := o.WorkOrders[0]
	if first.Process.Name != "Lathe" || first.StockKey != "text:3mmpc" || *first.DueDate != "2027-01-20" || first.Note != "soon" {
		t.Fatalf("%+v", first)
	}
	history := s.events(first.ID)
	if len(history) != 1 || history[0].Action != "create" || history[0].Actor != (ref{"svc", "part-numbers-svc"}) ||
		history[0].OnBehalfOf == nil || *history[0].OnBehalfOf != (ref{"carol", "Carol Lin"}) ||
		history[0].ObjectID != first.ID || history[0].ObjectType != "work_order" {
		t.Fatalf("%+v", history)
	}

	// A repeat answers with the order, also after what the sender reads anew
	// has changed, the items are reordered, defaults are spelled out, and the
	// chosen process has been retired.
	s.retire(lathe)
	again := intakeBody(intakeItem("i3"), root, full)
	again["workshop"] = "main"
	again["requester"] = m{"id": "carol", "name": "Renamed"}
	changed := intakeItem("i3")
	changed["partNumber"], changed["name"], changed["revision"], changed["material"], changed["fileLocation"] =
		"other", "Other", "3", "Steel", "elsewhere"
	changed["note"], changed["processId"], changed["dueDate"] = "", nil, nil
	again["items"] = []m{changed, root, full}
	again["requestId"] = strings.ToUpper(requestID)
	r = s.status(s.do("POST", intakePath, s.svc, again), 200)
	var replayed order
	r.Decode(t, &replayed)
	if replayed.ID != o.ID || etag(r) != `"1"` || replayed.Requester.Name != "Carol Lin" ||
		replayed.WorkOrders[2].Part["name"] != "Part i3" || s.count("orders") != 1 || s.count("workOrders") != 3 ||
		s.count("workOrderEvents") != 3 {
		t.Fatalf("%s", r.Body)
	}

	other := intakeBody(full, root, intakeItem("i3"))
	other["title"] = "Second batch"
	s.code(s.do("POST", intakePath, s.svc, other), 409, "request_conflict")
	more := intakeItem("i3")
	more["quantity"] = 11
	s.code(s.do("POST", intakePath, s.svc, intakeBody(full, root, more)), 409, "request_conflict")

	// A new request cannot choose the retired process.
	body["requestId"] = "11111111-1111-1111-1111-111111111111"
	body["items"] = []m{root, full}
	r = s.code(s.do("POST", intakePath, s.svc, body), 409, "process_unavailable")
	if !strings.Contains(string(r.Body), `"items":[{"index":1,"itemId":"i1"}]`) {
		t.Fatalf("%s", r.Body)
	}
}

func TestIntakeRejects(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	post := func(body m) *apitest.Resp { return s.do("POST", intakePath, s.svc, body, apitest.InvalidRequest()) }

	// Only a service account with the role: not a person with it, another
	// service account, a binding or a server admin.
	person := s.user("dave", apitest.WithRealmRoles("intake"))
	otherSystem := s.user("other", apitest.AsServiceAccount("other"))
	for _, token := range []string{s.alice, s.boss, s.admin, person, otherSystem} {
		s.code(s.do("POST", intakePath, token, intakeBody(intakeItem("i1"))), 403, "forbidden")
	}
	s.code(s.do("POST", intakePath, "", intakeBody(intakeItem("i1"))), 401, "unauthenticated")

	bad := intakeItem("i1")
	delete(bad, "material")
	delete(bad, "fileLocation")
	bad["quantity"], bad["name"], bad["dueDate"] = 0, " x", "2027-02-30"
	body := intakeBody(intakeItem("i1"), bad)
	body["requestId"], body["system"], body["title"] = "nope", "other", ""
	body["requester"] = m{"id": "carol", "name": "", "profile": m{"email": "x"}}
	r := s.code(post(body), 400, "invalid_request")
	got := r.FieldErrors()
	for field, code := range map[string]string{
		"requestId": "invalid", "system": "invalid", "title": "required", "requester.name": "required",
		"requester.profile.email": "unknown_field", "items[1].itemId": "duplicate", "items[1].material": "required",
		"items[1].fileLocation": "required", "items[1].quantity": "out_of_range",
		"items[1].name": "surrounding_whitespace", "items[1].dueDate": "invalid",
	} {
		if got[field] != code {
			t.Errorf("%s: %q, want %q", field, got[field], code)
		}
	}
	s.fieldError(post(intakeBody()), "items", "required")

	refs := intakeItem("i1")
	refs["processId"] = "nope"
	s.fieldError(post(intakeBody(refs)), "items[0].processId", "not_found")
	elsewhere := intakeBody(intakeItem("i1"))
	elsewhere["workshop"] = "nope"
	s.fieldError(post(elsewhere), "workshop", "not_found")
	stock := intakeItem("i1")
	stock["stockPartId"] = "p1"
	s.code(post(intakeBody(stock)), 503, "upstream_unavailable")
	stock["stockSpec"] = "PC"
	s.fieldError(post(intakeBody(stock)), "items[0].stockSpec", "invalid")

	// A claim that is not a name is refused by itself, too.
	extra := intakeBody(intakeItem("i1"))
	extra["requester"] = m{"id": "carol", "name": "Carol Lin", "profile": m{"given_name": "Carol", "email": "x"}}
	s.fieldError(post(extra), "requester.profile.email", "unknown_field")

	if n := s.count("orders") + s.count("workOrders") + s.count("intakeRequests"); n != 0 {
		t.Fatalf("%d documents written", n)
	}
	if n, err := s.env.Store.Users().CountDocuments(context.Background(), m{"_id": "carol"}); err != nil || n != 0 {
		t.Fatalf("%d snapshots of the requester, %v", n, err)
	}
}

func TestIntakeWithoutRoles(t *testing.T) {
	t.Parallel()
	s := newShop(t, apitest.WithEnv(nil))
	for _, token := range []string{s.svc, s.admin, s.alice} {
		s.code(s.do("POST", intakePath, token, intakeBody(intakeItem("i1"))), 403, "forbidden")
	}
	made := s.order(s.alice, "Still works", item("Jig"))
	if e := s.events(made.WorkOrders[0].ID)[0]; e.Actor.ID != "alice" || e.OnBehalfOf != nil {
		t.Fatalf("%+v", e)
	}

	// Ordering by hand is always for oneself.
	for _, requester := range []any{m{"id": "carol", "name": "Carol Lin"}, m{"id": "alice", "name": "Test alice"}, nil} {
		body := m{"title": "x", "items": []m{item("Jig")}, "requester": requester}
		s.code(s.do("POST", "/orders", s.alice, body, apitest.InvalidRequest()), 403, "forbidden")
	}
	if n := s.count("orders"); n != 1 {
		t.Fatalf("%d orders", n)
	}
}

func TestIntakeRequesterSnapshot(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	stored := func(id string) m {
		t.Helper()
		var out m
		if err := s.env.Store.Users().FindOne(context.Background(), m{"_id": id}).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	s.status(s.do("POST", intakePath, s.svc, intakeBody(intakeItem("i1"))), 201)
	if u := stored("carol"); u["name"] != "Carol Lin" || u["tokenIat"] != bson.DateTime(0) {
		t.Fatalf("%v", u)
	}
	// Someone already known keeps their own snapshot.
	body := intakeBody(intakeItem("i1"))
	body["requestId"] = "22222222-2222-2222-2222-222222222222"
	body["requester"] = m{"id": "alice", "name": "Somebody Else"}
	var o order
	s.status(s.do("POST", intakePath, s.svc, body), 201).Decode(t, &o)
	if o.Requester.Name != "Test alice" || stored("alice")["name"] != "Test alice" {
		t.Fatalf("%+v %v", o.Requester, stored("alice"))
	}
	// Their own token replaces the snapshot made for them.
	s.signIn("carol", named("Carol Herself"))
	if u := stored("carol"); u["name"] != "Carol Herself" {
		t.Fatalf("%v", u)
	}
}

func TestIntakeConcurrentDuplicates(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	out := make([]*apitest.Resp, 10)
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() { out[i] = s.do("POST", intakePath, s.svc, intakeBody(intakeItem("i1"), intakeItem("i2"))) })
	}
	wg.Wait()
	var statuses []int
	ids := map[string]bool{}
	for _, r := range out {
		statuses = append(statuses, r.Status)
		var o order
		r.Decode(t, &o)
		ids[o.ID] = true
	}
	slices.Sort(statuses)
	if !slices.Equal(statuses, []int{200, 200, 200, 200, 200, 200, 200, 200, 200, 201}) || len(ids) != 1 ||
		s.count("orders") != 1 || s.count("workOrders") != 2 || s.count("workOrderEvents") != 2 {
		t.Fatalf("%v %v", statuses, ids)
	}
}
