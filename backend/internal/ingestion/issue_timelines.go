package ingestion

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
)

// An issues checkpoint cursor with this prefix is a timeline sweep that has passed the issue ID after it. Listing
// cursors are URL queries, so none starts with it.
const timelineSweepPrefix = "t:"

// timelineSweepBatch bounds the timelines one job step reads.
const timelineSweepBatch = 100

// timelineResult is one issue's timeline read. Without fetched the read was skipped, which is not an empty timeline:
// the issue keeps its stored links.
type timelineResult struct {
	links   []githubapp.IssuePRLink
	fetched bool
}

// fetchTimelines reads the timelines of the numbered issues through the child pool, in order.
func (d *Deps) fetchTimelines(ctx context.Context, token, fullName string, numbers []int64) ([]timelineResult, error) {
	return mapChildren(ctx, d.childPool(), numbers, func(childCtx context.Context, number int64) (timelineResult, error) {
		found, err := d.IssueTimelines.FetchIssueTimelinePRLinks(childCtx, token, fullName, number)
		if err != nil {
			if failsIssuePage(childCtx, err) {
				return timelineResult{}, err
			}
			// Not fetched: the commit keeps the issue's stored links.
			slog.Warn("issue timeline skipped", "error_class", platform.ErrorClass(err))
			return timelineResult{}, nil
		}
		return timelineResult{links: found, fetched: true}, nil
	})
}

// commitIssueTimeline records one timeline read and, when it was fetched, replaces the issue's timeline links.
func commitIssueTimeline(ctx context.Context, tx pgx.Tx, plan childPlan, repoID, id, number int64, updatedAt time.Time, result timelineResult) error {
	q := db.New(tx)
	if !result.fetched {
		return q.MarkChildIncomplete(ctx, db.MarkChildIncompleteParams{RepositoryID: repoID, Resource: childIssueTimelines, ParentID: id, ParentNumber: number})
	}
	if err := q.CommitRepairedChild(ctx, plan.commit(repoID, childIssueTimelines, id, number, timeVersion(updatedAt), true, nil)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM issue_pull_request_links WHERE repository_id=$1 AND issue_number=$2 AND source IN ('connected','cross-referenced')`, repoID, number); err != nil {
		return err
	}
	for _, link := range result.links {
		if _, err := tx.Exec(ctx, `INSERT INTO issue_pull_request_links(repository_id,issue_number,pull_request_number,source,created_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT(repository_id,issue_number,pull_request_number) DO UPDATE SET source=EXCLUDED.source,created_at=EXCLUDED.created_at`, repoID, number, link.Number, link.Source, link.CreatedAt); err != nil {
			return err
		}
	}
	return nil
}

// startTimelineSweep turns a just-converged issue stream into a timeline sweep when a stored timeline is due.
func (d *Deps) startTimelineSweep(ctx context.Context, tx pgx.Tx, repoID int64, boundary, now time.Time) error {
	if d.IssueTimelines == nil {
		return nil
	}
	q := db.New(tx)
	epoch, err := q.GetRepairEpoch(ctx, db.GetRepairEpochParams{RepositoryID: repoID, Resource: "issues"})
	if err != nil {
		return err
	}
	due, err := q.ListDueIssueTimelines(ctx, dueTimelines(repoID, 0, epoch, boundary, now, 1))
	if err != nil || len(due) == 0 {
		return err
	}
	return q.StartIssueTimelineSweep(ctx, db.StartIssueTimelineSweepParams{RepositoryID: repoID, Cursor: timelineSweepPrefix + "0"})
}

func dueTimelines(repoID, after, epoch int64, boundary, now time.Time, limit int32) db.ListDueIssueTimelinesParams {
	return db.ListDueIssueTimelinesParams{
		RepositoryID: repoID, AfterID: after, RepairEpoch: epoch, RowLimit: limit,
		Boundary: pgtype.Timestamptz{Time: boundary, Valid: true}, Now: pgtype.Timestamptz{Time: now, Valid: true},
	}
}

type timelineSweepPage struct {
	plan    childPlan
	rows    []db.ListDueIssueTimelinesRow
	results []timelineResult
	more    bool
}

// sweepIssueTimelines reads one batch of due timelines, whether or not an issue page still lists those issues. The
// cursor passes each issue once per sweep, so a timeline that keeps failing cannot hold the stream open.
func (d *Deps) sweepIssueTimelines(ctx context.Context, job jobs.Job, fence jobs.ClaimFence, repoID int64, boundary time.Time, cursor string, generation int64) error {
	after, err := strconv.ParseInt(strings.TrimPrefix(cursor, timelineSweepPrefix), 10, 64)
	if err != nil {
		return jobs.Permanent(errors.New("invalid timeline sweep cursor"))
	}
	committed := false
	err = withEvidencePage(ctx, d, job, fence, repoID, func(ctx context.Context, token string, repo githubapp.Repo) (timelineSweepPage, error) {
		var page timelineSweepPage
		if d.IssueTimelines == nil {
			return page, nil
		}
		var err error
		if page.plan, err = d.newChildPlan(ctx, repoID, "issues"); err != nil {
			return page, err
		}
		page.rows, err = db.New(d.Pool).ListDueIssueTimelines(ctx, dueTimelines(repoID, after, page.plan.epoch, boundary, page.plan.now, timelineSweepBatch+1))
		if err != nil {
			return page, err
		}
		if len(page.rows) > timelineSweepBatch {
			page.rows, page.more = page.rows[:timelineSweepBatch], true
		}
		numbers := make([]int64, len(page.rows))
		for i, row := range page.rows {
			numbers[i] = row.ParentNumber
			page.plan.states[row.ParentID] = childState{dirty: row.DirtyGeneration}
		}
		page.results, err = d.fetchTimelines(ctx, token, repo.FullName, numbers)
		return page, err
	}, func(tx pgx.Tx, page timelineSweepPage) error {
		committed = true
		q := db.New(tx)
		stored, err := q.LockIssueScan(ctx, repoID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRace
		}
		if err != nil {
			return err
		}
		if stored.Cursor != cursor || stored.Generation != generation {
			return errRace
		}
		// A signed deletion may have removed issues while their timelines were read.
		ids, err := q.ListSurvivingIssues(ctx, db.ListSurvivingIssuesParams{RepositoryID: repoID, Ids: slices.Collect(maps.Keys(page.plan.states))})
		if err != nil {
			return err
		}
		for i, row := range page.rows {
			if !slices.Contains(ids, row.ParentID) {
				continue
			}
			if err := commitIssueTimeline(ctx, tx, page.plan, repoID, row.ParentID, row.ParentNumber, row.UpdatedAt.Time, page.results[i]); err != nil {
				return err
			}
		}
		if page.more {
			next := timelineSweepPrefix + strconv.FormatInt(page.rows[len(page.rows)-1].ParentID, 10)
			return q.AdvanceIssueTimelineSweep(ctx, db.AdvanceIssueTimelineSweepParams{RepositoryID: repoID, Cursor: next})
		}
		return q.FinishIssueTimelineSweep(ctx, repoID)
	})
	if err != nil || !committed {
		return err
	}
	return &jobs.Defer{RetryAt: d.Clock.Now(), Reason: "continue"}
}
