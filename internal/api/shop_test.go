package api_test

import (
	"context"
	"net/url"
	"slices"
	"testing"

	"github.com/team6083/work-orders/internal/testutil"
	"github.com/team6083/work-orders/internal/testutil/apitest"
)

// shop is a world with a requester, a production manager, a maker, a system
// that submits orders and one process.
type shop struct {
	*world
	alice, boss, mia, svc string
	milling               string
}

func newShop(t *testing.T, opts ...apitest.Option) *shop {
	t.Helper()
	e := apitest.New(t, append([]apitest.Option{apitest.WithEnv(map[string]string{"INTAKE_ROLES": "intake"})}, opts...)...)
	s := &shop{world: &world{t: t, env: e, admin: e.AdminToken(t, "root")}}
	s.alice, s.boss, s.mia = s.signIn("alice"), s.signIn("boss"), s.signIn("mia")
	s.bind("user", "boss", "production_manager")
	s.bind("user", "mia", "maker")
	s.svc = s.user("svc", apitest.AsServiceAccount("part-numbers-svc"), apitest.WithRealmRoles("intake"))
	s.milling = s.process("Milling")
	return s
}

func (s *shop) process(name string) string {
	s.t.Helper()
	return s.status(s.do("POST", processesPath, s.admin, m{"name": name}), 201).JSON(s.t)["id"].(string)
}

func (s *shop) retire(processID string) {
	s.t.Helper()
	s.status(s.do("PATCH", processesPath+"/"+processID, s.admin, m{"status": "retired"}, apitest.IfMatch(`"1"`)), 200)
}

type ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type workOrder struct {
	ID       string `json:"id"`
	Workshop string `json:"workshop"`
	No       int    `json:"no"`
	Status   string `json:"status"`
	Version  int    `json:"version"`
	Order    struct {
		ID    string `json:"id"`
		No    int    `json:"no"`
		Title string `json:"title"`
	} `json:"order"`
	Source struct {
		System       string  `json:"system"`
		ProjectKey   *string `json:"projectKey"`
		ItemID       *string `json:"itemId"`
		BomReleaseNo *string `json:"bomReleaseNo"`
	} `json:"source"`
	Part         map[string]string `json:"part"`
	Quantity     int               `json:"quantity"`
	DueDate      *string           `json:"dueDate"`
	Note         string            `json:"note"`
	Requester    ref               `json:"requester"`
	Assignee     *ref              `json:"assignee"`
	Process      *ref              `json:"process"`
	Counts       map[string]int    `json:"counts"`
	StockPartID  *string           `json:"stockPartId"`
	StockSpec    string            `json:"stockSpec"`
	StockKey     string            `json:"stockKey"`
	Machine      string            `json:"machine"`
	Fulfillment  string            `json:"fulfillment"`
	Priority     string            `json:"priority"`
	StatusReason *string           `json:"statusReason"`
	ClosedShort  bool              `json:"closedShort"`
	Overdue      bool              `json:"overdue"`
}

type order struct {
	ID        string `json:"id"`
	Workshop  string `json:"workshop"`
	No        int    `json:"no"`
	Title     string `json:"title"`
	Version   int    `json:"version"`
	Requester ref    `json:"requester"`
	Progress  struct {
		Total     int `json:"total"`
		Completed int `json:"completed"`
		Cancelled int `json:"cancelled"`
	} `json:"progress"`
	WorkOrders []workOrder `json:"workOrders"`
}

// item is one item of a manual order.
func item(name string, extra ...m) m {
	out := m{"part": m{"name": name}, "quantity": 2}
	for _, e := range extra {
		for k, v := range e {
			out[k] = v
		}
	}
	return out
}

func (s *shop) order(token, title string, items ...m) order {
	s.t.Helper()
	var out order
	s.status(s.do("POST", "/orders", token, m{"title": title, "items": items}), 201).Decode(s.t, &out)
	return out
}

// get returns a work order and its ETag.
func (s *shop) get(id string) (workOrder, string) {
	s.t.Helper()
	r := s.status(s.do("GET", "/work-orders/"+id, s.admin, nil), 200)
	var out workOrder
	r.Decode(s.t, &out)
	return out, etag(r)
}

// act runs an action with the current ETag. A nil map sends no body.
func (s *shop) act(token, id, action string, body any) *apitest.Resp {
	s.t.Helper()
	// A nil map in an interface is not nil and would be sent as null.
	if x, ok := body.(m); ok && x == nil {
		body = nil
	}
	_, tag := s.get(id)
	return s.do("POST", "/work-orders/"+id+"/"+action, token, body, apitest.IfMatch(tag))
}

// patch changes a work order with the current ETag.
func (s *shop) patch(token, id string, body m, opts ...apitest.CallOption) *apitest.Resp {
	s.t.Helper()
	_, tag := s.get(id)
	return s.do("PATCH", "/work-orders/"+id, token, body, append(opts, apitest.IfMatch(tag))...)
}

// setStored changes a stored work order behind the back of the API.
func (s *shop) setStored(id string, set m) {
	s.t.Helper()
	if _, err := s.env.Store.WorkOrders().UpdateOne(context.Background(), m{"_id": id}, m{"$set": set}); err != nil {
		s.t.Fatal(err)
	}
}

// inState makes a work order of alice in the given state.
func (s *shop) inState(state string) string {
	s.t.Helper()
	id := s.order(s.alice, "State "+state, item("Plate")).WorkOrders[0].ID
	accept := func() { s.status(s.act(s.boss, id, "accept", m{"processId": s.milling}), 200) }
	switch state {
	case "submitted":
	case "returned":
		s.status(s.act(s.boss, id, "return", m{"reason": "Check the size"}), 200)
	case "accepted":
		accept()
	case "in_progress":
		accept()
		s.status(s.act(s.mia, id, "start", nil), 200)
	case "cancelled":
		s.status(s.act(s.alice, id, "cancel", nil), 200)
	case "completed":
		accept()
		records := "/work-orders/" + id + "/records"
		s.status(s.do("POST", records, s.admin, m{"kind": "production", "quantity": 2}), 201)
		s.status(s.do("POST", records, s.admin, m{"kind": "inspection", "passed": 2, "rework": 0, "scrapped": 0}), 201)
	default:
		s.t.Fatalf("state %q", state)
	}
	return id
}

// walk follows the cursors of a list and returns the pages of "no" values.
func (s *shop) walk(token, path string, query url.Values) [][]int {
	s.t.Helper()
	var pages [][]int
	for cursor := ""; ; {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var out struct {
			Items []struct {
				No int `json:"no"`
			} `json:"items"`
			NextCursor string `json:"nextCursor"`
		}
		s.status(s.do("GET", path+"?"+q.Encode(), token, nil), 200).Decode(s.t, &out)
		var page []int
		for _, x := range out.Items {
			page = append(page, x.No)
		}
		pages = append(pages, page)
		if cursor = out.NextCursor; cursor == "" || len(pages) > 20 {
			return pages
		}
	}
}

func (s *shop) wantNos(what string, pages [][]int, want ...int) {
	s.t.Helper()
	if got := slices.Concat(pages...); !slices.Equal(got, want) {
		s.t.Errorf("%s: %v, want %v", what, pages, want)
	}
}

func (s *shop) count(collection string) int {
	s.t.Helper()
	n, err := s.env.Store.DB().Collection(collection).CountDocuments(context.Background(), m{})
	if err != nil {
		s.t.Fatal(err)
	}
	return int(n)
}

type event struct {
	Action     string  `json:"action"`
	ObjectType string  `json:"objectType"`
	ObjectID   string  `json:"objectId"`
	Actor      ref     `json:"actor"`
	OnBehalfOf *ref    `json:"onBehalfOf"`
	Reason     *string `json:"reason"`
	Automatic  bool    `json:"automatic"`
	Changes    []struct {
		Field string `json:"field"`
		From  any    `json:"from"`
		To    any    `json:"to"`
	} `json:"changes"`
}

// events returns the newest events of a work order.
func (s *shop) events(id string) []event {
	s.t.Helper()
	var out struct {
		Items []event `json:"items"`
	}
	s.status(s.do("GET", "/work-orders/"+id+"/events", s.admin, nil), 200).Decode(s.t, &out)
	return out.Items
}

func named(name string) func(*testutil.Token) {
	return func(tk *testutil.Token) { tk.Name = name }
}
