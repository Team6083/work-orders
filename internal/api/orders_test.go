package api_test

import (
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/team6083/work-orders/internal/testutil/apitest"
)

func TestManualOrder(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	nobody := s.signIn("nobody")
	lathe := s.process("Lathe")

	r := s.status(s.do("POST", "/orders", nobody, m{"title": "Spares", "items": []m{
		item("Jig"),
		item("Arm", m{"processId": s.milling, "dueDate": "2027-01-20", "stockSpec": "3 mm PC"}),
		item("Cap", m{"processId": lathe, "dueDate": nil, "stockPartId": nil}),
	}}), 201)
	var o order
	r.Decode(t, &o)
	if r.Header.Get("Location") != "/api/v1/orders/"+o.ID || etag(r) != `"1"` || o.Workshop != "main" ||
		o.Requester.ID != "nobody" || o.Progress.Total != 3 || len(o.WorkOrders) != 3 {
		t.Fatalf("%s", r.Body)
	}
	jig := o.WorkOrders[0]
	if jig.Source.System != "manual" || jig.Source.ProjectKey != nil || jig.Source.ItemID != nil || jig.Part["partNumber"] != "" ||
		jig.Part["material"] != "" || jig.Note != "" || jig.DueDate != nil || jig.Process != nil || jig.StockKey != "" ||
		jig.Priority != "normal" || jig.Fulfillment != "in_house" || jig.Assignee != nil || jig.Order.Title != "Spares" {
		t.Fatalf("%+v", jig)
	}
	if o.WorkOrders[1].Process.ID != s.milling || o.WorkOrders[2].Process.Name != "Lathe" || o.WorkOrders[2].No != 3 {
		t.Fatalf("%s", r.Body)
	}

	// Progress follows the work orders.
	s.status(s.act(nobody, jig.ID, "cancel", nil), 200)
	s.setStored(o.WorkOrders[1].ID, m{"status": "completed"})
	var now order
	s.status(s.do("GET", "/orders/"+o.ID, s.alice, nil), 200).Decode(t, &now)
	if now.Progress.Total != 3 || now.Progress.Completed != 1 || now.Progress.Cancelled != 1 || now.Version != 1 {
		t.Fatalf("%+v", now.Progress)
	}
	s.code(s.do("GET", "/orders/nope", s.alice, nil), 404, "not_found")
}

func TestManualOrderValidation(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	post := func(body m) *apitest.Resp { return s.do("POST", "/orders", s.alice, body, apitest.InvalidRequest()) }
	order1 := func(it m) *apitest.Resp { return post(m{"title": "x", "items": []m{it}}) }

	r := s.code(post(m{"items": []m{
		item("ok"),
		{"part": m{"name": "", "partNumber": strings.Repeat("x", 61)}},
		item("x", m{"quantity": 10000, "note": strings.Repeat("x", 2001), "stockSource": " a", "dueDate": "tomorrow"}),
	}}), 400, "invalid_request")
	got := r.FieldErrors()
	for field, code := range map[string]string{
		"title": "required", "items[1].part.name": "required", "items[1].part.partNumber": "too_long",
		"items[1].quantity": "required", "items[2].quantity": "out_of_range", "items[2].note": "too_long",
		"items[2].stockSource": "surrounding_whitespace", "items[2].dueDate": "invalid",
	} {
		if got[field] != code {
			t.Errorf("%s: %q, want %q", field, got[field], code)
		}
	}
	for _, field := range []string{"machine", "fulfillment", "assigneeId", "priority"} {
		s.fieldError(order1(item("x", m{field: "x"})), field, "unknown_field")
	}
	s.fieldError(post(m{"title": "x", "items": []m{}}), "items", "required")
	s.fieldError(post(m{"title": "x", "items": slices.Repeat([]m{item("x")}, 101)}), "items", "too_long")
	s.fieldError(post(m{"title": "x", "workshop": "nope", "items": []m{item("x")}}), "workshop", "not_found")
	s.fieldError(order1(item("x", m{"processId": "nope"})), "items[0].processId", "not_found")
	s.code(order1(item("x", m{"stockPartId": "p1"})), 503, "upstream_unavailable")
	s.fieldError(order1(item("x", m{"stockPartId": "p1", "stockSpec": "PC"})), "items[0].stockSpec", "invalid")
	s.retire(s.milling)
	r = s.code(order1(item("x", m{"processId": s.milling})), 409, "process_unavailable")
	if !strings.Contains(string(r.Body), `"items":[{"index":0}]`) {
		t.Fatalf("%s", r.Body)
	}
	if n := s.count("orders") + s.count("workOrders"); n != 0 {
		t.Fatalf("%d documents written", n)
	}
}

func TestConcurrentOrdersGetDistinctNumbers(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	out := make([]*apitest.Resp, 10)
	var wg sync.WaitGroup
	for i := range out {
		wg.Go(func() {
			out[i] = s.do("POST", "/orders", s.alice, m{"title": "x", "items": []m{item("a"), item("b"), item("c")}})
		})
	}
	wg.Wait()
	var orderNos, nos []int
	for _, r := range out {
		var o order
		s.status(r, 201).Decode(t, &o)
		orderNos = append(orderNos, o.No)
		for _, w := range o.WorkOrders {
			nos = append(nos, w.No)
		}
	}
	slices.Sort(orderNos)
	slices.Sort(nos)
	for i, n := range nos {
		if n != i+1 {
			t.Fatalf("work orders: %v", nos)
		}
	}
	if !slices.Equal(orderNos, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) || len(nos) != 30 {
		t.Fatalf("%v %v", orderNos, nos)
	}
}

func TestListOrders(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	var ids []string
	for range 5 {
		ids = append(ids, s.order(s.alice, "a", item("x")).WorkOrders[0].ID)
	}
	s.status(s.do("POST", intakePath, s.svc, intakeBody(intakeItem("i1"))), 201) // order 6, of carol
	// Orders 2 and 4 are finished.
	s.setStored(ids[1], m{"status": "completed"})
	s.status(s.act(s.alice, ids[3], "cancel", nil), 200)

	list := func(q url.Values) [][]int { return s.walk(s.alice, "/orders", q) }
	two := func(k, v string) url.Values { return url.Values{"limit": {"2"}, k: {v}} }
	all := list(url.Values{"limit": {"2"}})
	s.wantNos("all", all, 6, 5, 4, 3, 2, 1)
	if len(all) != 3 {
		t.Errorf("pages: %v", all)
	}
	open := list(two("open", "true"))
	s.wantNos("open", open, 6, 5, 3, 1)
	if len(open) != 2 {
		t.Errorf("open pages: %v", open)
	}
	s.wantNos("mine", list(two("requester", "me")), 5, 4, 3, 2, 1)
	s.wantNos("of carol", list(two("requester", "carol")), 6)
	s.wantNos("project", list(two("projectKey", "a/b")), 6)

	var page struct {
		Items []order `json:"items"`
	}
	s.status(s.do("GET", "/orders?limit=3", s.alice, nil), 200).Decode(t, &page)
	if x := page.Items[2]; x.No != 4 || x.Progress.Total != 1 || x.Progress.Cancelled != 1 || x.WorkOrders != nil ||
		x.Requester.Name != "Test alice" {
		t.Errorf("%+v", x)
	}
	s.fieldError(s.do("GET", "/orders?open=false", s.alice, nil, apitest.InvalidRequest()), "open", "invalid")
	s.fieldError(s.do("GET", "/orders?cursor=!", s.alice, nil), "cursor", "invalid")
}

func TestUpdateOrder(t *testing.T) {
	t.Parallel()
	s := newShop(t)
	o := s.order(s.alice, "Old", item("x"))
	path := "/orders/" + o.ID
	patch := func(token, tag string, body m, opts ...apitest.CallOption) *apitest.Resp {
		return s.do("PATCH", path, token, body, append(opts, apitest.IfMatch(tag))...)
	}
	s.code(patch(s.mia, `"1"`, m{"title": "No"}), 403, "forbidden")
	s.code(s.do("PATCH", path, s.alice, m{}, apitest.InvalidRequest()), 428, "if_match_required")
	s.fieldError(patch(s.alice, `"1"`, m{"title": ""}, apitest.InvalidRequest()), "title", "required")
	s.fieldError(patch(s.alice, `"1"`, m{"title": nil}, apitest.InvalidRequest()), "title", "invalid")
	r := s.status(patch(s.alice, `"1"`, m{"title": "Old"}), 200)
	if etag(r) != `"1"` || len(s.auditLines(`"action":"order_update"`)) != 0 {
		t.Fatalf("no-op: %s", r.Body)
	}
	r = s.status(patch(s.alice, `"1"`, m{"title": "New"}), 200)
	if etag(r) != `"2"` || r.JSON(t)["title"] != "New" {
		t.Fatalf("%s", r.Body)
	}
	s.code(patch(s.alice, `"1"`, m{"title": "Newer"}), 412, "version_conflict")
	s.status(patch(s.boss, `"2"`, m{"title": "Boss"}), 200)
	lines := s.auditLines(`"action":"order_update"`, `"actor":"alice"`, `{"field":"title","from":"Old","to":"New"}`)
	if len(lines) != 1 {
		t.Errorf("%v", s.auditLines(`"action":"order_update"`))
	}
	if w, _ := s.get(o.WorkOrders[0].ID); w.Order.Title != "Boss" {
		t.Errorf("%+v", w.Order)
	}
}
