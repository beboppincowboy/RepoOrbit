package ingestion

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

// issuePage is one fetched issue page. timelines holds, by issue ID, the timeline reads of the issues that needed one;
// an issue without an entry keeps its stored links.
type issuePage struct {
	scanTime  time.Time
	items     []githubapp.Issue
	timelines map[int64]timelineResult
	plan      childPlan
	next      string
}

// SyncIssues imports one page and its checkpoint under the claim, selection and access fences. Catch-up lists only the
// issues updated since the watermark; a converged stream then sweeps the other stored timelines that are due.
func (d *Deps) SyncIssues(ctx context.Context, job jobs.Job, fence jobs.ClaimFence) (result error) {
	defer func() {
		code, ok := activityFailureCode(result)
		if !ok {
			return
		}
		repoID, err := parseRepoKey(job.Key)
		if err != nil {
			return
		}
		recordFailureCode(ctx, fence, `UPDATE activity_resources SET last_error_code=$2 WHERE repository_id=$1 AND resource='issues'`, repoID, code)
	}()
	repoID, err := parseRepoKey(job.Key)
	if err != nil {
		return jobs.Permanent(err)
	}
	var boundary time.Time
	var phase string
	var cursor string
	var pageNum int
	var generation int64
	var watermark pgtype.Timestamptz
	err = d.Pool.QueryRow(ctx, `SELECT boundary, phase, page, generation, cursor, watermark FROM activity_resources WHERE repository_id=$1 AND resource='issues'`, repoID).Scan(&boundary, &phase, &pageNum, &generation, &cursor, &watermark)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if phase == "current" {
		return nil
	}
	// withEvidencePage pauses a job without eligible selectors; an issue job (demo repositories included) finishes.
	users, err := db.New(d.Pool).ListEligibleSelectors(ctx, repoID)
	if err != nil {
		return err
	}
	if len(users) == 0 {
		return nil
	}
	if strings.HasPrefix(cursor, timelineSweepPrefix) {
		return d.sweepIssueTimelines(ctx, job, fence, repoID, boundary, cursor, generation)
	}
	// The watermark only moves when a scan converges, so the cutoff holds across a scan's pages and retries. Backfill
	// reads the full history. Five minutes of overlap absorbs clock skew between this server and GitHub.
	var since time.Time
	if watermark.Valid && phase != "backfill" {
		since = watermark.Time.Add(-5 * time.Minute)
	}
	var now time.Time
	committed := false
	err = withEvidencePage(ctx, d, job, fence, repoID, func(ctx context.Context, token string, repo githubapp.Repo) (issuePage, error) {
		page := issuePage{scanTime: d.Clock.Now()}
		var err error
		page.items, page.next, err = d.Issues.FetchIssuesCursor(ctx, token, repo.FullName, cursor, since)
		if err != nil || d.IssueTimelines == nil {
			return page, err
		}
		// Only eligible issues whose timeline is due take a pool slot.
		var eligible []githubapp.Issue
		var ids []int64
		for _, issue := range page.items {
			if issue.PullRequest != nil || issue.Number <= 0 || (issue.State != "open" && issue.CreatedAt.Before(boundary) && issue.UpdatedAt.Before(boundary) && (issue.ClosedAt == nil || issue.ClosedAt.Before(boundary))) {
				continue
			}
			eligible = append(eligible, issue)
			ids = append(ids, issue.ID)
		}
		if page.plan, err = d.childPlanner(repoID)(ctx, childIssueTimelines, ids); err != nil {
			return issuePage{}, err
		}
		var dueIDs []int64
		var numbers []int64
		for _, issue := range eligible {
			// An open issue is in the sweep's scope but is not by itself a reason to read its timeline again.
			if page.plan.needs(issue.ID, timeVersion(issue.UpdatedAt), false) {
				dueIDs = append(dueIDs, issue.ID)
				numbers = append(numbers, issue.Number)
			}
		}
		results, linkErr := d.fetchTimelines(ctx, token, repo.FullName, numbers)
		if linkErr != nil {
			return issuePage{}, linkErr
		}
		page.timelines = make(map[int64]timelineResult, len(dueIDs))
		for i, result := range results {
			page.timelines[dueIDs[i]] = result
		}
		return page, nil
	}, func(tx pgx.Tx, page issuePage) error {
		committed, now = true, d.Clock.Now()
		var storedPage int
		var storedPhase string
		var storedCursor string
		var storedGeneration int64
		var firstPass bool
		if err := tx.QueryRow(ctx, `SELECT page, phase, generation, cursor, previous_scan IS NULL FROM activity_resources WHERE repository_id=$1 AND resource='issues' FOR UPDATE`, repoID).Scan(&storedPage, &storedPhase, &storedGeneration, &storedCursor, &firstPass); err != nil {
			return err
		}
		if storedPage != pageNum || storedPhase != phase || storedGeneration != generation || storedCursor != cursor {
			return errRace
		}
		ids := make([]int64, 0, len(page.items))
		for _, issue := range page.items {
			if issue.PullRequest != nil {
				continue
			}
			if issue.ID <= 0 || issue.CreatedAt.IsZero() || issue.UpdatedAt.IsZero() {
				return errors.New("invalid issue page")
			}
			if issue.State != "open" && issue.CreatedAt.Before(boundary) && issue.UpdatedAt.Before(boundary) && (issue.ClosedAt == nil || issue.ClosedAt.Before(boundary)) {
				continue
			}
			ids = append(ids, issue.ID)
			var tombstoned bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_tombstones WHERE resource='issues' AND source_id=$1)`, issue.ID).Scan(&tombstoned); err != nil {
				return err
			}
			if tombstoned {
				continue
			}
			if result, read := page.timelines[issue.ID]; read {
				if err := commitIssueTimeline(ctx, tx, page.plan, repoID, issue.ID, issue.Number, issue.UpdatedAt, result); err != nil {
					return err
				}
			}
			if err := ProjectIssue(ctx, tx, repoID, issue); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE activity_resources SET scan_started_at=COALESCE(scan_started_at,$3), current_scan=ARRAY(SELECT DISTINCT x FROM unnest(current_scan || $4::bigint[]) AS x ORDER BY x), last_error_code=NULL WHERE repository_id=$1 AND resource=$2`, repoID, "issues", page.scanTime, ids)
		if err != nil {
			return err
		}
		if page.next != "" {
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET page=page+1, cursor=$2 WHERE repository_id=$1 AND resource='issues'`, repoID, page.next)
			return err
		}
		if phase == "backfill" && cursor != "" {
			err = db.New(tx).BeginActivityConfirmation(ctx, db.BeginActivityConfirmationParams{RepositoryID: repoID, Resource: "issues"})
			return err
		}
		if err = db.New(tx).FinishActivityScan(ctx, db.FinishActivityScanParams{RepositoryID: repoID, Resource: "issues", SinglePage: cursor == "", FinishedAt: pgtype.Timestamptz{Time: now, Valid: true}}); err != nil {
			return err
		}
		return d.startTimelineSweep(ctx, tx, repoID, boundary, now)
	})
	if err != nil || !committed {
		return err
	}
	return &jobs.Defer{RetryAt: now, Reason: "continue"}
}

// failsIssuePage reports whether a timeline fetch error must fail the whole issue page (cancellation, rate limit,
// rejected credential or forbidden) rather than skip that one issue's links.
func failsIssuePage(ctx context.Context, err error) bool {
	var api *githubapp.APIError
	return ctx.Err() != nil || forbiddenOrLimited(err) || errors.As(err, &api) && api.Unauthorized()
}

// forbiddenOrLimited reports a refusal that every request on the same credential would meet.
func forbiddenOrLimited(err error) bool {
	var api *githubapp.APIError
	return errors.Is(err, githubapp.ErrPermissionDenied) || errors.As(err, &api) && (api.RateLimited() || api.Status == http.StatusForbidden)
}

// ProjectIssue upserts one GitHub issue (from a sync page or a create response) with its labels and assignees into the
// activity projection, inside tx. The caller must already have checked its access fence in tx (a sync: claim fence
// and accessfence StillCurrent; a write: StillCurrent); ProjectIssue does not check it. The caller must skip pull requests (issue.PullRequest).
// A stored copy that is as new or newer, or a tombstoned issue, is left alone and nil returned: a sync page may have
// been fetched before the stored copy. An invalid author, label or assignee is an error.
func ProjectIssue(ctx context.Context, tx pgx.Tx, repoID int64, issue githubapp.Issue) error {
	return projectIssue(ctx, tx, repoID, issue, false, true)
}

// LockIssue takes the per-issue write lock for the rest of tx: issue-write readbacks hold it while they project
// GitHub's confirmed copy, and a signed issue deletion takes it before its tombstone, so neither misses the other's
// uncommitted write. It is reentrant within one transaction.
func LockIssue(ctx context.Context, tx pgx.Tx, repoID, number int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(`+issueLockKey+`)`, repoID, number)
	return err
}

// tryLockIssue is LockIssue without waiting: false means another transaction holds the issue.
func tryLockIssue(ctx context.Context, tx pgx.Tx, repoID, number int64) (bool, error) {
	var locked bool
	err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+issueLockKey+`)`, repoID, number).Scan(&locked)
	return locked, err
}

// issueLockKey is the advisory key of one issue ($1 repository id, $2 issue number) shared by every per-issue lock.
const issueLockKey = `hashtextextended(format('issue-write:%s:%s', $1::bigint, $2::bigint), 0)`

// ProjectConfirmedIssue is ProjectIssue for an issue read back right after a confirmed write, by a caller that
// serializes readbacks of that issue (so the later readback is projected last). It also replaces a stored copy with
// the same updated_at: GitHub's timestamps have one-second resolution, so an edit in the same second
// as the stored copy would otherwise be lost.
func ProjectConfirmedIssue(ctx context.Context, tx pgx.Tx, repoID int64, issue githubapp.Issue) error {
	return projectIssue(ctx, tx, repoID, issue, true, true)
}

// projectCleanupObservation is ProjectIssue for the status label cleanup's own readback. Not the same-second variant:
// the readback was taken before the lock, so it must not replace a copy an issue write projected in the same second. It
// never queues the cleanup again, so a refused removal cannot make the cleanup schedule itself forever.
func projectCleanupObservation(ctx context.Context, tx pgx.Tx, repoID int64, issue githubapp.Issue) error {
	return projectIssue(ctx, tx, repoID, issue, false, false)
}

// projectIssue is ProjectIssue (sameSecond false) or ProjectConfirmedIssue (true). With cleanup, a projected closed
// issue that still has a status label queues the app's status label cleanup; the cleanup itself projects without it.
func projectIssue(ctx context.Context, tx pgx.Tx, repoID int64, issue githubapp.Issue, sameSecond, cleanup bool) error {
	args, err := issueProjectionArgs(repoID, issue, sameSecond)
	if err != nil {
		return err
	}
	var inserted int64
	err = tx.QueryRow(ctx, `INSERT INTO activity_issues (source_id, repository_id, number, title, state, html_url, created_at, updated_at, closed_at, author_id, author_login, author_type) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12) ON CONFLICT (source_id) DO UPDATE SET title=EXCLUDED.title,state=EXCLUDED.state,html_url=EXCLUDED.html_url,updated_at=EXCLUDED.updated_at,closed_at=EXCLUDED.closed_at,author_id=EXCLUDED.author_id,author_login=EXCLUDED.author_login,author_type=EXCLUDED.author_type WHERE activity_issues.repository_id=EXCLUDED.repository_id AND (activity_issues.updated_at < EXCLUDED.updated_at OR ($13 AND activity_issues.updated_at = EXCLUDED.updated_at)) RETURNING source_id`, args...).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // the stored copy is as new or newer, or the issue is tombstoned
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM activity_issue_labels WHERE issue_id=$1`, issue.ID); err != nil {
		return err
	}
	for _, label := range issue.Labels {
		labelArgs, err := issueLabelProjectionArgs(issue.ID, label.ID, label.Name)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO activity_issue_labels(issue_id,source_id,name) VALUES($1,$2,$3)`, labelArgs...); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM activity_issue_assignees WHERE issue_id=$1`, issue.ID); err != nil {
		return err
	}
	for _, assignee := range issue.Assignees {
		assigneeArgs, err := issueAssigneeProjectionArgs(issue.ID, assignee)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO activity_issue_assignees(issue_id,source_id,login,type) VALUES($1,$2,$3,$4)`, assigneeArgs...); err != nil {
			return err
		}
	}
	if !cleanup {
		return nil
	}
	return enqueueStatusCleanup(ctx, tx, repoID, issue)
}
