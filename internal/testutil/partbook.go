package testutil

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// FakePart is a part of the fake partbook. An empty Status is active.
type FakePart struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CategoryID  string `json:"categoryId"`
	Status      string `json:"status"`
}

// Partbook is an in-process partbook that accepts the service tokens of the
// Issuer it trusts. It serves a part and the search of parts.
type Partbook struct {
	URL string

	mu      sync.Mutex
	issuer  *Issuer
	parts   map[string]FakePart
	status  int // every answer, when not 0
	body    string
	delay   time.Duration
	calls   map[string]int
	query   url.Values
	headers http.Header
}

// NewPartbook starts the fake and stops it when the test ends. It refuses every
// token until Trust, as the issuer may need its URL to be made.
func NewPartbook(tb testing.TB) *Partbook {
	tb.Helper()
	p := &Partbook{parts: map[string]FakePart{}, calls: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/parts", p.search)
	mux.HandleFunc("GET /api/v1/parts/{id}", p.get)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.calls[strings.TrimPrefix(r.URL.Path, "/api/v1")]++
		p.query, p.headers = r.URL.Query(), r.Header.Clone()
		status, body, delay, iss := p.status, p.body, p.delay, p.issuer
		p.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case status != 0:
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		case iss == nil || !iss.issued(token):
			partbookError(w, http.StatusUnauthorized, "unauthenticated")
		default:
			mux.ServeHTTP(w, r)
		}
	}))
	p.URL = srv.URL
	tb.Cleanup(srv.Close)
	return p
}

// Trust makes the fake accept the service tokens of iss.
func (p *Partbook) Trust(iss *Issuer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.issuer = iss
}

func partbookError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": "partbook says " + code}})
}

func (p *Partbook) get(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	part, ok := p.parts[r.PathValue("id")]
	p.mu.Unlock()
	if !ok {
		partbookError(w, http.StatusNotFound, "not_found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(part)
}

// search lists the parts by id; the cursor is "after:<id>".
func (p *Partbook) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, ok := strings.CutPrefix(q.Get("cursor"), "after:")
	if q.Has("cursor") && !ok {
		partbookError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	items := []FakePart{}
	var next *string
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(p.parts)) {
		x := p.parts[id]
		if id <= after || q.Get("status") != "all" && x.Status != "active" ||
			q.Get("categoryId") != "" && x.CategoryID != q.Get("categoryId") ||
			!strings.Contains(strings.ToLower(x.Name), strings.ToLower(q.Get("q"))) {
			continue
		}
		if len(items) == limit {
			c := "after:" + items[limit-1].ID
			next = &c
			break
		}
		items = append(items, x)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "nextCursor": next})
}

// Put adds or replaces a part.
func (p *Partbook) Put(part FakePart) {
	if part.Status == "" {
		part.Status = "active"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.parts[part.ID] = part
}

// Answer makes every call answer status with body; 0 restores the parts.
func (p *Partbook) Answer(status int, body string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status, p.body = status, body
}

// Slow makes every answer late.
func (p *Partbook) Slow(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delay = d
}

// Calls counts the requests of a path below the API path, such as "/parts".
func (p *Partbook) Calls(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[path]
}

// TotalCalls counts every request.
func (p *Partbook) TotalCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, c := range p.calls {
		n += c
	}
	return n
}

// Last returns the query and headers of the newest request.
func (p *Partbook) Last() (url.Values, http.Header) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.query, p.headers
}
