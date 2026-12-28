package store

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// EnsureIndexes creates every index the service requires. It is
// idempotent and safe to call on every start.
func (s *Store) EnsureIndexes(ctx context.Context) error {
	specs := []struct {
		coll   *mongo.Collection
		models []mongo.IndexModel
	}{
		{s.Workshops(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "key", Value: 1}}, Options: options.Index().SetUnique(true).SetName("key_unique")},
			// At most one workshop is the default one.
			{Keys: bson.D{{Key: "isDefault", Value: 1}}, Options: options.Index().SetUnique(true).SetName("isDefault_unique").
				SetPartialFilterExpression(bson.D{{Key: "isDefault", Value: true}})},
		}},
		{s.Processes(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "workshopId", Value: 1}, {Key: "nameLower", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("workshopId_nameLower_unique")},
		}},
		{s.Bindings(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "scopeType", Value: 1}, {Key: "scopeId", Value: 1}, {Key: "subjectType", Value: 1}, {Key: "subject", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("scope_subject_unique")},
			{Keys: bson.D{{Key: "subjectType", Value: 1}, {Key: "subject", Value: 1}}, Options: options.Index().SetName("subject")},
		}},
		{s.Users(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "searchNames", Value: 1}}, Options: options.Index().SetName("searchNames")},
		}},
	}
	for _, sp := range specs {
		if _, err := sp.coll.Indexes().CreateMany(ctx, sp.models); err != nil {
			return fmt.Errorf("create indexes on %s: %w", sp.coll.Name(), err)
		}
	}
	return nil
}
