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

// Child histories that are fetched with their parent listing and repaired on their own schedule. Each has an
// activity_children row per parent recording what was last fetched.
const (
	childRunJobs            = "actions_jobs"
	childDeploymentStatuses = "deployment_statuses"
	childIssueTimelines     = "issue_timelines"
)

// DefaultChildRepairWindow is how long a fetched child history of an unchanged parent is trusted when Deps sets no
// ChildRepairWindow.
const DefaultChildRepairWindow = 12 * time.Hour

// childState is a child row as it was before a fetch. The zero value is a parent with no row yet.
type childState struct {
	found, complete bool
	version         string // the parent's version at the last fetch
	dirty           int64  // bumped by a signal that the children changed
	processed       int64  // the dirty value read before the last fetch
	epoch           int64  // the forced-repair flag read before the last fetch
	due             time.Time
	listed          []int64 // the IDs of the last fetch
}

// childNeedsFetch reports whether a parent's children must be read again. version is the parent's current version,
// active whether its children can still change without the version changing, and epoch the stream's forced-repair flag.
func childNeedsFetch(c childState, version string, active bool, epoch int64, now time.Time) bool {
	return !c.found || !c.complete || c.dirty > c.processed || c.epoch < epoch || active || c.version != version || !now.Before(c.due)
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

// childPlan is the state of one page's children, read before they are fetched: a signal that arrives during the fetch
// stays newer than what the commit records.
type childPlan struct {
	epoch       int64
	now, due    time.Time // when this fetch started, and when its result next needs a repair
	states      map[int64]childState
	stillActive map[int64]bool // deployments whose stored state can still change
}

func (p childPlan) needs(id int64, version string, active bool) bool {
	return childNeedsFetch(p.states[id], version, active || p.stillActive[id], p.epoch, p.now)
}

// commit is the row recording this plan's fetch of one parent's children.
func (p childPlan) commit(repoID int64, resource string, id, number int64, version string, complete bool, listed []int64) db.CommitRepairedChildParams {
	return db.CommitRepairedChildParams{
		RepositoryID: repoID, Resource: resource, ParentID: id, ParentNumber: number, ParentVersion: version, Complete: complete,
		ProcessedGeneration: p.states[id].dirty, RepairEpoch: p.epoch, Listed: listed,
		RepairDueAt: pgtype.Timestamptz{Time: p.due, Valid: true}, FetchedAt: pgtype.Timestamptz{Time: p.now, Valid: true},
	}
}

// childPlanner reads the plan for the parents of one page.
type childPlanner func(ctx context.Context, resource string, ids []int64) (childPlan, error)

// newChildPlan reads the stream's forced-repair flag for a fetch starting now.
func (d *Deps) newChildPlan(ctx context.Context, repoID int64, stream string) (childPlan, error) {
	epoch, err := db.New(d.Pool).GetRepairEpoch(ctx, db.GetRepairEpochParams{RepositoryID: repoID, Resource: stream})
	if err != nil {
		return childPlan{}, err
	}
	window := d.ChildRepairWindow
	if window <= 0 {
		window = DefaultChildRepairWindow
	}
	now := d.Clock.Now()
	return childPlan{epoch: epoch, now: now, due: now.Add(window), states: map[int64]childState{}}, nil
}

func (d *Deps) childPlanner(repoID int64) childPlanner {
	return func(ctx context.Context, resource string, ids []int64) (childPlan, error) {
		stream := map[string]string{childRunJobs: "actions", childDeploymentStatuses: "deployments", childIssueTimelines: "issues"}[resource]
		plan, err := d.newChildPlan(ctx, repoID, stream)
		if err != nil {
			return childPlan{}, err
		}
		q := db.New(d.Pool)
		rows, err := q.ListChildRepairStates(ctx, db.ListChildRepairStatesParams{RepositoryID: repoID, Resource: resource, ParentIds: ids})
		if err != nil {
			return childPlan{}, err
		}
		for _, r := range rows {
			plan.states[r.ParentID] = childState{found: true, complete: r.Complete, version: r.ParentVersion, dirty: r.DirtyGeneration, processed: r.ProcessedGeneration, epoch: r.RepairEpoch, due: r.RepairDueAt.Time, listed: r.PreviousScan}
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
