package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

// ErrVersionConflict is returned by RunTx when the transaction kept hitting
// write conflicts. Callers map it to 412 version_conflict.
var ErrVersionConflict = errors.New("store: version conflict")

// ErrBusy is returned by RunTxRetrying when concurrent writes kept it from
// finishing. Callers map it to 503 upstream_unavailable.
var ErrBusy = errors.New("store: too many concurrent writes")

const (
	retryFor        = 10 * time.Second
	retryBackoff    = 5 * time.Millisecond
	retryMaxBackoff = 200 * time.Millisecond
)

// MaxTxAttempts is the total number of times RunTx runs the callback
// (the first try included).
const MaxTxAttempts = 3

const (
	labelTransient     = "TransientTransactionError"
	labelUnknownCommit = "UnknownTransactionCommitResult"
	codeWriteConflict  = 112
)

// RunTx runs fn inside a transaction. If the transaction fails with a
// transient error (a write conflict, or any error labelled
// TransientTransactionError), the WHOLE callback runs again in a new
// transaction, so it must re-read everything it depends on. After
// MaxTxAttempts attempts RunTx returns an error wrapping ErrVersionConflict.
// Any other error from fn (including duplicate-key errors, see IsDuplicateKey)
// aborts the transaction and is returned unchanged without a retry.
func (s *Store) RunTx(ctx context.Context, fn func(ctx context.Context) error) error {
	var last error
	for attempt := 1; attempt <= MaxTxAttempts; attempt++ {
		err := s.runOnce(ctx, fn)
		if err == nil {
			return nil
		}
		if !isTransient(err) || ctx.Err() != nil {
			return err
		}
		last = err
	}
	return fmt.Errorf("%w (after %d attempts): %w", ErrVersionConflict, MaxTxAttempts, last)
}

// RunTxRetrying is RunTx for writes without a precondition of the caller, such
// as creating documents: losing to a concurrent write is no reason to fail, so
// the callback runs again, after a jittered backoff, for up to about ten
// seconds. Then it returns an error wrapping ErrBusy.
func (s *Store) RunTxRetrying(ctx context.Context, fn func(ctx context.Context) error) error {
	deadline := time.Now().Add(retryFor)
	for backoff := retryBackoff; ; backoff = min(2*backoff, retryMaxBackoff) {
		err := s.runOnce(ctx, fn)
		if err == nil || !isTransient(err) || ctx.Err() != nil {
			return err
		}
		wait := backoff/2 + rand.N(backoff/2+1)
		if time.Now().Add(wait).After(deadline) {
			return fmt.Errorf("%w: %w", ErrBusy, err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

func (s *Store) runOnce(ctx context.Context, fn func(ctx context.Context) error) error {
	sess, err := s.client.StartSession()
	if err != nil {
		return err
	}
	defer sess.EndSession(ctx)

	return mongo.WithSession(ctx, sess, func(sc context.Context) error {
		if err := sess.StartTransaction(); err != nil {
			return err
		}
		if err := fn(sc); err != nil {
			_ = sess.AbortTransaction(context.WithoutCancel(ctx))
			return err
		}
		// A commit whose outcome is unknown is retried as a commit; re-running
		// the callback could apply its effects twice.
		var err error
		for i := 0; i < MaxTxAttempts; i++ {
			if err = sess.CommitTransaction(sc); err == nil || !hasLabel(err, labelUnknownCommit) {
				break
			}
		}
		return err
	})
}

func hasLabel(err error, label string) bool {
	var le mongo.LabeledError
	return errors.As(err, &le) && le.HasErrorLabel(label)
}

func isTransient(err error) bool {
	if hasLabel(err, labelTransient) {
		return true
	}
	var ce mongo.CommandError
	if errors.As(err, &ce) && ce.Code == codeWriteConflict {
		return true
	}
	var we mongo.WriteException
	if errors.As(err, &we) {
		for _, e := range we.WriteErrors {
			if e.Code == codeWriteConflict {
				return true
			}
		}
	}
	return false
}

// IsDuplicateKey reports whether err is a unique-index violation.
func IsDuplicateKey(err error) bool { return mongo.IsDuplicateKeyError(err) }
