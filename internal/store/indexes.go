package store

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// EnsureIndexes creates every index the service requires, and the counters. It is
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
		{s.Orders(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "no", Value: 1}}, Options: options.Index().SetUnique(true).SetName("no_unique")},
		}},
		{s.WorkOrders(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "no", Value: 1}}, Options: options.Index().SetUnique(true).SetName("no_unique")},
			{Keys: bson.D{{Key: "orderId", Value: 1}}, Options: options.Index().SetName("orderId")},
			{Keys: bson.D{{Key: "workshopId", Value: 1}, {Key: "status", Value: 1}}, Options: options.Index().SetName("workshopId_status")},
			{Keys: bson.D{{Key: "workshopId", Value: 1}, {Key: "processId", Value: 1}}, Options: options.Index().SetName("workshopId_processId")},
			{Keys: bson.D{{Key: "source.projectKey", Value: 1}, {Key: "source.itemId", Value: 1}}, Options: options.Index().SetName("source_project_item")},
			{Keys: bson.D{{Key: "requesterId", Value: 1}}, Options: options.Index().SetName("requesterId")},
			{Keys: bson.D{{Key: "assigneeId", Value: 1}}, Options: options.Index().SetName("assigneeId")},
			{Keys: bson.D{{Key: "dueSort", Value: 1}, {Key: "no", Value: 1}}, Options: options.Index().SetName("dueSort_no")},
			{Keys: bson.D{{Key: "outsourceJobId", Value: 1}}, Options: options.Index().SetName("outsourceJobId")},
			{Keys: bson.D{{Key: "stockKey", Value: 1}}, Options: options.Index().SetName("stockKey")},
		}},
		{s.OutsourceJobs(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "no", Value: 1}}, Options: options.Index().SetUnique(true).SetName("no_unique")},
			{Keys: bson.D{{Key: "workshopId", Value: 1}, {Key: "stage", Value: 1}}, Options: options.Index().SetName("workshopId_stage")},
			{Keys: bson.D{{Key: "expectedSort", Value: 1}, {Key: "no", Value: 1}}, Options: options.Index().SetName("expectedSort_no")},
		}},
		{s.OutsourceJobEvents(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "outsourceJobId", Value: 1}, {Key: "seq", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("outsourceJobId_seq_unique")},
		}},
		{s.WorkOrderEvents(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "workOrderId", Value: 1}, {Key: "seq", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("workOrderId_seq_unique")},
		}},
		{s.Records(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "workOrderId", Value: 1}, {Key: "_id", Value: 1}}, Options: options.Index().SetName("workOrderId_id")},
		}},
		{s.IntakeRequests(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "system", Value: 1}, {Key: "requestId", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("system_requestId_unique")},
		}},
	}
	for _, sp := range specs {
		if _, err := sp.coll.Indexes().CreateMany(ctx, sp.models); err != nil {
			return fmt.Errorf("create indexes on %s: %w", sp.coll.Name(), err)
		}
	}
	// The counters exist before the first transaction uses them: concurrent
	// transactions cannot safely create the same document.
	for _, id := range []string{CounterOrders, CounterWorkOrders, CounterOutsourceJobs} {
		_, err := s.Counters().UpdateOne(ctx, bson.M{"_id": id},
			bson.M{"$setOnInsert": bson.M{"seq": int64(0)}}, options.UpdateOne().SetUpsert(true))
		if err != nil && !IsDuplicateKey(err) {
			return fmt.Errorf("create the counter %s: %w", id, err)
		}
	}
	return nil
}
