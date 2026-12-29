package store

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Stages of an outsource job, in the order a job goes through them. Cancelled
// is outside of that order.
const (
	StageDraft        = "draft"
	StageDesignSent   = "design_sent"
	StageQuoted       = "quoted"
	StageConfirmed    = "confirmed"
	StageMaterialSent = "material_sent"
	StageMaking       = "making"
	StageReady        = "ready"
	StageReceived     = "received"
	StageClosed       = "closed"
	StageCancelled    = "cancelled"
)

// Stages lists every stage of an outsource job.
func Stages() []string {
	return []string{
		StageDraft, StageDesignSent, StageQuoted, StageConfirmed, StageMaterialSent,
		StageMaking, StageReady, StageReceived, StageClosed, StageCancelled,
	}
}

// Vendor is who makes the parts of an outsource job.
type Vendor struct {
	Name    string `bson:"name"`
	Contact string `bson:"contact"`
}

// StageTimes tell when a job reached its stages; skipped stages, and those
// after the current one, are nil.
type StageTimes struct {
	DesignSentAt   *time.Time `bson:"designSentAt"`
	QuotedAt       *time.Time `bson:"quotedAt"`
	ConfirmedAt    *time.Time `bson:"confirmedAt"`
	MaterialSentAt *time.Time `bson:"materialSentAt"`
	StartedAt      *time.Time `bson:"startedAt"`
	ReadyAt        *time.Time `bson:"readyAt"`
	ReceivedAt     *time.Time `bson:"receivedAt"`
}

// OutsourceJob is a batch of work orders made by one vendor. The work orders
// point to the job. Version starts at 1 and increases by one on every change of
// the job itself, which includes adding and removing work orders.
type OutsourceJob struct {
	ID         string `bson:"_id"`
	WorkshopID string `bson:"workshopId"`
	No         int64  `bson:"no"`
	Vendor     Vendor `bson:"vendor"`
	Stage      string `bson:"stage"`
	// ExpectedAt is YYYY-MM-DD. ExpectedSort is its DueSort and must be kept in
	// step with it.
	ExpectedAt   *string    `bson:"expectedAt"`
	ExpectedSort string     `bson:"expectedSort"`
	StageTimes   StageTimes `bson:"stageTimes"`
	AssigneeID   *string    `bson:"assigneeId"`
	Note         string     `bson:"note"`
	Version      int64      `bson:"version"`
	// EventSeq is the Seq of the newest event of this job.
	EventSeq int64 `bson:"eventSeq"`
	// Locks counts the transactions that took the job, see LockOutsourceJob.
	Locks       int64     `bson:"locks"`
	CreatedByID string    `bson:"createdById"`
	CreatedAt   time.Time `bson:"createdAt"`
	UpdatedAt   time.Time `bson:"updatedAt"`
}

// ObjectOutsourceJob is the object type of the events of an outsource job.
const ObjectOutsourceJob = "outsource_job"

// Event actions of outsource jobs, next to ActionCreate, ActionUpdate and
// ActionCancel. ActionConfirm and ActionRevert are the stage changes that start
// the work orders and take them back; work orders use ActionRevert too.
const (
	ActionSetStage         = "set_stage"
	ActionConfirm          = "confirm"
	ActionRevert           = "revert"
	ActionUpdateWorkOrders = "update_work_orders"
)

// OutsourceJobEvent is one entry of the history of an outsource job. Events are
// only ever added.
type OutsourceJobEvent struct {
	ID             string `bson:"_id"`
	OutsourceJobID string `bson:"outsourceJobId"`
	// Seq increases by one with every event of the job.
	Seq        int64     `bson:"seq"`
	Actor      string    `bson:"actor"`
	Action     string    `bson:"action"`
	ObjectType string    `bson:"objectType"`
	ObjectID   string    `bson:"objectId"`
	At         time.Time `bson:"at"`
	Changes    []Change  `bson:"changes"`
	Reason     *string   `bson:"reason"`
	Automatic  bool      `bson:"automatic"`
}

// LockOutsourceJob reads a job and claims it for the transaction of ctx: of two
// transactions that lock the same job at once, one fails with a transient error
// and runs again. The stage of a job depends on all of its work orders, so a
// transaction that changes which work orders a job has, or the status or counts
// of one of them, must lock the job before it reads the work orders. Otherwise
// two such changes could each miss the other. The version stays the same.
func (s *Store) LockOutsourceJob(ctx context.Context, id string) (OutsourceJob, error) {
	var job OutsourceJob
	err := s.OutsourceJobs().FindOneAndUpdate(ctx, bson.M{"_id": id}, bson.M{"$inc": bson.M{"locks": 1}},
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&job)
	return job, err
}

// SaveOutsourceJob is SaveWorkOrder for an outsource job: it writes j, whose
// Version and EventSeq are as read, with the events that describe the change.
// It also fills the object of the events.
func (s *Store) SaveOutsourceJob(ctx context.Context, j OutsourceJob, events ...OutsourceJobEvent) (OutsourceJob, error) {
	read := j.Version
	j.Version++
	docs := j.numberEvents(events)
	res, err := s.OutsourceJobs().ReplaceOne(ctx, bson.M{"_id": j.ID, "version": read}, j)
	if err != nil {
		return OutsourceJob{}, err
	}
	if res.MatchedCount == 0 {
		return OutsourceJob{}, ErrVersionConflict
	}
	return j, s.insertJobEvents(ctx, docs)
}

// InsertOutsourceJob stores a new job, as version 1, with its first events.
func (s *Store) InsertOutsourceJob(ctx context.Context, j OutsourceJob, events ...OutsourceJobEvent) (OutsourceJob, error) {
	j.Version = 1
	docs := j.numberEvents(events)
	if _, err := s.OutsourceJobs().InsertOne(ctx, j); err != nil {
		return OutsourceJob{}, err
	}
	return j, s.insertJobEvents(ctx, docs)
}

// numberEvents completes copies of events and advances EventSeq.
func (j *OutsourceJob) numberEvents(events []OutsourceJobEvent) []OutsourceJobEvent {
	docs := make([]OutsourceJobEvent, len(events))
	for i, e := range events {
		j.EventSeq++
		e.ID, e.OutsourceJobID, e.Seq, e.At = NewID(), j.ID, j.EventSeq, j.UpdatedAt
		e.ObjectType, e.ObjectID = ObjectOutsourceJob, j.ID
		if e.Changes == nil {
			e.Changes = []Change{}
		}
		docs[i] = e
	}
	return docs
}

func (s *Store) insertJobEvents(ctx context.Context, docs []OutsourceJobEvent) error {
	if len(docs) == 0 {
		return nil
	}
	_, err := s.OutsourceJobEvents().InsertMany(ctx, docs)
	return err
}
