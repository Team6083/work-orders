package api_test

import (
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team6083/work-orders/internal/api"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

// Every action on every state by every kind of caller.
func TestStatesAndPermissions(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	nobody := s.signIn("nobody")
	callers := map[string]string{"requester": s.alice, "manager": s.boss, "maker": s.mia, "other": nobody}

	in := func(state string, states ...string) bool { return slices.Contains(states, state) }
	// want is 200, or else the status of the refusal.
	want := func(allowed, possible bool) int {
		switch {
		case !allowed:
			return 403
		case !possible:
			return 409
		}
		return 200
	}
	actions := []struct {
		name string
		body m
		want func(who, state string) int
	}{
		{"patch note", m{"note": "changed"}, func(who, st string) int {
			return want(in(who, "requester", "manager"), in(st, "submitted", "returned"))
		}},
		{"patch priority", m{"priority": "high"}, func(who, st string) int {
			return want(who == "manager", in(st, "submitted", "accepted", "in_progress"))
		}},
		{"accept", nil, func(who, st string) int { return want(who == "manager", st == "submitted") }},
		{"return", m{"reason": "why"}, func(who, st string) int {
			return want(who == "manager", in(st, "submitted", "accepted"))
		}},
		{"resubmit", nil, func(who, st string) int {
			return want(in(who, "requester", "manager"), st == "returned")
		}},
		{"start", nil, func(who, st string) int { return want(who == "maker", st == "accepted") }},
		{"cancel", m{"reason": "why"}, func(who, st string) int {
			unfinished := in(st, "submitted", "returned", "accepted", "in_progress")
			switch who {
			case "manager":
				return want(true, unfinished)
			case "requester":
				return want(!in(st, "accepted", "in_progress"), unfinished)
			}
			return 403
		}},
	}
	for _, state := range []string{"submitted", "returned", "accepted", "in_progress", "completed", "cancelled"} {
		id := ""
		for _, a := range actions {
			for who, token := range callers {
				if id == "" {
					id = s.inState(state)
				}
				var r *apitest.Resp
				if strings.HasPrefix(a.name, "patch") {
					r = s.patch(token, id, a.body)
				} else {
					r = s.act(token, id, a.name, a.body)
				}
				expect := a.want(who, state)
				code := map[int]string{200: "", 403: "forbidden", 409: "invalid_transition"}[expect]
				if r.Status != expect || r.ErrorCode() != code {
					t.Errorf("%s by %s when %s: %d %s, want %d", a.name, who, state, r.Status, r.Body, expect)
				}
				// A success uses the work order up.
				if r.Status == 200 {
					id = ""
				}
			}
		}
	}
}

func TestWorkOrderLifecycle(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	var o order
	s.status(s.do("POST", intakePath, s.svc, intakeBody(intakeItem("i1"))), 201).Decode(t, &o)
	id := o.WorkOrders[0].ID
	carol := s.signIn("carol")

	// Returned, changed and resubmitted by the requester.
	s.fieldError(s.do("POST", "/work-orders/"+id+"/return", s.boss, m{}, apitest.IfMatch(`"1"`), apitest.InvalidRequest()),
		"reason", "required")
	s.fieldError(s.act(s.boss, id, "return", m{"reason": "  "}), "reason", "required")
	r := s.status(s.act(s.boss, id, "return", m{"reason": "Too many"}), 200)
	var w workOrder
	r.Decode(t, &w)
	if etag(r) != `"2"` || w.Status != "returned" || *w.StatusReason != "Too many" {
		t.Fatalf("%s", r.Body)
	}
	s.status(s.patch(carol, id, m{"quantity": 4}), 200).Decode(t, &w)
	if w.Quantity != 4 || w.Counts["remaining"] != 4 {
		t.Fatalf("%+v", w)
	}
	s.status(s.act(carol, id, "resubmit", nil), 200).Decode(t, &w)
	if w.Status != "submitted" || w.StatusReason != nil {
		t.Fatalf("%+v", w)
	}

	// Accept what was read: a change in between is 412.
	_, stale := s.get(id)
	s.status(s.patch(carol, id, m{"note": "one more thing"}), 200)
	s.code(s.do("POST", "/work-orders/"+id+"/accept", s.boss, nil, apitest.IfMatch(stale)), 412, "version_conflict")
	s.code(s.do("POST", "/work-orders/"+id+"/accept", s.boss, nil, apitest.InvalidRequest()), 428, "if_match_required")
	s.status(s.act(s.boss, id, "accept", m{"machine": "Mill 2", "priority": "high"}), 200)

	// No process yet: the work cannot start.
	s.code(s.act(s.mia, id, "start", nil), 409, "process_required")
	s.status(s.patch(s.boss, id, m{"fulfillment": "outsourced", "processId": s.milling}), 200)
	s.code(s.act(s.mia, id, "start", nil), 409, "outsource_job_required")
	s.status(s.patch(s.boss, id, m{"fulfillment": "in_house"}), 200)
	// A process retired after it was chosen is fine.
	s.retire(s.milling)
	s.status(s.act(s.mia, id, "start", nil), 200).Decode(t, &w)
	if w.Status != "in_progress" || w.Assignee.ID != "mia" || w.Assignee.Name != "Test mia" || w.Machine != "Mill 2" ||
		w.Priority != "high" || w.Process.Name != "Milling" {
		t.Fatalf("%+v", w)
	}

	s.fieldError(s.act(s.boss, id, "cancel", m{}), "reason", "required")
	s.fieldError(s.act(s.boss, id, "cancel", nil), "reason", "required")
	_, current := s.get(id)
	s.fieldError(s.do("POST", "/work-orders/"+id+"/cancel", s.boss, m{"reason": strings.Repeat("x", 2001)},
		apitest.IfMatch(current), apitest.InvalidRequest()), "reason", "too_long")
	s.code(s.act(carol, id, "cancel", m{"reason": "no"}), 403, "forbidden")
	s.status(s.act(s.boss, id, "cancel", m{"reason": "Not needed"}), 200).Decode(t, &w)
	if w.Status != "cancelled" || *w.StatusReason != "Not needed" {
		t.Fatalf("%+v", w)
	}

	// The history, newest first, two at a time.
	type page struct {
		Items      []event `json:"items"`
		NextCursor string  `json:"nextCursor"`
	}
	var all []event
	for cursor, pages := "", 0; pages == 0 || cursor != ""; pages++ {
		var p page
		path := "/work-orders/" + id + "/events?limit=2"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		s.status(s.do("GET", path, carol, nil), 200).Decode(t, &p)
		if len(p.Items) > 2 || pages > 10 {
			t.Fatalf("%+v", p)
		}
		all, cursor = append(all, p.Items...), p.NextCursor
	}
	var actions []string
	for _, e := range all {
		actions = append(actions, e.Action)
	}
	s.wantStrings("actions", actions, "cancel", "start", "update", "update", "accept", "update", "resubmit", "update",
		"return", "create")
	if t.Failed() {
		return
	}
	cancel, start, accept := all[0], all[1], all[4]
	if *cancel.Reason != "Not needed" || cancel.Actor.ID != "boss" || cancel.Automatic || cancel.Changes[0].Field != "status" ||
		cancel.Changes[0].From != "in_progress" || cancel.Changes[0].To != "cancelled" {
		t.Errorf("cancel: %+v", cancel)
	}
	if len(start.Changes) != 2 || start.Changes[1].Field != "assigneeId" || start.Changes[1].From != nil ||
		start.Changes[1].To != "mia" || start.Reason != nil {
		t.Errorf("start: %+v", start)
	}
	var fields []string
	for _, c := range accept.Changes {
		fields = append(fields, c.Field)
	}
	s.wantStrings("accept changes", fields, "status", "machine", "priority")
	if q := all[7].Changes; len(q) != 1 || q[0].Field != "quantity" || q[0].From != float64(10) || q[0].To != float64(4) {
		t.Errorf("quantity: %+v", q)
	}

	for _, action := range []string{"work_order_accept", "work_order_return", "work_order_cancel"} {
		if n := len(s.auditLines(`"action":"`+action+`"`, `"actor":"boss"`, id)); n != 1 {
			t.Errorf("%s: %d records", action, n)
		}
	}
}

func TestPatchWorkOrder(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	id := s.order(s.alice, "x", item("Plate", m{"stockSpec": "3mm PC"})).WorkOrders[0].ID
	var w workOrder

	// Nothing changes: nothing is written, but the ETag is still checked.
	before := s.count("workOrderEvents")
	for _, body := range []m{{}, {"quantity": 2, "note": "", "dueDate": nil, "processId": nil, "stockSpec": "3mm PC",
		"part": m{"name": "Plate"}, "assigneeId": nil, "priority": "normal"}} {
		if r := s.status(s.patch(s.boss, id, body), 200); etag(r) != `"1"` {
			t.Fatalf("%v: %s", body, etag(r))
		}
	}
	if s.count("workOrderEvents") != before {
		t.Fatal("a no-op was recorded")
	}
	s.code(s.do("PATCH", "/work-orders/"+id, s.alice, m{}, apitest.IfMatch(`"7"`)), 412, "version_conflict")
	s.code(s.do("PATCH", "/work-orders/"+id, s.alice, m{}, apitest.InvalidRequest()), 428, "if_match_required")
	s.code(s.do("PATCH", "/work-orders/nope", s.alice, m{}, apitest.IfMatch(`"1"`)), 404, "not_found")

	for _, field := range []string{"machine", "fulfillment", "assigneeId", "priority"} {
		s.code(s.patch(s.alice, id, m{field: nil}, apitest.InvalidRequest()), 403, "forbidden")
	}
	bad := func(body m, field, code string) {
		t.Helper()
		s.fieldError(s.patch(s.boss, id, body, apitest.InvalidRequest()), field, code)
	}
	bad(m{"quantity": nil}, "quantity", "invalid")
	bad(m{"quantity": 0}, "quantity", "out_of_range")
	bad(m{"dueDate": "2027-13-01"}, "dueDate", "invalid")
	bad(m{"note": nil}, "note", "invalid")
	bad(m{"part": nil}, "part", "invalid")
	bad(m{"part": m{}}, "part.name", "required")
	bad(m{"part": m{"name": "x", "color": "red"}}, "color", "unknown_field")
	bad(m{"assigneeId": "stranger"}, "assigneeId", "not_found")
	bad(m{"processId": "nope"}, "processId", "not_found")
	bad(m{"priority": "urgent"}, "priority", "invalid")
	bad(m{"fulfillment": "elsewhere"}, "fulfillment", "invalid")
	bad(m{"machine": " x"}, "machine", "surrounding_whitespace")
	bad(m{"stockPartId": "p1", "stockSpec": "PC"}, "stockSpec", "invalid")
	s.code(s.patch(s.boss, id, m{"stockPartId": "p1"}), 503, "upstream_unavailable")

	// The part is replaced as a whole.
	s.status(s.patch(s.alice, id, m{"part": m{"name": "Plate 2", "material": "PC"}, "dueDate": "2027-01-20"}), 200).Decode(t, &w)
	if w.Part["name"] != "Plate 2" || w.Part["material"] != "PC" || *w.DueDate != "2027-01-20" || w.Version != 2 {
		t.Fatalf("%+v", w)
	}
	s.status(s.patch(s.alice, id, m{"stockSpec": "5 mm Al"}), 200).Decode(t, &w)
	if w.StockKey != "text:5mmal" {
		t.Fatalf("%+v", w)
	}

	// A chosen stock part stays until it is replaced by text or cleared.
	s.setStored(id, m{"stockPartId": "p1", "stockSpec": "Tube", "stockKey": "part:p1"})
	if r := s.status(s.patch(s.alice, id, m{"stockPartId": "p1"}), 200); etag(r) != `"3"` {
		t.Fatalf("%s", r.Body)
	}
	s.status(s.patch(s.alice, id, m{"stockSpec": "Rod"}), 200).Decode(t, &w)
	if w.StockPartID != nil || w.StockSpec != "Rod" || w.StockKey != "text:rod" {
		t.Fatalf("%+v", w)
	}
	s.setStored(id, m{"stockPartId": "p1"})
	s.status(s.patch(s.alice, id, m{"stockPartId": nil}), 200).Decode(t, &w)
	if w.StockPartID != nil || w.StockSpec != "" || w.StockKey != "" {
		t.Fatalf("%+v", w)
	}

	// Assigning and unassigning.
	s.status(s.patch(s.boss, id, m{"assigneeId": "mia", "processId": s.milling}), 200).Decode(t, &w)
	if w.Assignee.ID != "mia" || w.Process.ID != s.milling {
		t.Fatalf("%+v", w)
	}
	var unassigned workOrder
	s.status(s.patch(s.boss, id, m{"assigneeId": nil}), 200).Decode(t, &unassigned)
	if unassigned.Assignee != nil {
		t.Fatalf("%+v", unassigned)
	}

	// Processes once retired, returned, and started work.
	lathe := s.process("Lathe")
	s.retire(s.milling)
	s.status(s.patch(s.alice, id, m{"processId": s.milling}), 200)
	s.status(s.patch(s.alice, id, m{"processId": lathe}), 200)
	r := s.code(s.patch(s.alice, id, m{"processId": s.milling}), 409, "process_unavailable")
	if !strings.Contains(string(r.Body), id) {
		t.Fatalf("%s", r.Body)
	}
	s.code(s.act(s.boss, id, "accept", m{"processId": s.milling}), 409, "process_unavailable")
	s.status(s.act(s.boss, id, "return", m{"reason": "r"}), 200)
	s.code(s.patch(s.boss, id, m{"machine": "Mill"}), 409, "invalid_transition")
	s.status(s.act(s.alice, id, "resubmit", nil), 200)
	s.status(s.act(s.boss, id, "accept", nil), 200)
	s.code(s.patch(s.alice, id, m{"processId": nil}), 409, "invalid_transition")
	s.status(s.act(s.mia, id, "start", nil), 200)
	s.code(s.patch(s.boss, id, m{"processId": nil}), 409, "process_required")

	// The part of a submitted order belongs to the sending system.
	var o order
	s.status(s.do("POST", intakePath, s.svc, intakeBody(intakeItem("i1"))), 201).Decode(t, &o)
	s.code(s.patch(s.boss, o.WorkOrders[0].ID, m{"part": m{"name": "x"}}), 409, "invalid_transition")
}

func TestListWorkOrders(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	due := func(date any) m { return item("x", m{"dueDate": date}) }
	o := s.order(s.alice, "a",
		due("2099-03-01"), // 1
		due(nil),          // 2
		item("x", m{"dueDate": "2020-01-01", "processId": s.milling, "stockSpec": "3 mm PC"}), // 3
		due("2099-03-01"), // 4
		due(nil),          // 5
	)
	var in order
	s.status(s.do("POST", intakePath, s.svc, intakeBody(intakeItem("i1"))), 201).Decode(t, &in) // 6
	id := func(no int) string { return o.WorkOrders[no-1].ID }
	s.status(s.patch(s.boss, id(2), m{"assigneeId": "mia", "priority": "high", "machine": "Mill", "fulfillment": "outsourced"}), 200)
	s.status(s.act(s.boss, id(4), "accept", nil), 200)
	s.status(s.act(s.alice, id(5), "cancel", nil), 200)

	list := func(q url.Values) [][]int {
		t.Helper()
		q.Set("limit", "2")
		return s.walk(s.alice, "/work-orders", q)
	}
	newest := list(url.Values{})
	s.wantNos("newest", newest, 6, 5, 4, 3, 2, 1)
	if len(newest) != 3 {
		t.Errorf("pages: %v", newest)
	}
	s.wantNos("due", list(url.Values{"sort": {"due"}}), 3, 1, 4, 2, 5, 6)
	for _, tc := range []struct {
		query string
		want  []int
	}{
		{"status=accepted,cancelled", []int{5, 4}},
		{"status=submitted&sort=due", []int{3, 1, 2, 6}},
		{"requester=me", []int{5, 4, 3, 2, 1}},
		{"requester=carol", []int{6}},
		{"assignee=mia", []int{2}},
		{"assignee=none", []int{6, 5, 4, 3, 1}},
		{"priority=high", []int{2}},
		{"overdue=true", []int{3}},
		{"dueBefore=2099-03-01", []int{4, 3, 1}},
		{"orderId=" + in.ID, []int{6}},
		{"processId=" + s.milling, []int{3}},
		{"processId=none", []int{6, 5, 4, 2, 1}},
		{"stockKey=text%3A3mmpc", []int{3}},
		{"stockKey=none", []int{6, 5, 4, 2, 1}},
		{"machine=Mill", []int{2}},
		{"fulfillment=outsourced", []int{2}},
		{"system=part-numbers", []int{6}},
		{"projectKey=a%2Fb", []int{6}},
		{"itemId=i1", []int{6}},
		{"system=manual&status=submitted", []int{3, 2, 1}},
	} {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		s.wantNos(tc.query, list(q), tc.want...)
	}
	s.wantNos("assignee=me", s.walk(s.mia, "/work-orders", url.Values{"assignee": {"me"}}), 2)

	var first struct {
		NextCursor string `json:"nextCursor"`
	}
	s.status(s.do("GET", "/work-orders?limit=2", s.alice, nil), 200).Decode(t, &first)
	s.fieldError(s.do("GET", "/work-orders?sort=due&cursor="+first.NextCursor, s.alice, nil), "cursor", "invalid")
	for query, field := range map[string]string{
		"sort=oldest": "sort", "status=done": "status", "overdue=false": "overdue", "priority=x": "priority",
		"dueBefore=soon": "dueBefore", "limit=0": "limit",
	} {
		s.fieldError(s.do("GET", "/work-orders?"+query, s.alice, nil, apitest.InvalidRequest()), field, "invalid")
	}
	s.code(s.do("GET", "/work-orders", "", nil), 401, "unauthenticated")
}

func TestOverdueFollowsTheTimeZone(t *testing.T) {
	t.Parallel()
	var clock atomic.Pointer[time.Time]
	at := func(value string) {
		v, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		clock.Store(&v)
	}
	at("2027-01-20T00:00:00Z")
	s := newShop(t, apitest.WithDeps(func(d *api.Deps) { d.Clock = func() time.Time { return *clock.Load() } }))
	o := s.order(s.alice, "a", item("x", m{"dueDate": "2027-01-20"}), item("x", m{"dueDate": "2027-01-20"}),
		item("x", m{"dueDate": "2027-01-20"}), item("x"))
	s.status(s.act(s.alice, o.WorkOrders[1].ID, "cancel", nil), 200)
	s.setStored(o.WorkOrders[2].ID, m{"status": "completed"})

	check := func(overdue bool, nos ...int) {
		t.Helper()
		if w, _ := s.get(o.WorkOrders[0].ID); w.Overdue != overdue {
			t.Errorf("at %s: overdue %v", clock.Load(), w.Overdue)
		}
		for _, x := range o.WorkOrders[1:] {
			if w, _ := s.get(x.ID); w.Overdue {
				t.Errorf("%d is overdue", w.No)
			}
		}
		s.wantNos("overdue=true", s.walk(s.alice, "/work-orders", url.Values{"overdue": {"true"}}), nos...)
	}
	// One second before and at midnight in Asia/Taipei.
	at("2027-01-20T15:59:59Z")
	check(false)
	at("2027-01-20T16:00:00Z")
	check(true, 1)
}

// Only fields that really change are refused in a state that does not allow them.
func TestPatchOnlyRealChanges(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	id := s.inState("in_progress")
	_, tag := s.get(id)
	unchanged := func(token, id, tag string, body m) {
		t.Helper()
		if r := s.status(s.patch(token, id, body), 200); etag(r) != tag {
			t.Fatalf("%v: %s, want %s", body, etag(r), tag)
		}
	}
	current := m{"quantity": 2, "note": "", "dueDate": nil, "part": m{"name": "Plate"}, "processId": s.milling,
		"stockPartId": nil, "stockSpec": "", "stockSource": ""}
	unchanged(s.alice, id, tag, current)
	unchanged(s.boss, id, tag, m{"fulfillment": "in_house", "assigneeId": "mia", "machine": "", "priority": "normal"})
	// Whether a field may be sent at all does not depend on its value.
	s.code(s.patch(s.alice, id, m{"priority": "normal"}), 403, "forbidden")
	// One real change among current values decides.
	s.code(s.patch(s.boss, id, m{"priority": "high", "fulfillment": "outsourced"}), 409, "invalid_transition")
	s.status(s.patch(s.boss, id, m{"priority": "high", "fulfillment": "in_house", "quantity": 2}), 200)

	// The state is checked before the new process and stock part.
	lathe := s.process("Lathe")
	s.retire(lathe)
	s.code(s.patch(s.alice, id, m{"processId": lathe}), 409, "invalid_transition")
	s.code(s.patch(s.alice, id, m{"stockPartId": "p2"}), 409, "invalid_transition")
	s.code(s.patch(s.boss, id, m{"processId": lathe}), 409, "process_unavailable")
	s.code(s.patch(s.boss, id, m{"stockPartId": "p2"}), 503, "upstream_unavailable")

	// Finished work, with a chosen stock part.
	s.setStored(id, m{"status": "completed", "stockPartId": "p1", "stockSpec": "Tube", "stockKey": "part:p1"})
	_, tag = s.get(id)
	unchanged(s.boss, id, tag, m{"stockPartId": "p1", "priority": "high", "processId": s.milling})
	unchanged(s.boss, id, tag, m{"stockSpec": "Tube"})
	s.code(s.patch(s.boss, id, m{"stockPartId": "p2"}), 409, "invalid_transition")
	s.code(s.patch(s.boss, id, m{"stockPartId": nil}), 409, "invalid_transition")

	// The part of a sending system, sent as it is.
	var o order
	s.status(s.do("POST", intakePath, s.svc, intakeBody(intakeItem("i1"))), 201).Decode(t, &o)
	part := o.WorkOrders[0].Part
	unchanged(s.boss, o.WorkOrders[0].ID, `"1"`, m{"part": part})
}
