// Package partbook reads parts from the partbook service with this service's
// own service account. It only ever reads, and retries nothing.
//
// A failure is told apart with errors.Is: ErrTimeout (partbook or the identity
// provider did not answer in time), ErrRejected (partbook says the request this
// service sent is wrong) and ErrUnavailable (everything else, including a
// client that is not configured).
//
// Calls carry the X-Request-ID of the incoming request found in their context.
package partbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/team6083/work-orders/internal/httpx"
)

var (
	// ErrUnavailable: partbook cannot be used.
	ErrUnavailable = errors.New("partbook unavailable")
	// ErrTimeout: partbook or a token took longer than the configured limit.
	ErrTimeout = errors.New("partbook timeout")
	// ErrRejected: partbook answered 400, so this service sent a bad request.
	ErrRejected = errors.New("partbook rejected the request")
	// ErrNotConfigured is the ErrUnavailable of a client without a base URL.
	ErrNotConfigured = fmt.Errorf("%w: not configured", ErrUnavailable)

	// errNotFound: partbook answered 404 not_found.
	errNotFound = errors.New("partbook part not found")
)

const (
	// DefaultTimeout is used when Options.Timeout is zero.
	DefaultTimeout = 5 * time.Second
	// StatusActive is the status of a part that may be chosen.
	StatusActive   = "active"
	statusInactive = "inactive"
	// apiPath is where partbook's API is below its root.
	apiPath = "/api/v1"
	// maxBody bounds a partbook answer; part pages carry every parameter.
	maxBody = 8 << 20
	// lookups is how many parts are read at once.
	lookups = 10
	// maxID is the longest id that is asked for.
	maxID = 100
)

// Options configure a Client.
type Options struct {
	// BaseURL is the root URL of the partbook service, without the API path.
	// Empty makes every call fail with ErrNotConfigured.
	BaseURL string
	// Issuer is the OIDC issuer whose token endpoint issues the service
	// account's tokens.
	Issuer       string
	ClientID     string
	ClientSecret string
	// Timeout limits everything one call of Parts or Search needs, the token
	// included.
	Timeout time.Duration
	// Now overrides the clock that expires tokens (tests).
	Now func() time.Time
}

// Client talks to partbook. It performs no network I/O until first used. A nil
// Client is one that is not configured.
type Client struct {
	base    string
	timeout time.Duration
	http    *http.Client
	tokens  *tokenSource
}

// New builds a client.
func New(o Options) *Client {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	// A redirect could resend the client secret or the token elsewhere.
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{
		base: strings.TrimRight(o.BaseURL, "/"), timeout: o.Timeout, http: hc,
		tokens: &tokenSource{
			issuer: o.Issuer, clientID: o.ClientID, secret: o.ClientSecret,
			timeout: o.Timeout, http: hc, now: o.Now,
		},
	}
}

// Configured reports whether a base URL is set.
func (c *Client) Configured() bool { return c != nil && c.base != "" }

// Part is what this service reads of a partbook part.
type Part struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
}

// valid reports whether an answer is really a part.
func (p *Part) valid() bool {
	return p.ID != "" && p.Name != "" && (p.Status == StatusActive || p.Status == statusInactive)
}

// Parts reads the parts with the given ids, at once. The result is keyed by
// the id asked for; a part that does not exist is missing from it. One failure
// fails the whole call.
func (c *Client) Parts(ctx context.Context, ids []string) (map[string]Part, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	deadline, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	// run is cancelled by the first failure, to give up on the others.
	run, stop := context.WithCancel(deadline)
	defer stop()

	var (
		mu     sync.Mutex
		wg     sync.WaitGroup
		failed error
	)
	out := map[string]Part{}
	asked := map[string]bool{}
	slots := make(chan struct{}, lookups)
	for _, id := range ids {
		// Such an id cannot be a path segment, so no part has it.
		if asked[id] || id == "" || id == "." || id == ".." || utf8.RuneCountInString(id) > maxID {
			continue
		}
		asked[id] = true
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			var p Part
			err := c.get(run, "/parts/"+url.PathEscape(id), &p)
			if err == nil && !p.valid() {
				err = fmt.Errorf("%w: not a part", ErrUnavailable)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, errNotFound):
			case err == nil:
				out[id] = p
			case failed == nil:
				failed = classify(ctx, deadline, err)
				stop()
			}
		})
	}
	wg.Wait()
	if failed != nil {
		return nil, failed
	}
	return out, nil
}

// Search returns one page of the active parts that match query, in partbook's
// order, and the cursor of the next page, empty on the last one. An empty
// query or categoryID does not filter.
func (c *Client) Search(ctx context.Context, query, categoryID, cursor string, limit int) ([]Part, string, error) {
	if !c.Configured() {
		return nil, "", ErrNotConfigured
	}
	deadline, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	q := url.Values{"status": {StatusActive}, "limit": {strconv.Itoa(limit)}}
	for name, v := range map[string]string{"q": query, "categoryId": categoryID, "cursor": cursor} {
		if v != "" {
			q.Set(name, v)
		}
	}
	var page struct {
		Items      []Part  `json:"items"`
		NextCursor *string `json:"nextCursor"`
	}
	err := c.get(deadline, "/parts?"+q.Encode(), &page)
	// A list is never not_found when the base URL is right.
	bad := errors.Is(err, errNotFound)
	if err == nil {
		bad = page.Items == nil
		for i := range page.Items {
			bad = bad || !page.Items[i].valid()
		}
	}
	switch {
	case bad:
		return nil, "", fmt.Errorf("%w: GET %s/parts: not a list of parts", ErrUnavailable, apiPath)
	case err != nil:
		return nil, "", classify(ctx, deadline, err)
	}
	next := ""
	if page.NextCursor != nil {
		next = *page.NextCursor
	}
	return page.Items, next, nil
}

// classify names the kind of a failure. It is a timeout when the time for the
// call ran out, and not when the caller went away.
func classify(caller, deadline context.Context, err error) error {
	switch {
	case errors.Is(err, ErrRejected), errors.Is(err, ErrTimeout):
		return err
	case caller.Err() == nil && errors.Is(deadline.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	case errors.Is(err, ErrUnavailable):
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnavailable, err)
}

// get reads the API resource path into dst.
func (c *Client) get(ctx context.Context, path string, dst any) error {
	// Ask for nothing more once the call has failed or run out of time.
	if err := ctx.Err(); err != nil {
		return err
	}
	token, err := c.tokens.token(ctx)
	if err != nil {
		return err
	}
	// Errors name neither the id nor the query, which hold what the user
	// typed, so that it does not reach the logs.
	logPath := apiPath + "/parts"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+apiPath+path, nil)
	if err != nil {
		return fmt.Errorf("GET %s: invalid request URL", logPath)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	setRequestID(req)
	resp, err := c.http.Do(req)
	if err != nil {
		// A *url.Error repeats the full URL.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return fmt.Errorf("GET %s: %w", logPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(dst); err != nil {
			return fmt.Errorf("GET %s: %w", logPath, err)
		}
		return nil
	case http.StatusBadRequest:
		return fmt.Errorf("%w: GET %s: status 400", ErrRejected, logPath)
	case http.StatusNotFound:
		// Only partbook's own error envelope means the part is gone; a bare
		// 404 from a proxy or a wrong base URL must not.
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body) == nil && body.Error.Code == "not_found" {
			return errNotFound
		}
	case http.StatusUnauthorized:
		c.tokens.forget(token)
	}
	return fmt.Errorf("GET %s: status %d", logPath, resp.StatusCode)
}

// setRequestID forwards the id of the request being served, if there is one.
func setRequestID(req *http.Request) {
	if id := httpx.RequestID(req.Context()); id != "" {
		req.Header.Set("X-Request-ID", id)
	}
}
