package api_test

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

// floor is a shop that also has an inspector and a person who both makes and
// inspects.
type floor struct {
	*shop
	ivy, bo string
}

func newFloor(t *testing.T) *floor {
	t.Helper()
	f := &floor{shop: newShop(t)}
	f.ivy, f.bo = f.signIn("ivy"), f.signIn("bo")
	f.bind("user", "ivy", "inspector")
	f.bind("user", "bo", "maker", "inspector")
	return f
}

type record struct {
	ID          string     `json:"id"`
	WorkOrderID string     `json:"workOrderId"`
	Kind        string     `json:"kind"`
	Quantity    *int       `json:"quantity"`
	Passed      *int       `json:"passed"`
	Rework      *int       `json:"rework"`
	Scrapped    *int       `json:"scrapped"`
	Note        string     `json:"note"`
	CreatedBy   ref        `json:"createdBy"`
	VoidedBy    *ref       `json:"voidedBy"`
	VoidedAt    *string    `json:"voidedAt"`
	VoidReason  *string    `json:"voidReason"`
	WorkOrder   *workOrder `json:"workOrder"`
}

// accepted makes a work order with a process that is waiting to be started.
func (f *floor) accepted(quantity int) string {
	f.t.Helper()
	id := f.order(f.alice, "Run", item("Plate", m{"quantity": quantity, "processId": f.milling})).WorkOrders[0].ID
	f.status(f.act(f.boss, id, "accept", nil), 200)
	return id
}

func production(n int) m { return m{"kind": "production", "quantity": n} }

func inspection(passed, rework, scrapped int) m {
	return m{"kind": "inspection", "passed": passed, "rework": rework, "scrapped": scrapped}
}

func (f *floor) add(token, id string, body m, opts ...apitest.CallOption) *apitest.Resp {
	f.t.Helper()
	return f.do("POST", "/work-orders/"+id+"/records", token, body, opts...)
}

// report adds a record that must be accepted.
func (f *floor) report(token, id string, body m) record {
	f.t.Helper()
	var out record
	f.status(f.add(token, id, body), 201).Decode(f.t, &out)
	return out
}

// void voids a record with the current ETag of the work order.
func (f *floor) void(token, id, recordID string) *apitest.Resp {
	f.t.Helper()
	_, tag := f.get(id)
	return f.do("POST", "/work-orders/"+id+"/records/"+recordID+"/void", token, m{"reason": "Miscounted"}, apitest.IfMatch(tag))
}

// wantCounts checks the status and, in this order, the produced, passed,
// rework, scrapped, awaiting and remaining counts.
func (f *floor) wantCounts(w workOrder, status string, want ...int) {
	f.t.Helper()
	c := w.Counts
	got := []int{c["produced"], c["passed"], c["rework"], c["scrapped"], c["awaitingInspection"], c["remaining"]}
	if w.Status != status || !slices.Equal(got, want) {
		f.t.Fatalf("%s %v, want %s %v", w.Status, got, status, want)
	}
}

// trail lists the events of a work order, oldest first, automatic ones marked
// with a star.
func (f *floor) trail(id string) []string {
	f.t.Helper()
	var out []string
	for _, e := range f.events(id) {
		if e.Automatic {
			e.Action += "*"
		}
		out = append(out, e.Action)
	}
	slices.Reverse(out)
	return out
}

// From a submission of another system to automatic completion, with the counts
// of every step.
func TestRecordsFromIntakeToCompletion(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	var o order
	f.status(f.do("POST", intakePath, f.svc, intakeBody(intakeItem("i1"))), 201).Decode(t, &o)
	id := o.WorkOrders[0].ID
	f.status(f.act(f.boss, id, "accept", m{"processId": f.milling}), 200)

	// The first production record starts the work.
	r := f.status(f.add(f.mia, id, m{"kind": "production", "quantity": 10, "note": "first run"}), 201)
	var made record
	r.Decode(t, &made)
	if r.Header.Get("Location") != "/api/v1/work-orders/"+id+"/records/"+made.ID || etag(r) != `"3"` ||
		made.WorkOrderID != id || made.Kind != "production" || *made.Quantity != 10 || made.Passed != nil ||
		made.Note != "first run" || made.CreatedBy.ID != "mia" || made.CreatedBy.Name != "Test mia" || made.VoidedBy != nil ||
		made.WorkOrder.Assignee == nil || made.WorkOrder.Assignee.ID != "mia" || made.WorkOrder.Version != 3 {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	f.wantCounts(*made.WorkOrder, "in_progress", 10, 0, 0, 0, 10, 0)

	f.code(f.add(f.ivy, id, inspection(8, 2, 1)), 409, "exceeds_awaiting")
	checked := f.report(f.ivy, id, inspection(7, 2, 1))
	f.wantCounts(*checked.WorkOrder, "in_progress", 10, 7, 2, 1, 0, 3)
	again := f.report(f.mia, id, production(3))
	f.wantCounts(*again.WorkOrder, "in_progress", 13, 7, 2, 1, 3, 0)
	last := f.report(f.ivy, id, inspection(3, 0, 0))
	f.wantCounts(*last.WorkOrder, "completed", 13, 10, 2, 1, 0, 0)
	f.code(f.add(f.mia, id, production(1)), 409, "invalid_transition")
	f.code(f.add(f.ivy, id, inspection(1, 0, 0)), 409, "invalid_transition")

	f.wantStrings("events", f.trail(id), "create", "accept", "record_add", "start*", "record_add", "record_add",
		"record_add", "complete*")
	events := f.events(id)
	complete, add, start := events[0], events[1], events[4]
	if complete.Actor.ID != "ivy" || complete.ObjectType != "work_order" || complete.ObjectID != id ||
		len(complete.Changes) != 1 || complete.Changes[0].To != "completed" {
		t.Errorf("complete: %+v", complete)
	}
	if add.ObjectType != "work_order_record" || add.ObjectID != last.ID || add.Changes[0].Field != "kind" ||
		add.Changes[1].Field != "passed" || add.Changes[1].To != float64(3) {
		t.Errorf("record_add: %+v", add)
	}
	if start.Actor.ID != "mia" || len(start.Changes) != 2 || start.Changes[1].Field != "assigneeId" {
		t.Errorf("start: %+v", start)
	}

	// Voiding an inspection resumes the work.
	v := f.status(f.void(f.ivy, id, last.ID), 200)
	var voided record
	v.Decode(t, &voided)
	if voided.VoidedBy.ID != "ivy" || voided.VoidedAt == nil || *voided.VoidReason != "Miscounted" ||
		etag(v) != `"7"` || voided.WorkOrder.Version != 7 {
		t.Fatalf("%v %s", v.Header, v.Body)
	}
	f.wantCounts(*voided.WorkOrder, "in_progress", 13, 7, 2, 1, 3, 0)
	trail := f.trail(id)
	f.wantStrings("void events", trail[len(trail)-2:], "record_void", "resume*")
	if e := f.events(id)[1]; *e.Reason != "Miscounted" || e.ObjectID != last.ID {
		t.Errorf("record_void: %+v", e)
	}

	// Production that was inspected cannot be taken back first.
	f.code(f.void(f.mia, id, made.ID), 409, "exceeds_awaiting")
	var without record
	f.status(f.void(f.mia, id, again.ID), 200).Decode(t, &without)
	f.wantCounts(*without.WorkOrder, "in_progress", 10, 7, 2, 1, 0, 3)

	// All records, oldest first, voided ones too.
	var list struct {
		Items []record `json:"items"`
	}
	f.status(f.do("GET", "/work-orders/"+id+"/records", f.alice, nil), 200).Decode(t, &list)
	var ids []string
	for _, x := range list.Items {
		if x.WorkOrder != nil {
			t.Errorf("%+v", x)
		}
		ids = append(ids, x.ID)
	}
	f.wantStrings("records", ids, made.ID, checked.ID, again.ID, last.ID)
	var one record
	f.status(f.do("GET", "/work-orders/"+id+"/records/"+last.ID, f.alice, nil), 200).Decode(t, &one)
	if one.ID != last.ID || one.VoidedBy.Name != "Test ivy" || one.WorkOrder != nil || one.Quantity != nil || *one.Passed != 3 {
		t.Fatalf("%+v", one)
	}
}

func TestCompletionFollowsTheRecords(t *testing.T) {
	t.Parallel()
	f := newFloor(t)

	// Enough parts passed, but spares still await inspection.
	id := f.accepted(2)
	f.report(f.mia, id, production(2))
	spares := f.report(f.mia, id, production(3))
	checked := f.report(f.ivy, id, inspection(2, 0, 0))
	f.wantCounts(*checked.WorkOrder, "in_progress", 5, 2, 0, 0, 3, 0)
	// Without the spares nothing is left to inspect.
	var out record
	f.status(f.void(f.mia, id, spares.ID), 200).Decode(t, &out)
	f.wantCounts(*out.WorkOrder, "completed", 2, 2, 0, 0, 0, 0)
	trail := f.trail(id)
	f.wantStrings("events", trail[len(trail)-2:], "record_void", "complete*")
	// A completed work order can lose a record and stay as it is not.
	f.status(f.void(f.ivy, id, checked.ID), 200).Decode(t, &out)
	f.wantCounts(*out.WorkOrder, "in_progress", 2, 0, 0, 0, 2, 0)

	// More than wanted is kept as spares.
	id = f.accepted(10)
	f.report(f.mia, id, production(12))
	all := f.report(f.ivy, id, inspection(12, 0, 0))
	f.wantCounts(*all.WorkOrder, "completed", 12, 12, 0, 0, 0, 0)

	// Voiding a record that is not needed leaves the work completed.
	id = f.accepted(1)
	f.report(f.mia, id, production(2))
	f.report(f.ivy, id, inspection(1, 0, 0))
	scrap := f.report(f.ivy, id, inspection(0, 0, 1))
	f.wantCounts(*scrap.WorkOrder, "completed", 2, 1, 0, 1, 0, 0)
	// Without that inspection a part awaits inspection again.
	f.status(f.void(f.boss, id, scrap.ID), 200).Decode(t, &out)
	f.wantCounts(*out.WorkOrder, "in_progress", 2, 1, 0, 0, 1, 0)
}

func TestFirstProductionRecord(t *testing.T) {
	t.Parallel()
	f := newFloor(t)

	// An assignee stays.
	id := f.accepted(5)
	f.status(f.patch(f.boss, id, m{"assigneeId": "bo"}), 200)
	out := f.report(f.mia, id, production(1))
	if out.WorkOrder.Status != "in_progress" || out.WorkOrder.Assignee.ID != "bo" {
		t.Fatalf("%+v", out.WorkOrder)
	}
	if start := f.events(id)[0]; start.Action != "start" || len(start.Changes) != 1 {
		t.Errorf("start: %+v", start)
	}

	outsourced := f.accepted(5)
	f.status(f.patch(f.boss, outsourced, m{"fulfillment": "outsourced"}), 200)
	f.code(f.add(f.mia, outsourced, production(1)), 409, "outsource_job_required")
	f.code(f.add(f.ivy, outsourced, inspection(1, 0, 0)), 409, "invalid_transition")

	bare := f.order(f.alice, "Bare", item("Plate")).WorkOrders[0].ID
	f.code(f.add(f.mia, bare, production(1)), 409, "invalid_transition")
	f.status(f.act(f.boss, bare, "accept", nil), 200)
	f.code(f.add(f.mia, bare, production(1)), 409, "process_required")
	f.code(f.add(f.ivy, bare, inspection(1, 0, 0)), 409, "invalid_transition")

	for _, x := range []string{outsourced, bare} {
		if w, _ := f.get(x); w.Status != "accepted" || w.Assignee != nil || w.Counts["produced"] != 0 {
			t.Errorf("%+v", w)
		}
	}
	if n := f.count("workOrderRecords"); n != 1 {
		t.Errorf("%d records", n)
	}
}

func TestRecordValidation(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	nobody := f.signIn("nobody")
	id := f.accepted(5)
	bad := func(body m, field, code string) {
		t.Helper()
		f.fieldError(f.add(f.bo, id, body, apitest.InvalidRequest()), field, code)
	}
	bad(m{}, "kind", "required")
	bad(m{"kind": nil}, "kind", "required")
	bad(m{"kind": "repair"}, "kind", "invalid")
	bad(m{"kind": "production"}, "quantity", "required")
	bad(production(0), "quantity", "out_of_range")
	bad(production(10000), "quantity", "out_of_range")
	bad(m{"kind": "production", "quantity": 1, "passed": 0}, "passed", "invalid")
	bad(m{"kind": "production", "quantity": 1, "rework": nil}, "rework", "invalid")
	bad(m{"kind": "production", "quantity": 1, "color": "red"}, "color", "unknown_field")
	bad(m{"kind": "production", "quantity": 1, "note": strings.Repeat("x", 2001)}, "note", "too_long")
	bad(m{"kind": "inspection", "passed": 1, "rework": 0}, "scrapped", "required")
	bad(inspection(-1, 0, 0), "passed", "out_of_range")
	bad(inspection(0, 10000, 0), "rework", "out_of_range")
	bad(inspection(0, 0, 0), "passed", "out_of_range")
	bad(m{"kind": "inspection", "passed": 1, "rework": 0, "scrapped": 0, "quantity": 1}, "quantity", "invalid")

	// The kind decides the permission, which comes before the other fields.
	f.fieldError(f.add(nobody, id, m{}, apitest.InvalidRequest()), "kind", "required")
	f.code(f.add(nobody, id, m{"kind": "production"}, apitest.InvalidRequest()), 403, "forbidden")
	f.code(f.add(f.mia, id, inspection(0, 0, 0)), 403, "forbidden")
	// Fields come before the state.
	f.fieldError(f.add(f.ivy, id, inspection(0, 0, 0)), "passed", "out_of_range")
	f.code(f.add("", id, production(1)), 401, "unauthenticated")
	f.code(f.add(f.mia, "nope", production(1)), 404, "not_found")
	f.code(f.do("GET", "/work-orders/nope/records", f.mia, nil), 404, "not_found")
	if n := f.count("workOrderRecords"); n != 0 {
		t.Errorf("%d records", n)
	}
}

func TestRecordPermissions(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	nobody := f.signIn("nobody")
	id := f.accepted(50)
	f.status(f.act(f.mia, id, "start", nil), 200)

	for _, tc := range []struct {
		who                   string
		token                 string
		production, inspected int
	}{
		{"maker", f.mia, 201, 403},
		{"both", f.bo, 201, 201},
		{"inspector", f.ivy, 403, 201},
		{"manager", f.boss, 403, 403},
		{"none", nobody, 403, 403},
	} {
		if r := f.add(tc.token, id, production(5)); r.Status != tc.production {
			t.Errorf("production by %s: %d %s", tc.who, r.Status, r.Body)
		}
		if r := f.add(tc.token, id, inspection(1, 0, 0)); r.Status != tc.inspected {
			t.Errorf("inspection by %s: %d %s", tc.who, r.Status, r.Body)
		}
	}

	eve := f.signIn("eve")
	binding := f.bind("user", "eve", "maker").JSON(t)["id"].(string)
	of := func(token string, body m) string { return f.report(token, id, body).ID }
	mine, theirs := of(f.mia, production(1)), of(f.bo, production(1))
	checked, gone := of(f.ivy, inspection(1, 0, 0)), of(eve, production(1))
	// The reporter must still hold the permission of the kind.
	f.status(f.do("DELETE", bindingsPath+"/"+binding, f.admin, nil, apitest.IfMatch(`"1"`)), 204)
	refused := map[string][]string{mine: {f.bo, f.ivy, nobody}, theirs: {f.mia, f.ivy}, checked: {f.mia, f.bo}, gone: {eve, f.mia}}
	for recordID, tokens := range refused {
		for _, token := range tokens {
			f.code(f.void(token, id, recordID), 403, "forbidden")
		}
	}
	f.status(f.void(f.mia, id, mine), 200)
	f.status(f.void(f.ivy, id, checked), 200)
	f.status(f.void(f.boss, id, theirs), 200)
	f.status(f.void(f.boss, id, gone), 200)

	// A record belongs to its work order.
	other := f.accepted(5)
	f.code(f.do("GET", "/work-orders/"+other+"/records/"+mine, f.boss, nil), 404, "not_found")
	f.code(f.void(f.boss, other, mine), 404, "not_found")
	f.code(f.void(f.boss, id, "nope"), 404, "not_found")
	f.code(f.do("GET", "/work-orders/"+id+"/records/"+mine, "", nil), 401, "unauthenticated")
}

func TestVoidRecord(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	id := f.accepted(5)
	made := f.report(f.mia, id, production(3))
	path := "/work-orders/" + id + "/records/" + made.ID + "/void"
	body := m{"reason": "Wrong work order"}

	_, stale := f.get(id)
	f.report(f.mia, id, production(1))
	_, current := f.get(id)
	f.code(f.do("POST", path, f.mia, body, apitest.InvalidRequest()), 428, "if_match_required")
	f.code(f.do("POST", path, f.mia, body, apitest.IfMatch(stale)), 412, "version_conflict")
	f.fieldError(f.do("POST", path, f.mia, m{}, apitest.IfMatch(current), apitest.InvalidRequest()), "reason", "required")
	f.fieldError(f.do("POST", path, f.mia, m{"reason": " "}, apitest.IfMatch(current)), "reason", "required")

	r := f.status(f.do("POST", path, f.mia, body, apitest.IfMatch(current)), 200)
	var first record
	r.Decode(t, &first)
	tag := etag(r)
	events := f.count("workOrderEvents")

	// Voiding again changes nothing, but is checked like the first time.
	r = f.status(f.do("POST", path, f.boss, m{"reason": "Again"}, apitest.IfMatch(tag)), 200)
	var second record
	r.Decode(t, &second)
	if etag(r) != tag || second.VoidedBy.ID != "mia" || *second.VoidReason != "Wrong work order" ||
		*second.VoidedAt != *first.VoidedAt || f.count("workOrderEvents") != events {
		t.Fatalf("%v %s", r.Header, r.Body)
	}
	f.code(f.do("POST", path, f.ivy, body, apitest.IfMatch(tag)), 403, "forbidden")
	f.code(f.do("POST", path, f.mia, body, apitest.IfMatch(current)), 412, "version_conflict")
	f.fieldError(f.do("POST", path, f.mia, m{}, apitest.IfMatch(tag), apitest.InvalidRequest()), "reason", "required")
	if n := len(f.auditLines(`"action":"work_order_record_void"`, `"objectType":"work_order_record"`, made.ID)); n != 1 {
		t.Errorf("%d audit records", n)
	}

	// Cancelled work keeps its records.
	rest := f.report(f.mia, id, production(1))
	f.status(f.act(f.boss, id, "cancel", m{"reason": "Not needed"}), 200)
	f.code(f.void(f.boss, id, rest.ID), 409, "invalid_transition")
	f.status(f.void(f.boss, id, made.ID), 200)
}

func TestCloseShortAndReopen(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	id := f.accepted(10)
	short := m{"reason": "Out of stock"}
	f.code(f.act(f.boss, id, "close-short", short), 409, "invalid_transition")
	made := f.report(f.mia, id, production(4))
	f.code(f.act(f.boss, id, "close-short", short), 409, "inspection_pending")
	f.report(f.ivy, id, inspection(4, 0, 0))

	for _, action := range []string{"close-short", "reopen"} {
		path := "/work-orders/" + id + "/" + action
		f.code(f.act(f.mia, id, action, short), 403, "forbidden")
		f.code(f.do("POST", path, f.boss, short, apitest.InvalidRequest()), 428, "if_match_required")
		f.code(f.do("POST", path, f.boss, short, apitest.IfMatch(`"1"`)), 412, "version_conflict")
		_, tag := f.get(id)
		f.fieldError(f.do("POST", path, f.boss, m{}, apitest.IfMatch(tag), apitest.InvalidRequest()), "reason", "required")
	}
	f.code(f.act(f.boss, id, "reopen", short), 409, "invalid_transition")

	var w workOrder
	f.status(f.act(f.boss, id, "close-short", short), 200).Decode(t, &w)
	f.wantCounts(w, "completed", 4, 4, 0, 0, 0, 6)
	if !w.ClosedShort || *w.StatusReason != "Out of stock" {
		t.Fatalf("%+v", w)
	}
	f.code(f.void(f.boss, id, made.ID), 409, "invalid_transition")
	f.code(f.add(f.mia, id, production(1)), 409, "invalid_transition")
	f.code(f.act(f.boss, id, "close-short", short), 409, "invalid_transition")

	var reopened workOrder
	f.status(f.act(f.boss, id, "reopen", m{"reason": "Stock arrived"}), 200).Decode(t, &reopened)
	if reopened.Status != "in_progress" || reopened.ClosedShort || reopened.StatusReason != nil {
		t.Fatalf("%+v", reopened)
	}
	if e := f.events(id)[0]; e.Action != "reopen" || *e.Reason != "Stock arrived" || e.Automatic || e.Actor.ID != "boss" {
		t.Errorf("reopen: %+v", e)
	}
	if e := f.events(id)[1]; e.Action != "close_short" || *e.Reason != "Out of stock" || e.Automatic {
		t.Errorf("close_short: %+v", e)
	}
	f.report(f.mia, id, production(6))
	done := f.report(f.ivy, id, inspection(6, 0, 0))
	f.wantCounts(*done.WorkOrder, "completed", 10, 10, 0, 0, 0, 0)
	// Only work closed short can be reopened.
	f.code(f.act(f.boss, id, "reopen", short), 409, "invalid_transition")
	for _, action := range []string{"work_order_close_short", "work_order_reopen"} {
		if n := len(f.auditLines(`"action":"`+action+`"`, `"actor":"boss"`, id)); n != 1 {
			t.Errorf("%s: %d records", action, n)
		}
	}
}

// atOnce sends n copies of a record at the same time and counts the answers by
// status and error code.
func (f *floor) atOnce(n int, token, id string, body m) map[string]int {
	f.t.Helper()
	out := make([]*apitest.Resp, n)
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() { out[i] = f.add(token, id, body) })
	}
	wg.Wait()
	got := map[string]int{}
	for _, r := range out {
		key := r.ErrorCode()
		if r.Status == 201 {
			key = "created"
		}
		got[key]++
	}
	return got
}

func TestConcurrentInspections(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	id := f.accepted(100)
	f.report(f.mia, id, production(20))
	got := f.atOnce(50, f.ivy, id, inspection(1, 0, 0))
	if got["created"] != 20 || got["exceeds_awaiting"] != 30 {
		t.Fatalf("%v", got)
	}
	w, _ := f.get(id)
	f.wantCounts(w, "in_progress", 20, 20, 0, 0, 0, 80)
}

func TestConcurrentProduction(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	id := f.accepted(100)
	if got := f.atOnce(30, f.mia, id, production(2)); got["created"] != 30 {
		t.Fatalf("%v", got)
	}
	w, _ := f.get(id)
	f.wantCounts(w, "in_progress", 60, 0, 0, 0, 60, 40)
	// Created and accepted, then one version per record.
	if w.Version != 32 {
		t.Errorf("version %d", w.Version)
	}
	trail := f.trail(id)
	if n := len(trail); n != 33 || trail[2] != "record_add" || trail[3] != "start*" {
		t.Errorf("%v", trail)
	}
}

func TestWorkOrderTotals(t *testing.T) {
	t.Parallel()
	f := newFloor(t)
	sent := 0
	// send submits items as one order and returns the work order ids.
	send := func(projectKey string, items ...m) []string {
		t.Helper()
		sent++
		body := intakeBody(items...)
		body["requestId"] = "0b8e6d2c-5a43-4f0e-9a55-1f7d3c1e2b9" + string(rune('0'+sent))
		body["projectKey"] = projectKey
		var o order
		f.status(f.do("POST", intakePath, f.svc, body), 201).Decode(t, &o)
		var ids []string
		for _, w := range o.WorkOrders {
			ids = append(ids, w.ID)
		}
		return ids
	}
	// make accepts a work order, produces and lets good parts pass.
	makeParts := func(id string, produced, passed int) {
		t.Helper()
		f.status(f.act(f.boss, id, "accept", m{"processId": f.milling}), 200)
		f.report(f.mia, id, production(produced))
		f.report(f.ivy, id, inspection(passed, 0, 0))
	}
	newer := intakeItem("a")
	newer["revision"] = "3"
	first := send("a/b", intakeItem("e"), intakeItem("d"), intakeItem("c"), intakeItem("b"), intakeItem("a"))
	send("a/b", newer)
	five := intakeItem("a")
	five["quantity"] = 5
	returned := send("a/b", five)[0]
	send("other", intakeItem("a"))

	e, d, c, b, a := first[0], first[1], first[2], first[3], first[4]
	makeParts(e, 10, 10) // completed
	makeParts(d, 13, 12) // more passed than wanted, one still to inspect
	makeParts(c, 4, 4)   // unfinished
	makeParts(b, 4, 4)   // cancelled
	f.status(f.act(f.boss, b, "cancel", m{"reason": "r"}), 200)
	makeParts(a, 4, 4) // closed short
	f.status(f.act(f.boss, a, "close-short", m{"reason": "r"}), 200)
	f.status(f.act(f.boss, returned, "return", m{"reason": "r"}), 200)

	// Orders entered by hand never count.
	manual := f.order(f.alice, "By hand", item("x")).WorkOrders[0].ID
	f.setStored(manual, m{"source.projectKey": "a/b"})

	type total struct {
		ItemID   string `json:"itemId"`
		Revision string `json:"revision"`
		Ordered  int    `json:"ordered"`
		Passed   int    `json:"passed"`
	}
	totals := func(projectKey string) []total {
		t.Helper()
		var out struct {
			Items []total `json:"items"`
		}
		f.status(f.do("GET", "/work-order-totals?projectKey="+projectKey, f.alice, nil), 200).Decode(t, &out)
		return out.Items
	}
	want := []total{
		{"a", "2", 9, 4}, {"a", "3", 10, 0}, {"b", "2", 4, 4}, {"c", "2", 10, 4}, {"d", "2", 12, 12}, {"e", "2", 10, 10},
	}
	if got := totals("a%2Fb"); !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
	if got := totals("nothing"); got == nil || len(got) != 0 {
		t.Errorf("%+v", got)
	}
	for _, path := range []string{"/work-order-totals", "/work-order-totals?projectKey="} {
		f.fieldError(f.do("GET", path, f.alice, nil, apitest.InvalidRequest()), "projectKey", "required")
	}
	f.code(f.do("GET", "/work-order-totals?projectKey=x", "", nil), 401, "unauthenticated")
}
