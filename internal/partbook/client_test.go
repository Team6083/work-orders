package partbook_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/team6083/work-orders/internal/partbook"
	"github.com/team6083/work-orders/internal/testutil"
)

type env struct {
	iss *testutil.Issuer
	pb  *testutil.Partbook
	now time.Time
}

func newEnv(t *testing.T) *env {
	iss := testutil.NewIssuer(t)
	pb := testutil.NewPartbook(t)
	pb.Trust(iss)
	pb.Put(testutil.FakePart{ID: "a", Name: "PC sheet", Description: "3 mm", CategoryID: "sheet"})
	pb.Put(testutil.FakePart{ID: "b", Name: "PVC tube", CategoryID: "tube"})
	pb.Put(testutil.FakePart{ID: "c", Name: "Old sheet", CategoryID: "sheet", Status: "inactive"})
	return &env{iss: iss, pb: pb, now: time.Now()}
}

func (e *env) client(mods ...func(*partbook.Options)) *partbook.Client {
	o := partbook.Options{
		BaseURL: e.pb.URL, Issuer: e.iss.URL, ClientID: testutil.ServiceClientID,
		ClientSecret: testutil.ServiceClientSecret, Now: func() time.Time { return e.now },
	}
	for _, m := range mods {
		m(&o)
	}
	return partbook.New(o)
}

// wantKind fails unless err is of the kind, and tells no credential.
func wantKind(t *testing.T, err, kind error) {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("err = %v, want %v", err, kind)
	}
	if s := err.Error(); strings.Contains(s, testutil.ServiceClientSecret) || strings.Contains(s, "service-token") ||
		strings.Contains(s, "typed") {
		t.Fatalf("error leaks: %v", err)
	}
}

func TestParts(t *testing.T) {
	e := newEnv(t)
	long := strings.Repeat("x", 101)
	got, err := e.client().Parts(t.Context(), []string{"a", "c", "a", "gone", "", ".", "..", long})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["a"] != (partbook.Part{ID: "a", Name: "PC sheet", Description: "3 mm", Status: "active"}) ||
		got["c"].Status != "inactive" {
		t.Fatalf("%+v", got)
	}
	if e.pb.Calls("/parts/a") != 1 || e.pb.TotalCalls() != 3 || e.iss.TokenRequests() != 1 {
		t.Fatalf("%d calls, %d tokens", e.pb.TotalCalls(), e.iss.TokenRequests())
	}
}

func TestPartsUsesTheIDPartbookReturns(t *testing.T) {
	e := newEnv(t)
	e.pb.Answer(200, `{"id":"canonical","name":"Bar","status":"active"}`)
	got, err := e.client().Parts(t.Context(), []string{"ALIAS"})
	if err != nil || got["ALIAS"].ID != "canonical" {
		t.Fatalf("%v %+v", err, got)
	}
}

func TestErrors(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	parts := func(c *partbook.Client, kind error) {
		t.Helper()
		_, err := c.Parts(t.Context(), []string{"typed"})
		wantKind(t, err, kind)
	}
	search := func(c *partbook.Client, kind error) {
		t.Helper()
		_, _, err := c.Search(t.Context(), "typed", "", "", 5)
		wantKind(t, err, kind)
	}
	for _, status := range []int{302, 403, 500, 502, 504} {
		e.pb.Answer(status, "typed")
		parts(c, partbook.ErrUnavailable)
		search(c, partbook.ErrUnavailable)
	}
	e.pb.Answer(400, "")
	parts(c, partbook.ErrRejected)
	search(c, partbook.ErrRejected)
	// Only partbook's own answer means that a part is gone.
	e.pb.Answer(404, "not here")
	parts(c, partbook.ErrUnavailable)
	e.pb.Answer(404, `{"error":{"code":"not_found"}}`)
	search(c, partbook.ErrUnavailable)
	for _, body := range []string{`{}`, `<html>`, `{"items":[{}]}`, `{"id":"a","name":"x","status":"gone"}`} {
		e.pb.Answer(200, body)
		parts(c, partbook.ErrUnavailable)
		search(c, partbook.ErrUnavailable)
	}
	e.pb.Answer(0, "")
	parts(e.client(func(o *partbook.Options) { o.BaseURL = "http://127.0.0.1:1" }), partbook.ErrUnavailable)
	parts(e.client(func(o *partbook.Options) { o.ClientSecret = "wrong" }), partbook.ErrUnavailable)
	parts(e.client(func(o *partbook.Options) { o.BaseURL = "" }), partbook.ErrNotConfigured)
	search(nil, partbook.ErrNotConfigured)
}

func TestFailureCancelsTheOtherLookups(t *testing.T) {
	e := newEnv(t)
	e.pb.Answer(500, "")
	ids := make([]string, 100)
	for i := range ids {
		ids[i] = fmt.Sprint("p", i)
	}
	_, err := e.client().Parts(t.Context(), ids)
	wantKind(t, err, partbook.ErrUnavailable)
	// Only the lookups already running were made.
	if n := e.pb.TotalCalls(); n > 10 {
		t.Fatalf("%d calls", n)
	}
}

func TestTimeoutIsForTheWholeCall(t *testing.T) {
	e := newEnv(t)
	c := e.client(func(o *partbook.Options) { o.Timeout = 500 * time.Millisecond })
	// Each step is within the limit, both together are not.
	e.iss.SetTokenDelay(300 * time.Millisecond)
	e.pb.Slow(300 * time.Millisecond)
	_, err := c.Parts(t.Context(), []string{"a"})
	wantKind(t, err, partbook.ErrTimeout)

	// The token is cached now.
	e.pb.Slow(2 * time.Second)
	_, _, err = c.Search(t.Context(), "typed", "", "", 5)
	wantKind(t, err, partbook.ErrTimeout)
}

func TestSilentTokenEndpointIsATimeout(t *testing.T) {
	e := newEnv(t)
	e.iss.SetTokenDelay(2 * time.Second)
	_, err := e.client(func(o *partbook.Options) { o.Timeout = 300 * time.Millisecond }).Parts(t.Context(), []string{"a"})
	wantKind(t, err, partbook.ErrTimeout)
}

func TestCallerGoingAwayIsNoTimeout(t *testing.T) {
	e := newEnv(t)
	e.pb.Slow(2 * time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := e.client().Parts(ctx, []string{"a"})
	wantKind(t, err, partbook.ErrUnavailable)
	if errors.Is(err, partbook.ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
}

func TestToken(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	call := func(tokens int64) {
		t.Helper()
		if _, err := c.Parts(t.Context(), []string{"a"}); err != nil {
			t.Fatal(err)
		}
		if got := e.iss.TokenRequests(); got != tokens {
			t.Fatalf("%d token requests, want %d", got, tokens)
		}
	}
	if e.iss.TokenRequests() != 0 || e.iss.DiscoveryFetches() != 0 {
		t.Fatal("network used before the first call")
	}
	call(1)
	call(1)
	// Replaced 30 seconds before it expires.
	start := e.now
	e.now = start.Add(4*time.Minute + 29*time.Second)
	call(1)
	e.now = start.Add(4*time.Minute + 31*time.Second)
	call(2)

	// A 401 drops the token; the call is not retried.
	e.pb.Answer(401, "")
	calls := e.pb.TotalCalls()
	_, err := c.Parts(t.Context(), []string{"a"})
	wantKind(t, err, partbook.ErrUnavailable)
	if got := e.pb.TotalCalls(); got != calls+1 {
		t.Fatalf("%d calls", got-calls)
	}
	e.pb.Answer(0, "")
	call(3)
}

func TestConcurrentCallsShareOneToken(t *testing.T) {
	e := newEnv(t)
	e.iss.SetTokenDelay(100 * time.Millisecond)
	c := e.client()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := c.Parts(context.Background(), []string{"a", "b"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := e.iss.TokenRequests(); got != 1 {
		t.Fatalf("%d token requests", got)
	}
}

func TestSearch(t *testing.T) {
	e := newEnv(t)
	c := e.client(func(o *partbook.Options) { o.BaseURL += "/" })
	items, next, err := c.Search(t.Context(), "", "", "", 1)
	if err != nil || len(items) != 1 || items[0].ID != "a" || next == "" {
		t.Fatalf("%v %+v %q", err, items, next)
	}
	items, next, err = c.Search(t.Context(), "", "", next, 1)
	if err != nil || len(items) != 1 || items[0].ID != "b" || next != "" {
		t.Fatalf("%v %+v %q", err, items, next)
	}
	items, _, err = c.Search(t.Context(), "sheet", "sheet", "", 5)
	if err != nil || len(items) != 1 || items[0].ID != "a" {
		t.Fatalf("%v %+v", err, items)
	}
	q, _ := e.pb.Last()
	if q.Get("status") != "active" || q.Get("q") != "sheet" || q.Get("categoryId") != "sheet" || q.Get("limit") != "5" || q.Has("cursor") {
		t.Fatalf("query %v", q)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	e := newEnv(t)
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect followed") }))
	t.Cleanup(other.Close)
	moved := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	t.Cleanup(moved.Close)
	_, err := e.client(func(o *partbook.Options) { o.BaseURL = moved.URL }).Parts(t.Context(), []string{"a"})
	wantKind(t, err, partbook.ErrUnavailable)
}
