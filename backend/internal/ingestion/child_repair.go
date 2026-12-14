package ingestion

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
)

const (
	childRunJobs            = "actions_jobs"
	childDeploymentStatuses = "deployment_statuses"
	childIssueTimelines     = "issue_timelines"
)

// DefaultChildRepairWindow is how long a fetched child history of an unchanged parent is trusted when Deps sets no
// ChildRepairWindow.
const DefaultChildRepairWindow = 12 * time.Hour

type childState struct {
	complete  bool
	version   string
	dirty     int64
	processed int64
	epoch     int64
	due       time.Time
	listed    []int64
}

func childNeedsFetch(c childState, version string, active bool, epoch int64, now time.Time) bool {
	return !c.complete || c.dirty > c.processed || c.epoch < epoch || active || c.version != version || !now.Before(c.due)
}

func runActive(status string) bool { return status != "completed" }

func runVersion(r githubapp.WorkflowRun) string {
	return fmt.Sprintf("%d/%s/%s/%s", r.RunAttempt, r.Status, r.Conclusion, timeVersion(r.UpdatedAt))
}

func timeVersion(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// jobsConfirmed reports whether a job listing may replace the stored jobs. One response is a snapshot; a paginated
// listing can skip jobs that shift between pages, so it must repeat the previous one. Both slices are sorted.
func jobsConfirmed(paginated bool, previous, listed []int64) bool {
	return !paginated || slices.Equal(previous, listed)
}

type childPlan struct {
	repoID      int64
	resource    string
	epoch       int64
	now, due    time.Time
	states      map[int64]childState
	stillActive map[int64]bool
}

func (p childPlan) needs(id int64, version string, active bool) bool {
	return childNeedsFetch(p.states[id], version, active || p.stillActive[id], p.epoch, p.now)
}

func (p childPlan) needsTimeline(id int64, updatedAt time.Time) bool {
	return p.needs(id, timeVersion(updatedAt), false)
}

func (p childPlan) commit(id, number int64, version string, complete bool, listed []int64) db.CommitRepairedChildParams {
	return db.CommitRepairedChildParams{
		RepositoryID: p.repoID, Resource: p.resource, ParentID: id, ParentNumber: number, ParentVersion: version, Complete: complete,
		ProcessedGeneration: p.states[id].dirty, RepairEpoch: p.epoch, Listed: listed,
		RepairDueAt: pgtype.Timestamptz{Time: p.due, Valid: true}, FetchedAt: pgtype.Timestamptz{Time: p.now, Valid: true},
	}
}

type childPlanner func(ctx context.Context, resource string, ids []int64) (childPlan, error)

var resourceStream = map[string]string{
	childRunJobs:            "actions",
	childDeploymentStatuses: "deployments",
	childIssueTimelines:     "issues",
}

func (d *Deps) newChildPlan(ctx context.Context, repoID int64, resource string) (childPlan, error) {
	epoch, err := db.New(d.Pool).GetRepairEpoch(ctx, db.GetRepairEpochParams{RepositoryID: repoID, Resource: resourceStream[resource]})
	if err != nil {
		return childPlan{}, err
	}
	window := d.ChildRepairWindow
	if window <= 0 {
		window = DefaultChildRepairWindow
	}
	now := d.Clock.Now()
	return childPlan{repoID: repoID, resource: resource, epoch: epoch, now: now, due: now.Add(window), states: map[int64]childState{}}, nil
}

func (d *Deps) childPlanner(repoID int64) childPlanner {
	return func(ctx context.Context, resource string, ids []int64) (childPlan, error) {
		if len(ids) == 0 {
			return childPlan{repoID: repoID, resource: resource}, nil
		}
		plan, err := d.newChildPlan(ctx, repoID, resource)
		if err != nil {
			return childPlan{}, err
		}
		q := db.New(d.Pool)
		rows, err := q.ListChildRepairStates(ctx, db.ListChildRepairStatesParams{RepositoryID: repoID, Resource: resource, ParentIds: ids})
		if err != nil {
			return childPlan{}, err
		}
		for _, r := range rows {
			plan.states[r.ParentID] = childState{complete: r.Complete, version: r.ParentVersion, dirty: r.DirtyGeneration, processed: r.ProcessedGeneration, epoch: r.RepairEpoch, due: r.RepairDueAt.Time, listed: r.PreviousScan}
		}
		if resource != childDeploymentStatuses {
			return plan, nil
		}
		active, err := q.ListActiveDeployments(ctx, db.ListActiveDeploymentsParams{RepositoryID: repoID, Ids: ids})
		if err != nil {
			return childPlan{}, err
		}
		plan.stillActive = make(map[int64]bool, len(active))
		for _, id := range active {
			plan.stillActive[id] = true
		}
		return plan, nil
	}
}
