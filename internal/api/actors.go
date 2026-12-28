package api

import (
	"context"
	"log/slog"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/store"
)

// actorView is a person in a response. Documents hold only the sub; the name
// and profile come from the user snapshot at response time.
type actorView struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Profile store.NameProfile `json:"profile,omitempty"`
}

// knownUsers are user snapshots by sub. Users that are not stored are missing.
type knownUsers map[string]store.User

// actor describes the person id; without a snapshot the name is the id.
func (us knownUsers) actor(id string) actorView {
	u := us[id]
	if u.Name == "" {
		u.Name = id
	}
	return actorView{ID: id, Name: u.Name, Profile: u.Profile}
}

// usersByID reads the snapshots of ids with a single query; call it once per
// response. A failure is only logged and gives no users, because the caller
// may already have committed a write.
func (a *App) usersByID(ctx context.Context, ids ...string) knownUsers {
	seen := map[string]bool{"": true}
	in := bson.A{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			in = append(in, id)
		}
	}
	if len(in) == 0 {
		return nil
	}
	var us []store.User
	cur, err := a.Store.Users().Find(ctx, bson.M{"_id": bson.M{"$in": in}},
		options.Find().SetProjection(bson.M{"name": 1, "profile": 1}))
	if err == nil {
		err = cur.All(ctx, &us)
	}
	if err != nil {
		a.Logger.WarnContext(ctx, "reading user snapshots failed", slog.String("error", err.Error()))
		return nil
	}
	out := make(knownUsers, len(us))
	for _, u := range us {
		out[u.ID] = u
	}
	return out
}
