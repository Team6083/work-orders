package store_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
)

func TestMain(m *testing.M) { testutil.TestMain(m) }

type doc struct {
	ID      string `bson:"_id"`
	Key     string `bson:"key"`
	Name    string `bson:"name"`
	Version int64  `bson:"version"`
}

// docs is a scratch collection with a unique index on "key".
func docs(t *testing.T, s *store.Store) *mongo.Collection {
	t.Helper()
	coll := s.DB().Collection("docs")
	_, err := coll.Indexes().CreateOne(context.Background(), mongo.IndexModel{
		Keys: bson.D{{Key: "key", Value: 1}}, Options: options.Index().SetUnique(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	return coll
}

func TestReplicaSetSupportsTransactions(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()
	coll := docs(t, s)

	var hello struct {
		SetName string `bson:"setName"`
		Primary bool   `bson:"isWritablePrimary"`
	}
	if err := s.DB().RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		t.Fatal(err)
	}
	if hello.SetName == "" || !hello.Primary {
		t.Fatalf("not a replica set primary: %+v", hello)
	}

	err := s.RunTx(ctx, func(ctx context.Context) error {
		_, err := coll.InsertOne(ctx, doc{ID: store.NewID(), Key: "a"})
		return err
	})
	if err != nil {
		t.Fatalf("transaction failed: %v", err)
	}
	if n, _ := coll.CountDocuments(ctx, bson.D{}); n != 1 {
		t.Fatalf("committed count = %d", n)
	}

	// An error from the callback rolls everything back and is returned as is.
	boom := errors.New("boom")
	err = s.RunTx(ctx, func(ctx context.Context) error {
		if _, err := coll.InsertOne(ctx, doc{ID: store.NewID(), Key: "b"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if n, _ := coll.CountDocuments(ctx, bson.D{}); n != 1 {
		t.Fatalf("rolled-back insert is visible: %d documents", n)
	}
}

func TestEnsureIndexes(t *testing.T) {
	s := testutil.NewStore(t) // NewStore already called EnsureIndexes
	ctx := context.Background()
	if err := s.EnsureIndexes(ctx); err != nil {
		t.Fatalf("second call must be idempotent: %v", err)
	}
	cur, err := s.Users().Indexes().List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var specs []bson.M
	if err := cur.All(ctx, &specs); err != nil {
		t.Fatal(err)
	}
	for _, sp := range specs {
		if sp["name"] == "searchNames" {
			return
		}
	}
	t.Errorf("users: missing index searchNames: %v", specs)
}

func TestNewIDIsUniqueHex(t *testing.T) {
	a, b := store.NewID(), store.NewID()
	if a == b || len(a) != 24 {
		t.Fatalf("%q %q", a, b)
	}
}

// forceConflict makes fn's transaction hit a write conflict: after the
// transaction has taken its snapshot, a write outside the transaction changes
// the document the transaction then tries to update.
func forceConflict(t *testing.T, coll *mongo.Collection, txCtx context.Context, id string) error {
	t.Helper()
	// Pin the snapshot with a read inside the transaction.
	if err := coll.FindOne(txCtx, bson.D{{Key: "_id", Value: id}}).Err(); err != nil {
		return err
	}
	// Concurrent committed write outside the transaction.
	if _, err := coll.UpdateOne(context.Background(), bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}}}); err != nil {
		t.Fatalf("outside write: %v", err)
	}
	_, err := coll.UpdateOne(txCtx, bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: "tx"}}}})
	return err
}

func TestRunTxRetriesWriteConflict(t *testing.T) {
	s := testutil.NewStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id := store.NewID()
	coll := docs(t, s)
	if _, err := coll.InsertOne(ctx, doc{ID: id, Key: "a", Name: "orig", Version: 1}); err != nil {
		t.Fatal(err)
	}

	t.Run("recovers on second attempt", func(t *testing.T) {
		var attempts atomic.Int32
		err := s.RunTx(ctx, func(txCtx context.Context) error {
			if attempts.Add(1) == 1 {
				return forceConflict(t, coll, txCtx, id)
			}
			_, err := coll.UpdateOne(txCtx, bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: "second"}}}})
			return err
		})
		if err != nil || attempts.Load() != 2 {
			t.Fatalf("err=%v attempts=%d", err, attempts.Load())
		}
		var o doc
		if err := coll.FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&o); err != nil || o.Name != "second" {
			t.Fatalf("%v %+v", err, o)
		}
	})

	t.Run("gives up after 3 attempts with ErrVersionConflict", func(t *testing.T) {
		var attempts atomic.Int32
		err := s.RunTx(ctx, func(txCtx context.Context) error {
			attempts.Add(1)
			return forceConflict(t, coll, txCtx, id)
		})
		if !errors.Is(err, store.ErrVersionConflict) {
			t.Fatalf("err = %v", err)
		}
		if attempts.Load() != store.MaxTxAttempts || store.MaxTxAttempts != 3 {
			t.Fatalf("attempts = %d", attempts.Load())
		}
	})
}

func TestRunTxDoesNotRetryDuplicateKey(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()
	coll := docs(t, s)
	if _, err := coll.InsertOne(ctx, doc{ID: store.NewID(), Key: "dup"}); err != nil {
		t.Fatal(err)
	}
	var attempts int
	err := s.RunTx(ctx, func(ctx context.Context) error {
		attempts++
		_, err := coll.InsertOne(ctx, doc{ID: store.NewID(), Key: "dup"})
		return err
	})
	if !store.IsDuplicateKey(err) || errors.Is(err, store.ErrVersionConflict) || attempts != 1 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
	var we mongo.WriteException
	if !errors.As(err, &we) {
		t.Fatalf("original driver error not preserved: %T", err)
	}
}

func TestEnsureDefaultWorkshop(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()

	all := func() []store.Workshop {
		t.Helper()
		cur, err := s.Workshops().Find(ctx, bson.M{})
		if err != nil {
			t.Fatal(err)
		}
		var out []store.Workshop
		if err := cur.All(ctx, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	errs := make(chan error, 20)
	start := make(chan struct{})
	for range cap(errs) {
		go func() {
			<-start
			errs <- s.EnsureDefaultWorkshop(ctx)
		}()
	}
	close(start)
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	first := all()
	if len(first) != 1 || first[0].Key != "main" || first[0].Name != "Main" || !first[0].IsDefault || first[0].CreatedAt.IsZero() {
		t.Fatalf("%+v", first)
	}

	// An existing default workshop is left as it is.
	if _, err := s.Workshops().UpdateOne(ctx, bson.M{}, bson.M{"$set": bson.M{"name": "Renamed"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureDefaultWorkshop(ctx); err != nil {
		t.Fatal(err)
	}
	if got := all(); len(got) != 1 || got[0].Name != "Renamed" || got[0].ID != first[0].ID {
		t.Fatalf("%+v", got)
	}

	// The index allows one default workshop only.
	_, err := s.Workshops().InsertOne(ctx, store.Workshop{ID: store.NewID(), Key: "other", IsDefault: true})
	if !store.IsDuplicateKey(err) {
		t.Fatalf("second default: %v", err)
	}
	for _, key := range []string{"second", "third"} {
		if _, err := s.Workshops().InsertOne(ctx, store.Workshop{ID: store.NewID(), Key: key}); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
}
