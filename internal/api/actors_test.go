package api

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
)

func TestActorsFromSnapshots(t *testing.T) {
	s := testutil.NewStore(t)
	var logs bytes.Buffer
	a := newApp(Deps{Store: s, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	ctx := context.Background()
	profile := store.NameProfile{"nickname": "Al"}
	for _, u := range []store.User{{ID: "a", Name: "Alice", Profile: profile}, {ID: "b", Name: "Bob"}} {
		if _, err := s.Users().InsertOne(ctx, u); err != nil {
			t.Fatal(err)
		}
	}

	us := a.usersByID(ctx, "a", "b", "a", "", "gone")
	for id, want := range map[string]actorView{
		"a":    {ID: "a", Name: "Alice", Profile: profile},
		"b":    {ID: "b", Name: "Bob"},
		"gone": {ID: "gone", Name: "gone"},
	} {
		if got := us.actor(id); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", id, got, want)
		}
	}
	if logs.Len() != 0 {
		t.Fatalf("logs: %s", logs.String())
	}

	// A failed read is logged and treated as no snapshot.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got := a.usersByID(canceled, "a").actor("a"); got.Name != "a" || got.Profile != nil {
		t.Errorf("failed read: %+v", got)
	}
	if !strings.Contains(logs.String(), "reading user snapshots failed") {
		t.Errorf("failure not logged: %s", logs.String())
	}
}
