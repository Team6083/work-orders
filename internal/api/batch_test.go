package api_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

const (
	batchAcceptPath = "/work-orders/batch-accept"
	batchUpdatePath = "/work-orders/batch-update"
)

// submitted makes n submitted work orders of alice and returns their ids.
func (s *shop) submitted(n int) []string {
	s.t.Helper()
	items := make([]m, n)
	for i := range items {
		items[i] = item("Plate")
	}
	var ids []string
	for _, w := range s.order(s.alice, "Batch", items...).WorkOrders {
		ids = append(ids, w.ID)
	}
	return ids
}

// batchItems names the work orders with their current versions.
func (s *shop) batchItems(ids ...string) []m {
	s.t.Helper()
	out := make([]m, len(ids))
	for i, id := range ids {
		w, _ := s.get(id)
		out[i] = m{"id": id, "version": w.Version}
	}
	return out
}

// batch expects a successful batch and returns the work orders of the answer.
func (s *shop) batch(path string, body m) []workOrder {
	s.t.Helper()
	r := s.status(s.do("POST", path, s.boss, body), 200)
	if etag(r) != "" {
		s.t.Errorf("ETag %q", etag(r))
	}
	var out struct {
		Items []workOrder `json:"items"`
	}
	r.Decode(s.t, &out)
	return out.Items
}

// wantItems checks details.items of an error, each written as "id code".
func (s *shop) wantItems(r *apitest.Resp, want ...string) {
	s.t.Helper()
	var out struct {
		Error struct {
			Details struct {
				Items []struct {
					ID   string `json:"id"`
					Code string `json:"code"`
				} `json:"items"`
			} `json:"details"`
		} `json:"error"`
	}
	r.Decode(s.t, &out)
	var got []string
	for _, x := range out.Error.Details.Items {
		got = append(got, x.ID+" "+x.Code)
	}
	if !slices.Equal(got, want) {
		s.t.Errorf("items %v, want %v", got, want)
	}
}

// wantUntouched checks that the work orders still have the version.
func (s *shop) wantUntouched(version int, ids ...string) {
	s.t.Helper()
	for _, id := range ids {
		if w, _ := s.get(id); w.Version != version {
			s.t.Errorf("work order %s: version %d, want %d", id, w.Version, version)
		}
	}
}

func TestBatchUpdateAssigns(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.submitted(5)
	// The answer follows the order of the request.
	slices.Reverse(ids)

	out := s.batch(batchUpdatePath, m{"items": s.batchItems(ids...), "set": m{"assigneeId": "mia"}})
	if len(out) != 5 {
		t.Fatalf("%d items", len(out))
	}
	for i, w := range out {
		if w.ID != ids[i] || w.Version != 2 || w.Assignee == nil || w.Assignee.ID != "mia" || w.Status != "submitted" {
			t.Errorf("item %d: %+v", i, w)
		}
		events := s.events(ids[i])
		if len(events) != 2 || events[0].Action != "update" || events[0].Actor.ID != "boss" ||
			len(events[0].Changes) != 1 || events[0].Changes[0].Field != "assigneeId" {
			t.Errorf("events %+v", events)
		}
	}
	if got := s.auditLines(`"actor":"boss"`, `"objectType":"work_order"`); len(got) != 0 {
		t.Errorf("audit %v", got)
	}

	out = s.batch(batchUpdatePath, m{"items": s.batchItems(ids...), "set": m{"stockSpec": "3 mm PC", "machine": "Router"}})
	for _, w := range out {
		if w.StockSpec != "3 mm PC" || w.StockKey != "text:3mmpc" || w.Machine != "Router" || w.Version != 3 {
			t.Errorf("%+v", w)
		}
	}
}

func TestBatchUpdateLeavesUnchangedWork(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.submitted(2)
	s.status(s.patch(s.boss, ids[0], m{"priority": "high"}), 200)

	out := s.batch(batchUpdatePath, m{"items": s.batchItems(ids...), "set": m{"priority": "high"}})
	if out[0].Version != 2 || out[1].Version != 2 || out[0].Priority != "high" || out[1].Priority != "high" {
		t.Fatalf("%+v", out)
	}
	if n := len(s.events(ids[0])); n != 2 {
		t.Errorf("%d events", n)
	}
	// A finished work order may be sent the value it has.
	done := s.inState("completed")
	before, _ := s.get(done)
	out = s.batch(batchUpdatePath, m{"items": s.batchItems(ids[0], done), "set": m{"priority": before.Priority}})
	if out[1].Version != before.Version {
		t.Errorf("%+v", out[1])
	}
	out = s.batch(batchUpdatePath, m{"items": s.batchItems(done), "set": m{"priority": before.Priority}})
	if len(out) != 1 || out[0].Version != before.Version {
		t.Errorf("%+v", out)
	}
}

func TestBatchAllOrNothing(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.submitted(5)
	body := func(items []m) m { return m{"items": items, "set": m{"assigneeId": "mia"}} }

	for _, path := range []string{batchUpdatePath, batchAcceptPath} {
		items := s.batchItems(ids...)
		items[3]["version"] = 7
		r := s.code(s.do("POST", path, s.boss, body(items)), 412, "version_conflict")
		s.wantItems(r, ids[3]+" version_conflict")
	}

	done := s.inState("completed")
	before, _ := s.get(done)
	for _, path := range []string{batchUpdatePath, batchAcceptPath} {
		r := s.code(s.do("POST", path, s.boss, body(s.batchItems(append([]string{done}, ids...)...))), 409, "invalid_transition")
		s.wantItems(r, done+" invalid_transition")
	}
	s.wantUntouched(1, ids...)
	s.wantUntouched(before.Version, done)
	if got := s.auditLines(`"action":"work_order_accept"`, ids[0]); len(got) != 0 {
		t.Errorf("audit %v", got)
	}
}

func TestBatchProblemPrecedence(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	started, stale, unversioned, done := s.inState("in_progress"), s.inState("accepted"), s.inState("accepted"), s.inState("completed")
	items := s.batchItems(started, stale, unversioned, done)
	items[1]["version"] = 99
	delete(items[2], "version")
	update := func(items ...m) *apitest.Resp {
		t.Helper()
		return s.do("POST", batchUpdatePath, s.boss, m{"items": items, "set": m{"processId": nil}})
	}

	r := s.code(update(items...), 412, "version_conflict")
	s.wantItems(r, started+" process_required", stale+" version_conflict",
		unversioned+" if_match_required", done+" invalid_transition")
	r = s.code(update(items[0], items[2], items[3]), 428, "if_match_required")
	s.wantItems(r, started+" process_required", unversioned+" if_match_required", done+" invalid_transition")
	r = s.code(update(items[0], items[3]), 409, "invalid_transition")
	s.wantItems(r, started+" process_required", done+" invalid_transition")
	r = s.code(update(items[0]), 409, "process_required")
	s.wantItems(r, started+" process_required")

	r = s.code(update(m{"id": stale, "version": nil}, m{"id": unversioned}), 428, "if_match_required")
	s.wantItems(r, stale+" if_match_required", unversioned+" if_match_required")
}

func TestBatchValidation(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.submitted(1)
	one := s.batchItems(ids...)
	set := m{"priority": "high"}
	bad := func(path string, body m) *apitest.Resp {
		t.Helper()
		return s.do("POST", path, s.boss, body, apitest.InvalidRequest())
	}
	many := make([]m, 101)
	for i := range many {
		many[i] = m{"id": "x", "version": 1}
	}
	for _, path := range []string{batchAcceptPath, batchUpdatePath} {
		s.fieldError(bad(path, m{"set": set}), "items", "required")
		s.fieldError(bad(path, m{"items": []m{}, "set": set}), "items", "required")
		s.fieldError(bad(path, m{"items": many, "set": set}), "items", "too_long")
		s.fieldError(bad(path, m{"items": []m{{"version": 1}}, "set": set}), "items[0].id", "required")
		s.fieldError(bad(path, m{"items": []m{one[0], one[0]}, "set": set}), "items[1].id", "duplicate")
		s.fieldError(bad(path, m{"items": []m{one[0], {"id": "nope", "version": 1}}, "set": set}), "items[1].id", "not_found")
		s.fieldError(bad(path, m{"items": one, "set": m{"fulfillment": "outsourced"}}), "fulfillment", "unknown_field")
		s.fieldError(bad(path, m{"items": one, "set": m{"priority": "urgent"}}), "set.priority", "invalid")
		s.fieldError(bad(path, m{"items": one, "set": m{"machine": nil}}), "set.machine", "invalid")
		s.fieldError(bad(path, m{"items": one, "set": m{"assigneeId": "nobody"}}), "set.assigneeId", "not_found")
		s.fieldError(bad(path, m{"items": one, "set": m{"processId": "nope"}}), "set.processId", "not_found")
	}
	s.fieldError(bad(batchUpdatePath, m{"items": one}), "set", "required")
	s.fieldError(bad(batchUpdatePath, m{"items": one, "set": nil}), "set", "required")
	s.fieldError(bad(batchUpdatePath, m{"items": one, "set": m{}}), "set", "required")
	s.wantUntouched(1, ids...)
}

func TestBatchPermissions(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.submitted(2)
	body := m{"items": s.batchItems(ids...), "set": m{"priority": "high"}}
	for _, path := range []string{batchAcceptPath, batchUpdatePath} {
		for _, token := range []string{s.mia, s.alice} {
			s.code(s.do("POST", path, token, body), 403, "forbidden")
		}
		s.code(s.do("POST", path, "", body), 401, "unauthenticated")
	}
	// Managing one workshop is not enough for work of another.
	s.addWorkshop("annex")
	var annex struct {
		ID string `bson:"_id"`
	}
	if err := s.env.Store.Workshops().FindOne(t.Context(), m{"key": "annex"}).Decode(&annex); err != nil {
		t.Fatal(err)
	}
	s.setStored(ids[1], m{"workshopId": annex.ID})
	for _, path := range []string{batchAcceptPath, batchUpdatePath} {
		s.code(s.do("POST", path, s.boss, body), 403, "forbidden")
	}
	s.wantUntouched(1, ids...)
}

func TestBatchAccept(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.submitted(3)

	// Without set, in any of its forms.
	for i, body := range []m{{}, {"set": nil}, {"set": m{}}} {
		body["items"] = s.batchItems(ids[i])
		if out := s.batch(batchAcceptPath, body); out[0].Status != "accepted" || out[0].Version != 2 {
			t.Errorf("%+v", out)
		}
	}

	ids = s.submitted(2)
	out := s.batch(batchAcceptPath, m{"items": s.batchItems(ids...), "set": m{"assigneeId": "mia", "processId": s.milling}})
	for i, w := range out {
		if w.ID != ids[i] || w.Status != "accepted" || w.Version != 2 || w.Assignee == nil || w.Assignee.ID != "mia" ||
			w.Process == nil || w.Process.ID != s.milling {
			t.Errorf("item %d: %+v", i, w)
		}
		events := s.events(ids[i])
		if len(events) != 2 || events[0].Action != "accept" || len(events[0].Changes) != 3 || events[0].Changes[0].Field != "status" {
			t.Errorf("events %+v", events)
		}
		lines := s.auditLines(`"action":"work_order_accept"`, `"actor":"boss"`, ids[i], `"field":"status"`, `"field":"assigneeId"`)
		if len(lines) != 1 {
			t.Errorf("audit %v", lines)
		}
	}
}

func TestBatchProcesses(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	old, fresh := s.inState("accepted"), s.submitted(1)[0]
	s.retire(s.milling)
	set := m{"processId": s.milling, "priority": "high"}

	for _, path := range []string{batchUpdatePath, batchAcceptPath} {
		r := s.code(s.do("POST", path, s.boss, m{"items": s.batchItems(fresh), "set": set}), 409, "process_unavailable")
		s.wantItems(r, fresh+" process_unavailable")
	}
	r := s.code(s.do("POST", batchUpdatePath, s.boss, m{"items": s.batchItems(old, fresh), "set": set}), 409, "process_unavailable")
	s.wantItems(r, fresh+" process_unavailable")
	s.wantUntouched(1, fresh)

	// The retired process a work order already has may be sent again.
	if out := s.batch(batchUpdatePath, m{"items": s.batchItems(old), "set": set}); out[0].Priority != "high" {
		t.Errorf("%+v", out)
	}
}

func TestBatchWithoutCatalog(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	ids := s.submitted(2)
	for _, path := range []string{batchUpdatePath, batchAcceptPath} {
		body := m{"items": s.batchItems(ids...), "set": m{"stockPartId": "p1", "priority": "high"}}
		s.code(s.do("POST", path, s.boss, body), 503, "upstream_unavailable")
	}
	s.wantUntouched(1, ids...)
}

func TestBatchStockParts(t *testing.T) {
	t.Parallel()
	s, _ := newStockShop(t, nil)
	ids := s.submitted(2)
	body := func(part string) m {
		return m{"items": s.batchItems(ids...), "set": m{"stockPartId": part}}
	}
	for _, path := range []string{batchUpdatePath, batchAcceptPath} {
		s.fieldError(s.do("POST", path, s.boss, body("gone")), "set.stockPartId", "not_found")
		r := s.code(s.do("POST", path, s.boss, body("old")), 409, "stock_unavailable")
		s.wantItems(r, ids[0]+" stock_unavailable", ids[1]+" stock_unavailable")
	}
	s.wantUntouched(1, ids...)

	for _, w := range s.batch(batchUpdatePath, body("p1")) {
		wantStock(t, w, "p1", "PC sheet", "part:p1")
	}
	for _, w := range s.batch(batchAcceptPath, body("p2")) {
		wantStock(t, w, "p2", "PVC tube", "part:p2")
	}
}

func TestConcurrentBatches(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	for _, path := range []string{batchUpdatePath, batchAcceptPath} {
		ids := s.submitted(20)
		items := s.batchItems(ids...)
		priorities := []string{"high", "low"}
		res := make([]*apitest.Resp, len(priorities))
		var wg sync.WaitGroup
		for i, priority := range priorities {
			wg.Go(func() {
				res[i] = s.env.Do(t, "POST", path, s.boss, m{"items": items, "set": m{"priority": priority}})
			})
		}
		wg.Wait()
		winner, loser := 0, 1
		if res[winner].Status != 200 {
			winner, loser = loser, winner
		}
		s.status(res[winner], 200)
		s.code(res[loser], 412, "version_conflict")
		for _, id := range ids {
			if w, _ := s.get(id); w.Version != 2 || w.Priority != priorities[winner] {
				t.Errorf("%s: version %d, priority %s", path, w.Version, w.Priority)
			}
			if n := len(s.events(id)); n != 2 {
				t.Errorf("%s: %d events", path, n)
			}
		}
	}
}
