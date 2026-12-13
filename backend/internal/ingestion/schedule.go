// Package ingestion owns repository synchronization: scheduling shared metadata refreshes and running them
// with an eligible selecting user's credential, including issue and activity ingestion.
package ingestion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

func repoKey(repoID int64) string { return fmt.Sprintf("repo:%d", repoID) }

func childKey(repoID, parentID int64) string {
	return fmt.Sprintf("repo:%d:parent:%d", repoID, parentID)
}

// reviewRescanAge bounds how long a finished review history goes without a rescan when its pull request's updated_at
// does not move (an edit GitHub does not reflect there).
const reviewRescanAge = 24 * time.Hour

// registerReviewChild commits a pull request's review history work with the parent page checkpoint. Comments are
// not children: they sync as one repository-wide stream. On a refresh pass, a finished history is reopened only when
// the pull request changed after its last converged scan began, or that scan is older than reviewRescanAge.
func registerReviewChild(ctx context.Context, tx pgx.Tx, repoID, parentID, number int64, updatedAt time.Time, refreshCompleted bool, now time.Time) error {
	q := db.New(tx)
	params := db.ReviewChildNeedsRegistrationParams{RepositoryID: repoID, ParentID: parentID, ParentNumber: number, RefreshCompleted: refreshCompleted, UpdatedAt: pgtype.Timestamptz{Time: updatedAt, Valid: true}, RescanBefore: pgtype.Timestamptz{Time: now.Add(-reviewRescanAge), Valid: true}}
	needed, err := q.ReviewChildNeedsRegistration(ctx, params)
	if err != nil || !needed {
		return err
	}
	if err = jobs.Enqueue(ctx, tx, jobs.KindActivityReviews, childKey(repoID, parentID), now); err != nil {
		return err
	}
	return q.RegisterReviewChild(ctx, db.RegisterReviewChildParams(params))
}

// reopenStaleReviewChildren reopens every finished review history older than reviewRescanAge, including those of
// pull requests an incremental scan no longer lists. Each child takes its job row before its checkpoint row.
// ponytail: one transaction for all stale children; batch it if a repository's sweep gets slow.
func reopenStaleReviewChildren(ctx context.Context, tx pgx.Tx, repoID int64, now time.Time) error {
	stale, err := db.New(tx).ListStaleReviewChildren(ctx, db.ListStaleReviewChildrenParams{RepositoryID: repoID, RescanBefore: pgtype.Timestamptz{Time: now.Add(-reviewRescanAge), Valid: true}})
	if err != nil {
		return err
	}
	for _, child := range stale {
		if err = registerReviewChild(ctx, tx, repoID, child.ParentID, child.ParentNumber, time.Time{}, true, now); err != nil {
			return err
		}
	}
	return nil
}

// RequestMetadataRefresh enqueues a metadata refresh for repoID inside tx, only when the repository
// has at least one active, follow-eligible selection (ordinary events never import
// unselected repositories). Used by selection changes, webhooks and polls. A refresh requested while one
// runs is retained by the queue as a follow-up; a dead one is not revived. Returns whether work was scheduled.
func RequestMetadataRefresh(ctx context.Context, tx pgx.Tx, repoID int64, now time.Time) (bool, error) {
	q := db.New(tx)
	ok, err := q.HasEligibleSelection(ctx, repoID)
	if err != nil || !ok {
		return false, err
	}
	if err := jobs.Enqueue(ctx, tx, jobs.KindRepoMetadataRefresh, repoKey(repoID), now); err != nil {
		return false, err
	}
	return true, nil
}

// RequestActivity schedules issue backfill alongside the eligible selection.
func RequestActivity(ctx context.Context, tx pgx.Tx, repoID int64, now time.Time) error {
	ok, err := db.New(tx).HasEligibleSelection(ctx, repoID)
	if err != nil || !ok {
		return err
	}
	return prepareActivityResources(ctx, tx, repoID, allActivityResources, nil, now)

}

// ReconcileSelections schedules a refresh for every repository with an eligible active selection,
// including selections made before durable scheduling existed. Safe to repeat (the queue coalesces).
// Call at worker startup. Returns how many repositories were scheduled.
// ponytail: one transaction for all repositories; chunk it if selections ever reach many thousands.
func ReconcileSelections(ctx context.Context, pool *pgxpool.Pool, now time.Time) (int, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	ids, err := db.New(tx).ListFollowedRepositoryIDs(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		ok, err := RequestMetadataRefresh(ctx, tx, id, now)
		if err != nil {
			return 0, err
		}
		if ok {
			if err := RequestActivity(ctx, tx, id, now); err != nil {
				return 0, err
			}
			n++
		}
	}
	return n, tx.Commit(ctx)
}

// ActivityOutcome reports what SignalActivity did for one repository.
type ActivityOutcome string

const (
	ActivityAccepted   ActivityOutcome = "accepted"   // new activity work was queued
	ActivityCoalesced  ActivityOutcome = "coalesced"  // work was already queued or running; intent is retained by the queue
	ActivityDead       ActivityOutcome = "dead"       // a stream is dead; only an operator requeue revives it
	ActivityIneligible ActivityOutcome = "ineligible" // no eligible selection: nothing is scheduled
)

var allActivityResources = []string{"actions", "comments", "deployments", "issue_events", "issues", "pull_requests", "releases"}
var activityParentKinds = []jobs.Kind{jobs.KindActivityActions, jobs.KindActivityComments, jobs.KindActivityDeployments, jobs.KindActivityIssueEvents, jobs.KindActivityIssues, jobs.KindActivityPullRequests, jobs.KindActivityReleases}

// prepareActivityResources locks jobs and checkpoints in a shared deterministic order.
func prepareActivityResources(ctx context.Context, tx pgx.Tx, repoID int64, resources, extraLocks []string, now time.Time) error {
	resources = append([]string(nil), resources...)
	slices.Sort(resources)
	resources = slices.Compact(resources)
	for _, resource := range resources {
		if err := jobs.Enqueue(ctx, tx, jobs.Kind("activity_"+resource), repoKey(repoID), now); err != nil {
			return err
		}
	}
	_, err := ensureAndLockActivityResources(ctx, tx, repoID, append(resources, extraLocks...), now)
	return err
}

// Create and lock each checkpoint in sorted order so even missing rows serialize.
func ensureAndLockActivityResources(ctx context.Context, tx pgx.Tx, repoID int64, resources []string, now time.Time) ([]string, error) {
	resources = append([]string(nil), resources...)
	slices.Sort(resources)
	q := db.New(tx)
	var inserted []string
	for _, resource := range slices.Compact(resources) {
		created, err := q.EnsureActivityResource(ctx, db.EnsureActivityResourceParams{RepositoryID: repoID, Resource: resource, Boundary: pgtype.Timestamptz{Time: now.Add(-90 * 24 * time.Hour), Valid: true}})
		if err != nil {
			return nil, err
		}
		if created > 0 {
			inserted = append(inserted, resource)
		}
		if _, err := q.LockActivityResources(ctx, db.LockActivityResourcesParams{RepositoryID: repoID, Resources: []string{resource}}); err != nil {
			return nil, err
		}
	}
	return inserted, nil
}

func reopenActivityResources(ctx context.Context, tx pgx.Tx, repoID int64, resources []string, signalActive bool) error {
	resources = append([]string(nil), resources...)
	slices.Sort(resources)
	for _, resource := range slices.Compact(resources) {
		if err := db.New(tx).ReopenActivityResource(ctx, db.ReopenActivityResourceParams{SignalActive: signalActive, RepositoryID: repoID, Resource: resource, JobKey: repoKey(repoID), JobKind: "activity_" + resource}); err != nil {
			return err
		}
	}
	return nil
}

// SignalResources schedules only the requested parent streams for an eligible repository.
func SignalResources(ctx context.Context, tx pgx.Tx, repoID int64, resources []string, now time.Time) error {
	return signalResources(ctx, tx, repoID, resources, nil, now)
}

func signalResources(ctx context.Context, tx pgx.Tx, repoID int64, resources, extraLocks []string, now time.Time) error {
	ok, err := db.New(tx).HasEligibleSelection(ctx, repoID)
	if err != nil || !ok {
		return err
	}
	if err = prepareActivityResources(ctx, tx, repoID, resources, extraLocks, now); err != nil {
		return err
	}
	return reopenActivityResources(ctx, tx, repoID, resources, true)
}

func signalReviewChild(ctx context.Context, tx pgx.Tx, repoID, parentID int64, now time.Time) error {
	q := db.New(tx)
	eligible, err := q.HasEligibleSelection(ctx, repoID)
	if err != nil || !eligible {
		return err
	}
	tracked, err := q.HasReviewChild(ctx, db.HasReviewChildParams{RepositoryID: repoID, ParentID: parentID})
	if err != nil {
		return err
	}
	if !tracked {
		return SignalResources(ctx, tx, repoID, []string{"pull_requests"}, now)
	}
	if err = jobs.Enqueue(ctx, tx, jobs.KindActivityReviews, childKey(repoID, parentID), now); err != nil {
		return err
	}
	changed, err := q.ReopenReviewChild(ctx, db.ReopenReviewChildParams{RepositoryID: repoID, ParentID: parentID})
	if err != nil {
		return err
	}
	if changed == 0 {
		return errors.New("review child disappeared while scheduling")
	}
	return nil
}

const CodePermissionDenied = "permission_denied"

// SignalActivity is the entry point of the Refresh action: a signal that also forces every stored child history to be
// read again, so deletions GitHub does not announce show at once.
func SignalActivity(ctx context.Context, tx pgx.Tx, repoID int64, now time.Time) (ActivityOutcome, error) {
	return signalActivity(ctx, tx, repoID, now, true)
}

// signalActivity is the reconciliation entry point for polling and the Refresh action. It
// reopens every caught-up stream for another catch-up scan from the retained boundary (a stream still
// backfilling or catching up already rescans, so it is left alone) and enqueues the stream jobs. It never
// revives dead work and never moves a deferred or paused job's run time earlier, so throttling holds.
func signalActivity(ctx context.Context, tx pgx.Tx, repoID int64, now time.Time, forceRepair bool) (ActivityOutcome, error) {
	ok, err := db.New(tx).HasEligibleSelection(ctx, repoID)
	if err != nil || !ok {
		return ActivityIneligible, err
	}
	var busy, dead int
	if err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE state IN ('queued','running')), count(*) FILTER (WHERE state='dead') FROM jobs WHERE key=$1 AND kind = ANY($2)`, repoKey(repoID), activityParentKinds).Scan(&busy, &dead); err != nil {
		return "", err
	}
	// Job rows before checkpoint rows: sync commits hold their job row and then lock their checkpoint, so taking
	// the checkpoints first here could deadlock with them.
	if err = RequestActivity(ctx, tx, repoID, now); err != nil {
		return "", err
	}
	// Before reopening, so only a traversal already under way is told to replay.
	if forceRepair {
		if err = db.New(tx).RequestChildRepair(ctx, repoID); err != nil {
			return "", err
		}
	}
	if err = reopenActivityResources(ctx, tx, repoID, allActivityResources, false); err != nil {
		return "", err
	}
	if dead > 0 {
		return ActivityDead, nil
	}
	if busy > 0 {
		return ActivityCoalesced, nil
	}
	return ActivityAccepted, nil
}

// activityFailureCode maps a job error to the safe code stored in last_error_code. ok is false for a lost claim or an
// internal "continue" deferral, which are not failures. Unknown reasons are recorded as CodeUpstream.
func activityFailureCode(result error) (code string, ok bool) {
	if result == nil || errors.Is(result, jobs.ErrLostClaim) {
		return "", false
	}
	code = CodeUpstream
	var deferred *jobs.Defer
	var paused *jobs.Pause
	if errors.As(result, &deferred) {
		if deferred.Reason == "continue" {
			return "", false
		}
		code = deferred.Reason
	}
	if errors.As(result, &paused) {
		code = paused.Reason
	}
	switch code {
	case CodeNoCredential, CodeRateLimited, CodeUnverified, CodeAccessMoved, CodeUpstream, CodePermissionDenied:
		return code, true
	}
	return CodeUpstream, true
}
