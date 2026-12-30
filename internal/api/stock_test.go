package api_test

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/team6083/work-orders/internal/testutil"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

const stockPartsPath = "/stock-parts"

// newStockShop is a shop connected to a fake partbook with an active PC sheet
// and PVC tube and an inactive part.
func newStockShop(t *testing.T, env map[string]string) (*shop, *testutil.Partbook) {
	t.Helper()
	pb := testutil.NewPartbook(t)
	pb.Put(testutil.FakePart{ID: "p1", Name: "PC sheet", Description: "3 mm", CategoryID: "sheet"})
	pb.Put(testutil.FakePart{ID: "p2", Name: "PVC tube", CategoryID: "tube"})
	pb.Put(testutil.FakePart{ID: "old", Name: "Old sheet", CategoryID: "sheet", Status: "inactive"})
	vars := map[string]string{
		"INTAKE_ROLES": "intake", "PARTBOOK_BASE_URL": pb.URL,
		"OIDC_SERVICE_CLIENT_ID": testutil.ServiceClientID, "OIDC_SERVICE_CLIENT_SECRET": testutil.ServiceClientSecret,
	}
	for k, v := range env {
		vars[k] = v
	}
	s := newShop(t, apitest.WithEnv(vars))
	pb.Trust(s.env.Issuer)
	return s, pb
}

// wantItems checks details.items of an error.
func wantItems(t *testing.T, r *apitest.Resp, want ...m) {
	t.Helper()
	var got struct {
		Error struct {
			Details struct {
				Items []m `json:"items"`
			} `json:"details"`
		} `json:"error"`
	}
	r.Decode(t, &got)
	wantJSON, _ := json.Marshal(want)
	var normal []m
	_ = json.Unmarshal(wantJSON, &normal)
	if !reflect.DeepEqual(got.Error.Details.Items, normal) {
		t.Fatalf("items %v, want %v", got.Error.Details.Items, normal)
	}
}

func wantStock(t *testing.T, w workOrder, id, spec, key string) {
	t.Helper()
	got := ""
	if w.StockPartID != nil {
		got = *w.StockPartID
	}
	if got != id || w.StockSpec != spec || w.StockKey != key {
		t.Fatalf("stock %q %q %q, want %q %q %q", got, w.StockSpec, w.StockKey, id, spec, key)
	}
}

func TestChooseStockPart(t *testing.T) {
	t.Parallel()
	s, pb := newStockShop(t, nil)
	var o order
	s.status(s.do("POST", "/orders", s.alice, m{"title": "Stock", "items": []m{
		item("a", m{"stockPartId": "p1"}), item("b", m{"stockPartId": "p1"}), item("c", m{"stockPartId": "p2"}),
	}}, apitest.Header("X-Request-ID", "rid-stock")), 201).Decode(t, &o)
	wantStock(t, o.WorkOrders[0], "p1", "PC sheet", "part:p1")
	wantStock(t, o.WorkOrders[2], "p2", "PVC tube", "part:p2")
	if pb.Calls("/parts/p1") != 1 || pb.Calls("/parts/p2") != 1 || pb.TotalCalls() != 2 {
		t.Fatalf("%d calls", pb.TotalCalls())
	}
	if _, h := pb.Last(); h.Get("X-Request-ID") != "rid-stock" {
		t.Fatalf("request id %q", h.Get("X-Request-ID"))
	}

	// What partbook does later does not change the work order, and the current
	// part sent again is not asked about.
	pb.Put(testutil.FakePart{ID: "p1", Name: "Renamed", Status: "inactive"})
	id := o.WorkOrders[0].ID
	var w workOrder
	s.status(s.patch(s.alice, id, m{"stockPartId": "p1", "note": "n"}), 200).Decode(t, &w)
	wantStock(t, w, "p1", "PC sheet", "part:p1")
	if pb.TotalCalls() != 2 {
		t.Fatalf("%d calls", pb.TotalCalls())
	}

	// Text equal to the current name is no change: the part stays chosen.
	before, tag := s.get(id)
	events := len(s.events(id))
	r := s.status(s.patch(s.alice, id, m{"stockSpec": "PC sheet"}), 200)
	r.Decode(t, &w)
	wantStock(t, w, "p1", "PC sheet", "part:p1")
	after, _ := s.get(id)
	wantStock(t, after, "p1", "PC sheet", "part:p1")
	if etag(r) != tag || after.Version != before.Version || len(s.events(id)) != events {
		t.Fatalf("version %d, want %d; %d events, want %d", after.Version, before.Version, len(s.events(id)), events)
	}

	s.status(s.patch(s.alice, id, m{"stockSpec": "3 mm PC"}), 200).Decode(t, &w)
	wantStock(t, w, "", "3 mm PC", "text:3mmpc")
	s.status(s.patch(s.alice, id, m{"stockPartId": "p2"}), 200).Decode(t, &w)
	wantStock(t, w, "p2", "PVC tube", "part:p2")
	s.status(s.act(s.boss, id, "accept", m{"stockPartId": "p2"}), 200)

	other := o.WorkOrders[2].ID
	pb.Put(testutil.FakePart{ID: "p3", Name: "Al bar"})
	s.status(s.act(s.boss, other, "accept", m{"stockPartId": "p3"}), 200).Decode(t, &w)
	wantStock(t, w, "p3", "Al bar", "part:p3")

	in := intakeItem("i1")
	in["stockPartId"] = "p3"
	s.status(s.do("POST", intakePath, s.svc, intakeBody(in)), 201).Decode(t, &o)
	wantStock(t, o.WorkOrders[0], "p3", "Al bar", "part:p3")
	// A repeat asks partbook nothing, whatever became of the part.
	pb.Answer(500, "")
	calls := pb.TotalCalls()
	s.status(s.do("POST", intakePath, s.svc, intakeBody(in)), 200)
	if pb.TotalCalls() != calls {
		t.Fatal("a repeat asked partbook")
	}
}

func TestStockPartRefused(t *testing.T) {
	t.Parallel()
	s, pb := newStockShop(t, nil)
	create := func(items ...m) *apitest.Resp {
		return s.do("POST", "/orders", s.alice, m{"title": "Stock", "items": items})
	}
	r := create(item("a", m{"stockPartId": "p1"}), item("b", m{"stockPartId": "gone"}), item("c", m{"stockPartId": "gone"}))
	s.fieldError(r, "items[1].stockPartId", "not_found")
	s.fieldError(r, "items[2].stockPartId", "not_found")
	if pb.TotalCalls() != 2 {
		t.Fatalf("%d calls", pb.TotalCalls())
	}
	r = s.code(create(item("a"), item("b", m{"stockPartId": "old"})), 409, "stock_unavailable")
	wantItems(t, r, m{"index": 1})
	in := intakeItem("i1")
	in["stockPartId"] = "old"
	r = s.code(s.do("POST", intakePath, s.svc, intakeBody(in)), 409, "stock_unavailable")
	wantItems(t, r, m{"index": 0, "itemId": "i1"})
	s.fieldError(create(item("a", m{"stockPartId": "p1", "stockSpec": "PC"})), "items[0].stockSpec", "invalid")
	if n := s.count("orders") + s.count("workOrders") + s.count("intakeRequests"); n != 0 {
		t.Fatalf("%d documents written", n)
	}

	id := s.order(s.alice, "Plain", item("a")).WorkOrders[0].ID
	for _, send := range []func(string) *apitest.Resp{
		func(part string) *apitest.Resp { return s.patch(s.alice, id, m{"stockPartId": part}) },
		func(part string) *apitest.Resp { return s.act(s.boss, id, "accept", m{"stockPartId": part}) },
	} {
		s.fieldError(send("gone"), "stockPartId", "not_found")
		wantItems(t, s.code(send("old"), 409, "stock_unavailable"), m{"id": id})
	}
	s.fieldError(s.patch(s.alice, id, m{"stockPartId": "p1", "stockSpec": "PC"}, apitest.InvalidRequest()), "stockSpec", "invalid")
	if w, _ := s.get(id); w.Version != 1 || w.StockPartID != nil {
		t.Fatalf("%+v", w)
	}
}

func TestStockPartsWhilePartbookFails(t *testing.T) {
	t.Parallel()
	s, pb := newStockShop(t, map[string]string{"PARTBOOK_TIMEOUT": "1s"})
	chosen := s.order(s.alice, "Chosen", item("a", m{"stockPartId": "p1"})).WorkOrders[0].ID
	plain := s.order(s.alice, "Plain", item("b")).WorkOrders[0].ID

	fails := func(status int, code string) {
		t.Helper()
		for _, r := range []*apitest.Resp{
			s.do("GET", stockPartsPath, s.alice, nil),
			s.do("POST", "/orders", s.alice, m{"title": "x", "items": []m{item("a", m{"stockPartId": "p2"})}}),
			s.patch(s.alice, plain, m{"stockPartId": "p2"}),
			s.act(s.boss, plain, "accept", m{"stockPartId": "p2"}),
		} {
			s.code(r, status, code)
			if strings.Contains(string(r.Body), "upstream secret") {
				t.Fatalf("upstream text passed on: %s", r.Body)
			}
		}
		in := intakeItem("i1")
		in["stockPartId"] = "p2"
		s.code(s.do("POST", intakePath, s.svc, intakeBody(in)), status, code)
	}
	pb.Answer(500, "upstream secret")
	fails(503, "upstream_unavailable")
	pb.Answer(403, "upstream secret")
	fails(503, "upstream_unavailable")
	pb.Answer(0, "")
	pb.Slow(3 * s.env.Config.PartbookTimeout)
	fails(504, "upstream_timeout")
	pb.Slow(0)
	pb.Answer(503, "")

	// Work with text and with a part chosen before goes on.
	s.order(s.alice, "Text", item("c", m{"stockSpec": "PC"}))
	s.status(s.patch(s.alice, plain, m{"stockSpec": "PC"}), 200)
	s.status(s.act(s.boss, chosen, "accept", m{"processId": s.milling, "stockPartId": "p1"}), 200)
	s.status(s.act(s.mia, chosen, "start", nil), 200)
	s.status(s.do("POST", "/work-orders/"+chosen+"/records", s.mia, m{"kind": "production", "quantity": 1}), 201)

	// A request partbook calls wrong is a fault of this service.
	pb.Answer(400, "upstream secret")
	s.code(s.do("GET", stockPartsPath, s.alice, nil), 500, "internal_error")
	s.code(s.do("POST", "/orders", s.alice, m{"title": "x", "items": []m{item("a", m{"stockPartId": "p2"})}}), 500, "internal_error")

	logs := s.env.Logs.String()
	if !strings.Contains(logs, "reading partbook failed") {
		t.Fatal("failures are not logged")
	}
	for _, secret := range []string{testutil.ServiceClientSecret, "service-token", "upstream secret"} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs contain %q", secret)
		}
	}
}

type stockPage struct {
	Items []struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"items"`
	NextCursor string `json:"nextCursor"`
}

func TestListStockParts(t *testing.T) {
	t.Parallel()
	s, pb := newStockShop(t, nil)
	list := func(query url.Values, opts ...apitest.CallOption) stockPage {
		t.Helper()
		var out stockPage
		s.status(s.do("GET", stockPartsPath+"?"+query.Encode(), s.alice, nil, opts...), 200).Decode(t, &out)
		return out
	}
	first := list(url.Values{"limit": {"1"}, "query": {"  "}})
	if len(first.Items) != 1 || first.Items[0].ID != "p1" || first.Items[0].Name != "PC sheet" ||
		first.Items[0].Description != "3 mm" || first.NextCursor == "" {
		t.Fatalf("%+v", first)
	}
	if q, _ := pb.Last(); q.Has("q") || q.Has("categoryId") {
		t.Fatalf("query %v", q)
	}
	second := list(url.Values{"limit": {"1"}, "cursor": {first.NextCursor}})
	if len(second.Items) != 1 || second.Items[0].ID != "p2" || second.NextCursor != "" {
		t.Fatalf("%+v", second)
	}
	if got := list(url.Values{"query": {"tube"}, "limit": {"500"}}, apitest.InvalidRequest()); len(got.Items) != 1 || got.Items[0].ID != "p2" {
		t.Fatalf("%+v", got)
	}
	if q, _ := pb.Last(); q.Get("limit") != "100" {
		t.Fatalf("query %v", q)
	}

	bad := func(query, field, code string) {
		t.Helper()
		s.fieldError(s.do("GET", stockPartsPath+"?"+query, s.alice, nil, apitest.InvalidRequest()), field, code)
	}
	calls := pb.TotalCalls()
	bad("query="+strings.Repeat("x", 201), "query", "too_long")
	bad("query=a%00", "query", "invalid")
	bad("query=%ff", "query", "invalid")
	bad("limit=0", "limit", "invalid")
	bad("cursor=???", "cursor", "invalid")
	bad("cursor=e30", "cursor", "invalid") // {}
	if pb.TotalCalls() != calls {
		t.Fatal("an invalid request reached partbook")
	}
	// A cursor that partbook does not know.
	bad("cursor=eyJuZXh0IjoieCJ9", "cursor", "invalid") // {"next":"x"}

	s.code(s.do("GET", stockPartsPath, "", nil), 401, "unauthenticated")
}

func TestStockCategory(t *testing.T) {
	t.Parallel()
	s, _ := newStockShop(t, map[string]string{"PARTBOOK_STOCK_CATEGORY_ID": "tube"})
	var out stockPage
	s.status(s.do("GET", stockPartsPath, s.alice, nil), 200).Decode(t, &out)
	if len(out.Items) != 1 || out.Items[0].ID != "p2" {
		t.Fatalf("%+v", out)
	}
	// The setting does not limit what can be chosen.
	s.order(s.alice, "Sheet", item("a", m{"stockPartId": "p1"}))
}

func TestStockPartsSwitch(t *testing.T) {
	t.Parallel()
	enabled := func(s *shop) bool {
		var out struct {
			Items []struct {
				StockPartsEnabled bool `json:"stockPartsEnabled"`
			} `json:"items"`
		}
		s.status(s.do("GET", "/workshops", s.alice, nil), 200).Decode(t, &out)
		return out.Items[0].StockPartsEnabled
	}
	on, _ := newStockShop(t, nil)
	if !enabled(on) {
		t.Fatal("not enabled")
	}
	off := newShop(t)
	if enabled(off) {
		t.Fatal("enabled without a catalog")
	}
	off.code(off.do("GET", stockPartsPath, off.alice, nil), 503, "upstream_unavailable")
	off.code(off.do("POST", "/orders", off.alice, m{"title": "x", "items": []m{item("a", m{"stockPartId": "p1"})}}),
		503, "upstream_unavailable")
}
