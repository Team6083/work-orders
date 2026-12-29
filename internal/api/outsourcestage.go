package api

import (
	"context"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/work-orders/internal/store"
)

// stageRank orders the stages; cancelled comes last.
func stageRank(stage string) int { return slices.Index(store.Stages(), stage) }

// isConfirmed reports whether the vendor has been told to make the job, so that
// its work orders have started.
func isConfirmed(stage string) bool {
	return stageRank(stage) >= stageRank(store.StageConfirmed) && stage != store.StageCancelled
}

// isJobOver reports whether nothing about the job can be changed any more.
func isJobOver(stage string) bool {
	return stage == store.StageClosed || stage == store.StageCancelled
}

// moveStage puts the job in another stage at the time t. A stage reached for
// the first time, or again after going back before it, gets the time t; going
// back to a stage keeps its time and clears those of the later ones.
func moveStage(job *store.OutsourceJob, to string, t time.Time) []store.Change {
	change := store.Change{Field: "stage", From: job.Stage, To: to}
	job.Stage = to
	if to == store.StageCancelled {
		return []store.Change{change}
	}
	times := &job.StageTimes
	for _, x := range []struct {
		stage string
		at    **time.Time
	}{
		{store.StageDesignSent, &times.DesignSentAt},
		{store.StageQuoted, &times.QuotedAt},
		{store.StageConfirmed, &times.ConfirmedAt},
		{store.StageMaterialSent, &times.MaterialSentAt},
		{store.StageMaking, &times.StartedAt},
		{store.StageReady, &times.ReadyAt},
		{store.StageReceived, &times.ReceivedAt},
	} {
		switch {
		case stageRank(x.stage) > stageRank(to):
			*x.at = nil
		case x.stage == to && *x.at == nil:
			*x.at = &t
		}
	}
	return []store.Change{change}
}

// settledStage is the stage the work orders of a job imply. Before the job is
// confirmed, and once it is cancelled, they imply nothing.
func settledStage(stage string, wos []store.WorkOrder) string {
	if !isConfirmed(stage) {
		return stage
	}
	open, missing := false, false
	for _, wo := range wos {
		if !isFinished(wo.Status) {
			open = true
			missing = missing || wo.Counts.Remaining > 0
		}
	}
	switch {
	case !open:
		return store.StageClosed
	case !missing:
		return store.StageReceived
	case stage == store.StageReceived || stage == store.StageClosed:
		// The vendor has to make parts again.
		return store.StageMaking
	}
	return stage
}

// jobWorkOrders reads the work orders of a job, by number.
func (a *App) jobWorkOrders(ctx context.Context, jobID string) ([]store.WorkOrder, error) {
	cur, err := a.Store.WorkOrders().Find(ctx, bson.M{"outsourceJobId": jobID},
		options.Find().SetSort(bson.D{{Key: "no", Value: 1}}))
	if err != nil {
		return nil, err
	}
	wos := []store.WorkOrder{}
	err = cur.All(ctx, &wos)
	return wos, err
}

// settleJob moves a job to the stage its work orders imply. Call it at the end
// of a transaction that locked the job (store.LockOutsourceJob) and has written
// the changed work orders; job is what the lock returned. It returns the job as
// stored.
func (a *App) settleJob(ctx context.Context, job store.OutsourceJob, actor string, t time.Time) (store.OutsourceJob, error) {
	wos, err := a.jobWorkOrders(ctx, job.ID)
	if err != nil {
		return job, err
	}
	to := settledStage(job.Stage, wos)
	if to == job.Stage {
		return job, nil
	}
	changes := moveStage(&job, to, t)
	job.UpdatedAt = t
	return a.Store.SaveOutsourceJob(ctx, job, store.OutsourceJobEvent{
		Actor: actor, Action: store.ActionSetStage, Changes: changes, Automatic: true,
	})
}
