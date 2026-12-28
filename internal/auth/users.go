package auth

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/store"
)

// ErrUserNotFound is returned by Users.Get for an unknown sub.
var ErrUserNotFound = errors.New("auth: user not found")

// MaxSearchResults is the cap of Users.Search.
const MaxSearchResults = 20

const (
	touchCacheSize = 10000

	maxNameClaim = 200 // characters
)

// nameClaims are the claims kept as the name profile of a user.
var nameClaims = []string{
	"name", "given_name", "family_name", "middle_name", "nickname", "name_preference", "name_order_preference",
}

// IsNameClaim reports whether claim is part of a name profile, and MaxNameClaim
// is how long its value may be.
func IsNameClaim(claim string) bool { return slices.Contains(nameClaims, claim) }

// MaxNameClaim is the longest name claim kept, in characters.
const MaxNameClaim = maxNameClaim

// nameProfile picks the name claims out of a token. A claim that is not a
// string, is empty or is too long is left out. The result is nil if none remains.
func nameProfile(claims map[string]any) store.NameProfile {
	var out store.NameProfile
	for _, c := range nameClaims {
		s, ok := claims[c].(string)
		if !ok || s == "" || utf8.RuneCountInString(s) > maxNameClaim {
			continue
		}
		if out == nil {
			out = store.NameProfile{}
		}
		out[c] = s
	}
	return out
}

// searchNames returns what a search for the user matches the start of.
func searchNames(email, name string, profile store.NameProfile) []string {
	given, family := profile["given_name"], profile["family_name"]
	out := []string{}
	for _, s := range []string{email, name, profile["nickname"], given, family, family + given} {
		if s = strings.ToLower(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// Users maintains the users collection, a snapshot of each person as of the
// newest token seen. The in-memory cache only avoids redundant writes; the
// collection is the source of truth.
type Users struct {
	coll *mongo.Collection

	mu sync.Mutex
	// cache maps a sub to the newest "iat" known to be covered by the stored
	// snapshot.
	cache map[string]time.Time
}

// NewUsers returns the snapshot store backed by s.
func NewUsers(s *store.Store) *Users {
	return &Users{coll: s.Users(), cache: map[string]time.Time{}}
}

// Touch records p as a snapshot. An existing one is replaced only by a token
// issued after the one it came from, so requests arriving out of order, also at
// other instances, cannot bring old data back. A token without "iat" only
// creates a missing snapshot.
func (u *Users) Touch(ctx context.Context, p *Principal) error {
	if p == nil {
		return nil
	}
	u.mu.Lock()
	seen, ok := u.cache[p.Sub]
	u.mu.Unlock()
	if ok && !seen.Before(p.IssuedAt) {
		return nil
	}

	var err error
	if p.IssuedAt.IsZero() {
		err = u.insertMissing(ctx, p)
	} else {
		err = u.replaceOlder(ctx, p)
	}
	if err != nil {
		return err
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.cache) >= touchCacheSize {
		u.cache = map[string]time.Time{}
	}
	if cur, ok := u.cache[p.Sub]; !ok || cur.Before(p.IssuedAt) {
		u.cache[p.Sub] = p.IssuedAt
	}
	return nil
}

func snapshot(p *Principal) store.User {
	out := store.User{
		ID: p.Sub, Email: p.Email, Name: p.Name, Profile: p.Profile,
		SearchNames: searchNames(p.Email, p.Name, p.Profile),
	}
	if !p.IssuedAt.IsZero() {
		iat := p.IssuedAt.UTC()
		out.TokenIat = &iat
	}
	return out
}

func (u *Users) insertMissing(ctx context.Context, p *Principal) error {
	_, err := u.coll.InsertOne(ctx, snapshot(p))
	if store.IsDuplicateKey(err) {
		return nil
	}
	return err
}

// replaceOlder writes the snapshot of p, which has an "iat", unless the stored
// one is as new. The condition is part of the write, so it is atomic.
func (u *Users) replaceOlder(ctx context.Context, p *Principal) error {
	s := snapshot(p)
	// $not also matches a tokenIat that is null or missing.
	filter := bson.M{"_id": p.Sub, "tokenIat": bson.M{"$not": bson.M{"$gte": *s.TokenIat}}}
	// The profile is replaced as a whole, so claims that are gone disappear.
	update := bson.M{"$set": bson.M{
		"email": s.Email, "name": s.Name, "profile": s.Profile, "tokenIat": s.TokenIat, "searchNames": s.SearchNames,
	}}
	_, err := u.coll.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	if !store.IsDuplicateKey(err) {
		return err
	}
	// The snapshot exists and did not match: it is as new as this token, or a
	// concurrent request has just inserted it, possibly from an older one.
	_, err = u.coll.UpdateOne(ctx, filter, update)
	return err
}

// AddMissing records a person another system told about, unless there is a
// snapshot already. The snapshot has no "iat", so the person's own token
// replaces it.
func (u *Users) AddMissing(ctx context.Context, sub, name string, profile store.NameProfile) error {
	return u.insertMissing(ctx, &Principal{Sub: sub, Name: name, Profile: profile})
}

// Get returns the user with the given sub, or ErrUserNotFound.
func (u *Users) Get(ctx context.Context, sub string) (*store.User, error) {
	var out store.User
	err := u.coll.FindOne(ctx, bson.M{"_id": sub}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Search returns users with a search name (see searchNames) that starts with query, ignoring case,
// ordered by name then email. limit is clamped to 1..MaxSearchResults (0 means
// the maximum). An empty query matches everyone.
func (u *Users) Search(ctx context.Context, query string, limit int) ([]store.User, error) {
	if limit <= 0 || limit > MaxSearchResults {
		limit = MaxSearchResults
	}
	filter := bson.M{}
	if query != "" {
		// Both sides are lowercase: only a case-sensitive prefix can use the index.
		filter["searchNames"] = bson.Regex{Pattern: "^" + regexp.QuoteMeta(strings.ToLower(query))}
	}
	cur, err := u.coll.Find(ctx, filter, options.Find().
		SetSort(bson.D{{Key: "name", Value: 1}, {Key: "email", Value: 1}, {Key: "_id", Value: 1}}).
		SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	var out []store.User
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}
