package api_test

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/team6083/work-orders/internal/api"
	"github.com/team6083/work-orders/internal/httpx"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

// clockedShop is a shop whose date is set by the returned function. It starts
// on 2027-01-20 in Asia/Taipei.
func clockedShop(t *testing.T) (*shop, func(value string)) {
	t.Helper()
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
	return s, at
}

// ranked is an item with a due date, which may be empty.
func ranked(due string) m {
	if due == "" {
		return item("x")
	}
	return item("x", m{"dueDate": due})
}

func (s *shop) prioritize(id, priority string) {
	s.t.Helper()
	s.status(s.patch(s.boss, id, m{"priority": priority}), 200)
}

// listPage reads one page of work orders: their numbers, which of them are
// overdue and the next cursor.
func (s *shop) listPage(query url.Values) (nos, overdue []int, next string) {
	s.t.Helper()
	var out struct {
		Items      []workOrder `json:"items"`
		NextCursor string      `json:"nextCursor"`
	}
	s.status(s.do("GET", "/work-orders?"+query.Encode(), s.alice, nil), 200).Decode(s.t, &out)
	for _, w := range out.Items {
		nos = append(nos, w.No)
		if w.Overdue {
			overdue = append(overdue, w.No)
		}
	}
	return nos, overdue, out.NextCursor
}

func TestUrgentSort(t *testing.T) {
	t.Parallel()
	s, _ := clockedShop(t)
	o := s.order(s.alice, "a",
		ranked("2027-02-01"), // 1, high
		ranked("2027-01-10"), // 2, low and overdue
		ranked(""),           // 3, high
		ranked("2027-02-01"), // 4, normal
		ranked("2027-01-25"), // 5, high
		ranked("2027-01-20"), // 6, normal, due today
		ranked("2027-01-01"), // 7, high, cancelled
		ranked("2027-02-01")) // 8, high
	for i, p := range []string{"high", "low", "high", "normal", "high", "normal", "high", "high"} {
		if p != "normal" {
			s.prioritize(o.WorkOrders[i].ID, p)
		}
	}
	s.status(s.act(s.alice, o.WorkOrders[6].ID, "cancel", nil), 200)

	pages := s.walk(s.alice, "/work-orders", url.Values{"sort": {"urgent"}, "limit": {"2"}})
	s.wantNos("urgent", pages, 2, 5, 1, 8, 3, 6, 4)
	if len(pages) != 4 {
		t.Errorf("pages: %v", pages)
	}
	// A status filter replaces the limit to unfinished work, and finished work
	// is never overdue.
	s.wantNos("with status", s.walk(s.alice, "/work-orders",
		url.Values{"sort": {"urgent"}, "status": {"submitted,cancelled"}, "limit": {"2"}}), 2, 7, 5, 1, 8, 3, 6, 4)
	s.wantNos("cancelled", s.walk(s.alice, "/work-orders",
		url.Values{"sort": {"urgent"}, "status": {"cancelled"}}), 7)
}

func TestUrgentSortKeepsItsDate(t *testing.T) {
	t.Parallel()
	s, at := clockedShop(t)
	o := s.order(s.alice, "a", ranked("2027-02-01"), ranked("2027-01-20"), ranked("2027-01-20"), ranked("2027-01-22"))
	s.prioritize(o.WorkOrders[0].ID, "high")
	s.prioritize(o.WorkOrders[1].ID, "low")

	// The last second of 2027-01-20 in Asia/Taipei.
	at("2027-01-20T15:59:59Z")
	q := url.Values{"sort": {"urgent"}, "limit": {"2"}}
	first, _, next := s.listPage(q)
	at("2027-01-20T16:00:00Z")
	q.Set("cursor", next)
	second, overdue, last := s.listPage(q)
	if !slices.Equal(first, []int{1, 3}) || !slices.Equal(second, []int{4, 2}) || last != "" {
		t.Errorf("across midnight: %v %v %q", first, second, last)
	}
	// The response still tells what is overdue now.
	if !slices.Equal(overdue, []int{2}) {
		t.Errorf("overdue on the second page: %v", overdue)
	}
	s.wantNos("a new list", s.walk(s.alice, "/work-orders", url.Values{"sort": {"urgent"}}), 3, 2, 1, 4)

	// The overdue filter of later pages uses the date of the first page too:
	// number 4 turns overdue in between.
	q = url.Values{"sort": {"urgent"}, "overdue": {"true"}, "limit": {"1"}}
	first, _, next = s.listPage(q)
	at("2027-01-23T00:00:00Z")
	q.Set("cursor", next)
	second, _, last = s.listPage(q)
	if !slices.Equal(first, []int{3}) || !slices.Equal(second, []int{2}) || last != "" {
		t.Errorf("overdue only: %v %v %q", first, second, last)
	}
}

func TestUrgentCursorIsChecked(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	s.order(s.alice, "a", ranked(""), ranked(""))
	_, _, newest := s.listPage(url.Values{"limit": {"1"}})
	_, _, urgent := s.listPage(url.Values{"sort": {"urgent"}, "limit": {"1"}})
	s.fieldError(s.do("GET", "/work-orders?sort=urgent&cursor="+newest, s.alice, nil), "cursor", "invalid")
	s.fieldError(s.do("GET", "/work-orders?cursor="+urgent, s.alice, nil), "cursor", "invalid")
	s.fieldError(s.do("GET", "/work-orders?sort=urgent&cursor=nonsense", s.alice, nil), "cursor", "invalid")

	for name, change := range map[string]m{
		"no date":    {"today": ""},
		"not a date": {"today": "2027-02-30"},
		"due":        {"due": "soon"},
		"late":       {"late": 2},
		"rank":       {"rank": -1},
		"no":         {"no": 0},
		"type":       {"rank": "0"},
	} {
		c := m{"sort": "urgent", "due": "~", "no": 1, "today": "2027-01-20", "late": 1, "rank": 1}
		for k, v := range change {
			c[k] = v
		}
		r := s.do("GET", "/work-orders?sort=urgent&cursor="+httpx.EncodeCursor(c), s.alice, nil)
		if r.Status != 400 || r.FieldErrors()["cursor"] != "invalid" {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
}

type group struct {
	Process         *ref    `json:"process"`
	StockKey        string  `json:"stockKey"`
	StockPartID     *string `json:"stockPartId"`
	StockSpec       string  `json:"stockSpec"`
	WorkOrderCount  int     `json:"workOrderCount"`
	Remaining       int     `json:"remaining"`
	UnassignedCount int     `json:"unassignedCount"`
	OverdueCount    int     `json:"overdueCount"`
	EarliestDueDate *string `json:"earliestDueDate"`
}

func (s *shop) groups(query url.Values) []group {
	s.t.Helper()
	var out struct {
		Items []group `json:"items"`
	}
	s.status(s.do("GET", "/work-order-groups?"+query.Encode(), s.alice, nil), 200).Decode(s.t, &out)
	return out.Items
}

// openGroup lists the work orders of a group, as the documentation tells.
func (s *shop) openGroup(g group, status string) [][]int {
	s.t.Helper()
	process, stock := "none", "none"
	if g.Process != nil {
		process = g.Process.ID
	}
	if g.StockKey != "" {
		stock = g.StockKey
	}
	return s.walk(s.alice, "/work-orders", url.Values{"processId": {process}, "stockKey": {stock}, "status": {status}})
}

func TestWorkOrderGroups(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	if got := s.groups(nil); got == nil || len(got) != 0 {
		t.Errorf("without work: %v", got)
	}
	stocked := func(spec string) m { return item("x", m{"processId": s.milling, "stockSpec": spec}) }
	o := s.order(s.alice, "a", stocked("3mm PC板"), stocked("3 mm PC 板"), stocked("３mm pc 板"), item("x"), stocked("3mm PC板"))
	s.status(s.act(s.boss, o.WorkOrders[4].ID, "return", m{"reason": "Check"}), 200)

	const open = "submitted,accepted,in_progress"
	got := s.groups(nil)
	if len(got) != 2 {
		t.Fatalf("groups: %+v", got)
	}
	// Equal in overdue work and date, so no process comes first.
	none, pc := got[0], got[1]
	if none.Process != nil || none.StockKey != "" || none.StockPartID != nil || none.StockSpec != "" ||
		none.WorkOrderCount != 1 || none.EarliestDueDate != nil {
		t.Errorf("no process and stock: %+v", none)
	}
	if pc.Process == nil || *pc.Process != (ref{s.milling, "Milling"}) || pc.StockKey != "text:3mmpc板" ||
		pc.StockSpec != "３mm pc 板" || pc.WorkOrderCount != 3 || pc.Remaining != 6 || pc.UnassignedCount != 3 {
		t.Errorf("PC sheet: %+v", pc)
	}
	s.wantNos("the PC sheet", s.openGroup(pc, open), 3, 2, 1)
	s.wantNos("none", s.openGroup(none, open), 4)

	// A given status replaces the default, and the other filters apply.
	if got = s.groups(url.Values{"status": {"returned"}}); len(got) != 1 || got[0].WorkOrderCount != 1 {
		t.Errorf("returned: %+v", got)
	}
	if got = s.groups(url.Values{"processId": {"none"}}); len(got) != 1 || got[0].Process != nil {
		t.Errorf("processId=none: %+v", got)
	}
	s.status(s.act(s.boss, o.WorkOrders[0].ID, "accept", m{"assigneeId": "mia"}), 200)
	got = s.groups(url.Values{"stockKey": {"text:3mmpc板"}})
	if len(got) != 1 || got[0].WorkOrderCount != 3 || got[0].UnassignedCount != 2 {
		t.Errorf("one assigned: %+v", got)
	}

	// Stock chosen from the catalog is a group of its own.
	s.setStored(o.WorkOrders[1].ID, m{"stockPartId": "p1", "stockSpec": "3mm PC板", "stockKey": "part:p1"})
	got = s.groups(url.Values{"stockKey": {"part:p1"}})
	if len(got) != 1 || got[0].StockPartID == nil || *got[0].StockPartID != "p1" || got[0].WorkOrderCount != 1 {
		t.Errorf("catalog part: %+v", got)
	}

	s.fieldError(s.do("GET", "/work-order-groups?status=done", s.alice, nil, apitest.InvalidRequest()), "status", "invalid")
	s.code(s.do("GET", "/work-order-groups", "", nil), 401, "unauthenticated")
}

func TestWorkOrderGroupOrder(t *testing.T) {
	t.Parallel()
	s, _ := clockedShop(t)
	stocked := func(spec, due string) m {
		out := ranked(due)
		out["stockSpec"] = spec
		return out
	}
	s.order(s.alice, "a", stocked("e", ""), stocked("a", "2027-02-01"), stocked("b", "2027-03-01"),
		stocked("c", "2027-01-20"), stocked("d", ""), stocked("b", "2027-01-10"))

	got := s.groups(nil)
	var keys []string
	for _, g := range got {
		keys = append(keys, g.StockSpec)
	}
	s.wantStrings("order", keys, "b", "c", "a", "d", "e")
	if b := got[0]; b.WorkOrderCount != 2 || b.OverdueCount != 1 || b.EarliestDueDate == nil || *b.EarliestDueDate != "2027-01-10" {
		t.Errorf("b: %+v", b)
	}
	// Due today is not overdue.
	if c := got[1]; c.OverdueCount != 0 {
		t.Errorf("c: %+v", c)
	}
}

type workload struct {
	AcceptedCount   int `json:"acceptedCount"`
	InProgressCount int `json:"inProgressCount"`
	OverdueCount    int `json:"overdueCount"`
	Remaining       int `json:"remaining"`
}

func (s *shop) wantWorkload(what string, unassigned workload, want ...string) {
	s.t.Helper()
	var out struct {
		Items []struct {
			Assignee ref `json:"assignee"`
			workload
		} `json:"items"`
		Unassigned workload `json:"unassigned"`
	}
	s.status(s.do("GET", "/assignee-workload", s.alice, nil), 200).Decode(s.t, &out)
	var got []string
	for _, x := range out.Items {
		got = append(got, fmt.Sprintf("%s %+v", x.Assignee.ID, x.workload))
	}
	s.wantStrings(what, got, want...)
	if out.Unassigned != unassigned {
		s.t.Errorf("%s: unassigned %+v, want %+v", what, out.Unassigned, unassigned)
	}
}

func TestAssigneeWorkload(t *testing.T) {
	t.Parallel()
	s, _ := clockedShop(t)
	line := func(who string, w workload) string { return fmt.Sprintf("%s %+v", who, w) }
	o := s.order(s.alice, "a", ranked("2027-01-10"), ranked(""), ranked(""), ranked(""), ranked("2027-01-10"))
	s.wantWorkload("nothing accepted", workload{})

	for i, who := range []any{"mia", "mia", nil, "boss"} {
		body := m{"processId": s.milling}
		if who != nil {
			body["assigneeId"] = who
		}
		s.status(s.act(s.boss, o.WorkOrders[i].ID, "accept", body), 200)
	}
	s.wantWorkload("assigned", workload{AcceptedCount: 1, Remaining: 2},
		line("mia", workload{AcceptedCount: 2, OverdueCount: 1, Remaining: 4}),
		line("boss", workload{AcceptedCount: 1, Remaining: 2}))

	second := o.WorkOrders[1].ID
	s.status(s.act(s.mia, second, "start", nil), 200)
	s.wantWorkload("started", workload{AcceptedCount: 1, Remaining: 2},
		line("mia", workload{AcceptedCount: 1, InProgressCount: 1, OverdueCount: 1, Remaining: 4}),
		line("boss", workload{AcceptedCount: 1, Remaining: 2}))

	records := "/work-orders/" + second + "/records"
	s.status(s.do("POST", records, s.admin, m{"kind": "production", "quantity": 2}), 201)
	s.status(s.do("POST", records, s.admin, m{"kind": "inspection", "passed": 2, "rework": 0, "scrapped": 0}), 201)
	// As many work orders each: by id.
	s.wantWorkload("completed", workload{AcceptedCount: 1, Remaining: 2},
		line("boss", workload{AcceptedCount: 1, Remaining: 2}),
		line("mia", workload{AcceptedCount: 1, OverdueCount: 1, Remaining: 2}))

	s.status(s.act(s.boss, o.WorkOrders[3].ID, "cancel", m{"reason": "Not needed"}), 200)
	s.wantWorkload("cancelled", workload{AcceptedCount: 1, Remaining: 2},
		line("mia", workload{AcceptedCount: 1, OverdueCount: 1, Remaining: 2}))

	s.code(s.do("GET", "/assignee-workload", "", nil), 401, "unauthenticated")
}

// specs returns the suggested stock texts.
func (s *shop) specs(query url.Values) []string {
	s.t.Helper()
	var out struct {
		Items []struct {
			StockKey  string `json:"stockKey"`
			StockSpec string `json:"stockSpec"`
		} `json:"items"`
	}
	s.status(s.do("GET", "/stock-specs?"+query.Encode(), s.alice, nil), 200).Decode(s.t, &out)
	var got []string
	for _, x := range out.Items {
		if !strings.HasPrefix(x.StockKey, "text:") {
			s.t.Errorf("stockKey %q", x.StockKey)
		}
		got = append(got, x.StockSpec)
	}
	return got
}

func TestStockSpecs(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	stocked := func(spec string) m { return item("x", m{"stockSpec": spec}) }
	o := s.order(s.alice, "a", stocked("3mm PC板"), stocked("Pipe (48.6)"), stocked("3 mm PC 板"), stocked("a.b*c"),
		stocked("aXbbc"), item("x"), stocked("3mm Steel"), stocked("Old stock"))
	s.setStored(o.WorkOrders[6].ID, m{"stockPartId": "p1", "stockKey": "part:p1"})
	s.status(s.act(s.alice, o.WorkOrders[7].ID, "cancel", nil), 200)

	all := []string{"Old stock", "aXbbc", "a.b*c", "3 mm PC 板", "Pipe (48.6)"}
	s.wantStrings("all", s.specs(nil), all...)
	s.wantStrings("blank", s.specs(url.Values{"query": {"  "}}), all...)
	for query, want := range map[string][]string{
		"３ MM":        {"3 mm PC 板"},
		"PIPE (48.":   {"Pipe (48.6)"},
		"a.b*":        {"a.b*c"},
		"a":           {"aXbbc", "a.b*c"},
		"mm":          nil,
		".*":          nil,
		"(":           nil,
		"a\x00":       nil,
		"a\U0010FFFF": nil,
		"\uD7FF":      nil,
	} {
		s.wantStrings(fmt.Sprintf("query %q", query), s.specs(url.Values{"query": {query}}), want...)
	}
	s.code(s.do("GET", "/stock-specs", "", nil), 401, "unauthenticated")
}

func TestStockSpecsLimit(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	var items []m
	for i := range 22 {
		items = append(items, item("x", m{"stockSpec": fmt.Sprintf("Bar %02d", i)}))
	}
	s.order(s.alice, "a", items...)
	if got := s.specs(nil); len(got) != 20 || got[0] != "Bar 21" || got[19] != "Bar 02" {
		t.Errorf("default: %v", got)
	}
	s.wantStrings("limit", s.specs(url.Values{"limit": {"2"}}), "Bar 21", "Bar 20")

	var out struct {
		Items []m `json:"items"`
	}
	s.status(s.do("GET", "/stock-specs?limit=100", s.alice, nil, apitest.InvalidRequest()), 200).Decode(t, &out)
	if len(out.Items) != 20 {
		t.Errorf("limit above the maximum: %d items", len(out.Items))
	}
	s.fieldError(s.do("GET", "/stock-specs?limit=0", s.alice, nil, apitest.InvalidRequest()), "limit", "invalid")
	s.fieldError(s.do("GET", "/stock-specs?query="+strings.Repeat("a", 201), s.alice, nil, apitest.InvalidRequest()),
		"query", "too_long")
}
