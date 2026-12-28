package store_test

import (
	"context"
	"sync/atomic"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/work-orders/internal/store"
	"github.com/team6083/work-orders/internal/testutil"
)

func TestComputeCounts(t *testing.T) {
	t.Parallel()
	// A work order of 10 as it is made, inspected, reworked and finished.
	for _, tc := range []struct {
		produced, passed, rework, scrapped int
		awaiting, remaining                int
	}{
		{0, 0, 0, 0, 0, 10},
		{10, 0, 0, 0, 10, 0},
		{10, 7, 2, 1, 0, 3},
		{13, 7, 2, 1, 3, 0},
		{13, 10, 2, 1, 0, 0},
		{12, 12, 0, 0, 0, 0}, // spares never make remaining negative
	} {
		got := store.ComputeCounts(10, tc.produced, tc.passed, tc.rework, tc.scrapped)
		want := store.Counts{
			Produced: tc.produced, Passed: tc.passed, Rework: tc.rework, Scrapped: tc.scrapped,
			AwaitingInspection: tc.awaiting, Remaining: tc.remaining,
		}
		if got != want {
			t.Errorf("%+v: got %+v", tc, got)
		}
	}
}

func TestStockKey(t *testing.T) {
	t.Parallel()
	for _, spec := range []string{"3mm PC板", "3 mm PC 板", "３mm pc 板", "\t3MM　PC板 "} {
		if got := store.StockKey(nil, spec); got != "text:3mmpc板" {
			t.Errorf("%q: %q", spec, got)
		}
	}
	for _, spec := range []string{"", "  "} {
		if got := store.StockKey(nil, spec); got != "" {
			t.Errorf("%q: %q", spec, got)
		}
	}
	id := "abc"
	if got := store.StockKey(&id, "whatever"); got != "part:abc" {
		t.Errorf("part: %q", got)
	}
}

// A write without a precondition keeps trying well past the attempts of RunTx.
func TestRunTxRetryingOutlastsConflicts(t *testing.T) {
	t.Parallel()
	s := testutil.NewStore(t)
	ctx := context.Background()
	coll := docs(t, s)
	id := store.NewID()
	if _, err := coll.InsertOne(ctx, doc{ID: id, Key: "a"}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	err := s.RunTxRetrying(ctx, func(txCtx context.Context) error {
		if attempts.Add(1) <= store.MaxTxAttempts+2 {
			return forceConflict(t, coll, txCtx, id)
		}
		_, err := coll.UpdateOne(txCtx, bson.M{"_id": id}, bson.M{"$set": bson.M{"name": "done"}})
		return err
	})
	if err != nil || attempts.Load() != store.MaxTxAttempts+3 {
		t.Fatalf("err=%v attempts=%d", err, attempts.Load())
	}
}

func TestReserveNumbers(t *testing.T) {
	t.Parallel()
	s := testutil.NewStore(t)
	ctx := context.Background()
	for _, tc := range []struct {
		n    int
		want int64
	}{{3, 1}, {1, 4}, {2, 5}} {
		got, err := s.ReserveNumbers(ctx, store.CounterWorkOrders, tc.n)
		if err != nil || got != tc.want {
			t.Fatalf("n=%d: %d %v, want %d", tc.n, got, err, tc.want)
		}
	}
	// Creating the indexes again does not restart the numbers.
	if err := s.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReserveNumbers(ctx, store.CounterWorkOrders, 1); err != nil || got != 7 {
		t.Fatalf("%d %v", got, err)
	}
}
