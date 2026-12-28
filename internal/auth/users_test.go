package auth_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/auth"
	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// principal is a caller whose token was issued n seconds after t0; n < 0 means
// a token without "iat".
func principal(sub, name string, n int) *auth.Principal {
	p := &auth.Principal{Sub: sub, Name: name, Email: sub + "@example.com", Allowed: true}
	if n >= 0 {
		p.IssuedAt = t0.Add(time.Duration(n) * time.Second)
	}
	return p
}

func touch(t *testing.T, u *auth.Users, p *auth.Principal) {
	t.Helper()
	if err := u.Touch(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

// wantUser checks the stored name and tokenIat (n as in principal).
func wantUser(t *testing.T, u *auth.Users, sub, name string, n int) {
	t.Helper()
	got, err := u.Get(context.Background(), sub)
	if err != nil {
		t.Fatal(err)
	}
	iatOK := got.TokenIat == nil
	if n >= 0 {
		iatOK = got.TokenIat != nil && got.TokenIat.Equal(t0.Add(time.Duration(n)*time.Second))
	}
	if got.Name != name || !iatOK {
		t.Fatalf("%s: name %q tokenIat %v, want %q at %d", sub, got.Name, got.TokenIat, name, n)
	}
}

func TestOlderTokenDoesNotOverwrite(t *testing.T) {
	s := testutil.NewStore(t)
	touch(t, auth.NewUsers(s), principal("s1", "New", 10))
	// Another instance, so no cache is in the way.
	u := auth.NewUsers(s)
	touch(t, u, principal("s1", "Old", 5))
	wantUser(t, u, "s1", "New", 10)
	touch(t, auth.NewUsers(s), principal("s1", "Same age", 10))
	wantUser(t, u, "s1", "New", 10)
	touch(t, auth.NewUsers(s), principal("s1", "Newer", 11))
	wantUser(t, u, "s1", "Newer", 11)
}

func TestSameContentAdvancesTokenIat(t *testing.T) {
	s := testutil.NewStore(t)
	u := auth.NewUsers(s)
	touch(t, u, principal("s1", "A", 10))
	touch(t, u, principal("s1", "A", 30))
	wantUser(t, u, "s1", "A", 30)
	touch(t, auth.NewUsers(s), principal("s1", "Between", 20))
	wantUser(t, u, "s1", "A", 30)
}

func TestCacheSkipsWrites(t *testing.T) {
	s := testutil.NewStore(t)
	u := auth.NewUsers(s)
	touch(t, u, principal("s1", "A", 10))
	if _, err := s.Users().UpdateOne(context.Background(), bson.M{"_id": "s1"},
		bson.M{"$set": bson.M{"name": "tampered", "tokenIat": nil}}); err != nil {
		t.Fatal(err)
	}
	touch(t, u, principal("s1", "A", 10))
	touch(t, u, principal("s1", "A", 9))
	touch(t, u, principal("s1", "A", -1))
	wantUser(t, u, "s1", "tampered", -1)
	// A null tokenIat is replaced by any dated token.
	touch(t, u, principal("s1", "B", 11))
	wantUser(t, u, "s1", "B", 11)
}

func TestNullTokenIatIsReplaced(t *testing.T) {
	s := testutil.NewStore(t)
	u := auth.NewUsers(s)
	for _, d := range []bson.M{
		{"_id": "null", "name": "Imported", "tokenIat": nil},
		{"_id": "absent", "name": "Imported"},
	} {
		if _, err := s.Users().InsertOne(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		sub := d["_id"].(string)
		touch(t, u, principal(sub, "Own", 1))
		wantUser(t, u, sub, "Own", 1)
	}
}

func TestTokenWithoutIatOnlyCreates(t *testing.T) {
	s := testutil.NewStore(t)
	u := auth.NewUsers(s)
	touch(t, u, nil)
	touch(t, u, principal("s1", "First", -1))
	wantUser(t, u, "s1", "First", -1)
	touch(t, auth.NewUsers(s), principal("s1", "Second", -1))
	wantUser(t, u, "s1", "First", -1)
	touch(t, u, principal("s1", "Dated", 1))
	wantUser(t, u, "s1", "Dated", 1)
	touch(t, auth.NewUsers(s), principal("s1", "Undated", -1))
	wantUser(t, u, "s1", "Dated", 1)
	if _, err := u.Get(context.Background(), "nobody"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// Separate Users share no cache, like separate instances of the service.
func TestConcurrentTouchKeepsNewest(t *testing.T) {
	s := testutil.NewStore(t)
	const users, tokens = 20, 16
	var wg sync.WaitGroup
	for i := range users {
		start := make(chan struct{})
		for n := range tokens {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				sub := fmt.Sprintf("s%d", i)
				if err := auth.NewUsers(s).Touch(context.Background(), principal(sub, fmt.Sprintf("v%d", n), n)); err != nil {
					t.Error(err)
				}
			}()
		}
		close(start)
		wg.Wait()
		wantUser(t, auth.NewUsers(s), fmt.Sprintf("s%d", i), fmt.Sprintf("v%d", tokens-1), tokens-1)
	}
}

func TestUsersSearch(t *testing.T) {
	s := testutil.NewStore(t)
	u := auth.NewUsers(s)
	ctx := context.Background()
	add := func(sub, name, email string, profile store.NameProfile) {
		t.Helper()
		p := principal(sub, name, 1)
		p.Email, p.Profile = email, profile
		touch(t, u, p)
	}
	for i := range 25 {
		add(fmt.Sprintf("bulk%02d", i), fmt.Sprintf("Bulk %02d", i), fmt.Sprintf("bulk%02d@example.com", i), nil)
	}
	add("a", "Alice Smith", "asmith@example.com", nil)
	add("b", "bob.o'neil", "BOB@Example.com", nil)
	add("c", "x", "a.b@example.com", nil)
	add("d", "y", "d@example.com", store.NameProfile{"given_name": "怡君", "family_name": "林", "nickname": "Jun"})
	names := func(q string, limit int) []string {
		us, err := u.Search(ctx, q, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range us {
			out = append(out, x.ID)
		}
		return out
	}
	for q, want := range map[string][]string{
		"ali": {"a"}, "BOB@": {"b"}, "smith": nil, "a.b": {"c"}, "jun": {"d"}, "怡": {"d"}, "林怡君": {"d"},
	} {
		if got := names(q, 0); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", q, got, want)
		}
	}
	for limit, want := range map[int]int{0: auth.MaxSearchResults, 3: 3, 500: auth.MaxSearchResults} {
		if got := names("bulk", limit); len(got) != want {
			t.Errorf("limit %d: %d results", limit, len(got))
		}
	}
}

func TestNameProfileFromToken(t *testing.T) {
	s := testutil.NewStore(t)
	iss := testutil.NewIssuer(t)
	a := &auth.Authenticator{
		Verifier: auth.NewVerifier(testutil.Config(t, iss.URL, nil), auth.VerifierOptions{}), Users: auth.NewUsers(s),
	}
	long := strings.Repeat("林", 200)
	start := time.Now().Add(-time.Minute)
	// The steps share one Users, so its cache must not hide any change.
	for i, tc := range []struct {
		step     string
		extra    map[string]any
		wantName string
		want     store.NameProfile
	}{
		{"all claims, nothing else", map[string]any{
			"given_name": "怡君", "family_name": "林", "middle_name": "M", "nickname": "Jun",
			"name_preference": "nickname", "name_order_preference": "family_given", "groups": []string{"/example"}, "locale": "zh",
		}, "Test s1", store.NameProfile{
			"name": "Test s1", "given_name": "怡君", "family_name": "林", "middle_name": "M", "nickname": "Jun",
			"name_preference": "nickname", "name_order_preference": "family_given",
		}},
		{"claims that are gone", map[string]any{"given_name": "怡君", "nickname": "Jun"}, "Test s1",
			store.NameProfile{"name": "Test s1", "given_name": "怡君", "nickname": "Jun"}},
		{"bad claims", map[string]any{"given_name": 5, "family_name": []string{"x"}, "nickname": long + "林", "middle_name": long}, "Test s1",
			store.NameProfile{"name": "Test s1", "middle_name": long}},
		{"name is not a string", map[string]any{"name": 5}, "jun", nil},
		{"name is empty", map[string]any{"name": ""}, "jun", nil},
		{"empty claims", map[string]any{"name": "", "nickname": "", "given_name": "G"}, "jun", store.NameProfile{"given_name": "G"}},
		{"no usable name", map[string]any{"name": 5, "preferred_username": []string{"x"}}, "s1", nil},
	} {
		tk := iss.Token("s1")
		tk.PreferredUsername, tk.Extra = "jun", tc.extra
		tk.IssuedAt = start.Add(time.Duration(i) * time.Second)
		r := httptest.NewRequest("GET", "/x", nil)
		r.Header.Set("Authorization", "Bearer "+iss.Sign(t, tk))
		if _, err := a.Authenticate(r); err != nil {
			t.Fatalf("%s: %v", tc.step, err)
		}
		got, err := a.Users.Get(context.Background(), "s1")
		if err != nil || got.Name != tc.wantName || !maps.Equal(got.Profile, tc.want) {
			t.Fatalf("%s: %v %+v", tc.step, err, got)
		}
	}
}

func TestFailedSnapshotWriteDoesNotFailRequest(t *testing.T) {
	s := testutil.NewStore(t)
	iss := testutil.NewIssuer(t)
	a := &auth.Authenticator{
		Verifier: auth.NewVerifier(testutil.Config(t, iss.URL, nil), auth.VerifierOptions{}), Users: auth.NewUsers(s),
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/x", nil)
	r.Header.Set("Authorization", "Bearer "+iss.Sign(t, iss.Token("s1")))
	if p, err := a.Authenticate(r); err != nil || p.Sub != "s1" {
		t.Fatalf("%v %+v", err, p)
	}
}
