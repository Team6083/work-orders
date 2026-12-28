package store

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// EnsureDefaultWorkshop creates the workshop "main" when there is no default
// workshop. It never changes an existing one, and is safe to repeat and to run
// from several instances at once: the unique indexes let only one insert win.
// Call it after EnsureIndexes.
func (s *Store) EnsureDefaultWorkshop(ctx context.Context) error {
	err := s.Workshops().FindOne(ctx, bson.M{"isDefault": true}).Err()
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	_, err = s.Workshops().InsertOne(ctx, Workshop{
		ID: NewID(), Key: "main", Name: "Main", IsDefault: true,
		CreatedAt: time.Now().UTC().Truncate(time.Millisecond),
	})
	if !IsDuplicateKey(err) {
		return err
	}
	// Another instance was first. Should the key be taken by a workshop that
	// is not the default, this finds nothing and startup fails.
	return s.Workshops().FindOne(ctx, bson.M{"isDefault": true}).Err()
}
