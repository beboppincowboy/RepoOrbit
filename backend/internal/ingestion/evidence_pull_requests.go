package ingestion

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

type pullRequestFetcher interface {
	FetchPullRequestsCursor(context.Context, string, string, string) ([]githubapp.PullRequest, string, error)
}

const CodePullRequestsDisabled = "pull_requests_disabled"

// pullFullScanAge bounds how long a pull request an early-stopped scan passed over stays stale.
const pullFullScanAge = 24 * time.Hour

func pullRequestsDisabled(repo githubapp.Repo) bool {
	return repo.HasPullRequests != nil && !*repo.HasPullRequests
}

type pullRequestPage struct {
	disabled           bool
	items              []githubapp.PullRequest
	next               string
	newestUpdatedFirst bool
}

type pullRequestPageFetch struct {
	client  pullRequestFetcher
	request string
}

func (f pullRequestPageFetch) fetch(ctx context.Context, token string, repo githubapp.Repo) (any, error) {
	if pullRequestsDisabled(repo) {
		return pullRequestPage{disabled: true}, nil
	}
	items, next, err := f.client.FetchPullRequestsCursor(ctx, token, repo.FullName, f.request)
	return pullRequestPage{items: items, next: next, newestUpdatedFirst: newestUpdatedFirst(f.request)}, err
}

// SyncPullRequests imports one page and atomically registers all required child histories.
func (d *Deps) SyncPullRequests(ctx context.Context, job jobs.Job, fence jobs.ClaimFence) (result error) {
	repoID, err := parseRepoKey(job.Key)
	if err != nil {
		return jobs.Permanent(err)
	}
	defer func() {
		code, ok := activityFailureCode(result)
		if !ok {
			return
		}
		recordFailureCode(ctx, fence, `UPDATE activity_resources SET last_error_code=$2 WHERE repository_id=$1 AND resource='pull_requests'`, repoID, code)
	}()
	scan, err := db.New(d.Pool).GetPullRequestScan(ctx, repoID)
	if errors.Is(err, pgx.ErrNoRows) || scan.Phase == "current" {
		return nil
	}
	if err != nil {
		return err
	}
	fetcher, ok := d.GitHub.(pullRequestFetcher)
	if !ok {
		return jobs.Permanent(errors.New("pull request fetch unavailable"))
	}
	started := d.Clock.Now()
	// A scan normally lists newest changes first so it can stop early. Without a watermark, or when the last full scan
	// is pullFullScanAge old, it reads full history in GitHub's default order.
	request := scan.Cursor
	if request == "" && scan.Watermark.Valid && scan.FullScanAt.Valid && started.Sub(scan.FullScanAt.Time) < pullFullScanAge {
		request = "state=all&sort=updated&direction=desc&per_page=100"
	}
	skipped := false
	fetchPage := pullRequestPageFetch{client: fetcher, request: request}
	err = d.withEvidencePage(ctx, job, fence, repoID, fetchPage.fetch, func(tx pgx.Tx, data any) error {
		checkpoint, err := db.New(tx).LockPullRequestScan(ctx, repoID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRace
		}
		if err != nil {
			return err
		}
		if scan.Phase != checkpoint.Phase || scan.Cursor != checkpoint.Cursor || scan.Generation != checkpoint.Generation {
			return errRace
		}
		page := data.(pullRequestPage)
		if page.disabled {
			skipped = true
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET phase='current',rescan_requested=false,page=1,cursor='',scan_started_at=NULL,previous_scan=NULL,current_scan='{}',watermark=NULL,last_error_code=$2 WHERE repository_id=$1 AND resource='pull_requests'`, repoID, CodePullRequestsDisabled)
			return err
		}
		ids := make([]int64, 0, len(page.items))
		for _, p := range page.items {
			if p.ID <= 0 || p.Number <= 0 || p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() {
				return errors.New("invalid pull request page")
			}
			if p.State != "open" && p.CreatedAt.Before(scan.Boundary.Time) && p.UpdatedAt.Before(scan.Boundary.Time) && (p.MergedAt == nil || p.MergedAt.Before(scan.Boundary.Time)) && (p.ClosedAt == nil || p.ClosedAt.Before(scan.Boundary.Time)) {
				continue
			}
			actorID, actorLogin, actorType, err := evidenceActor(p.User)
			if err != nil {
				return err
			}
			ids = append(ids, p.ID)
			_, err = tx.Exec(ctx, `INSERT INTO activity_pull_requests(source_id,repository_id,number,title,state,html_url,created_at,updated_at,closed_at,merged_at,author_id,author_login,author_type,head_sha) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) ON CONFLICT(source_id) DO UPDATE SET title=EXCLUDED.title,state=EXCLUDED.state,html_url=EXCLUDED.html_url,updated_at=EXCLUDED.updated_at,closed_at=EXCLUDED.closed_at,merged_at=EXCLUDED.merged_at,author_id=EXCLUDED.author_id,author_login=EXCLUDED.author_login,author_type=EXCLUDED.author_type,head_sha=EXCLUDED.head_sha WHERE activity_pull_requests.repository_id=EXCLUDED.repository_id AND (activity_pull_requests.updated_at<EXCLUDED.updated_at OR (activity_pull_requests.updated_at=EXCLUDED.updated_at AND activity_pull_requests.head_sha='' AND EXCLUDED.head_sha<>''))`, p.ID, repoID, p.Number, p.Title, p.State, p.HTMLURL, p.CreatedAt, p.UpdatedAt, p.ClosedAt, p.MergedAt, actorID, actorLogin, actorType, p.Head.SHA)
			if err != nil {
				return err
			}
			if err = registerReviewChild(ctx, tx, repoID, p.ID, p.Number, p.UpdatedAt, !slices.Contains(checkpoint.PreviousScan, p.ID), started); err != nil {
				return err
			}
		}
		// The watermark only moves when a scan finishes, so the cutoff holds across a scan's pages and retries. GitHub
		// does not list strictly by updated_at, so only a page with nothing new ends the scan.
		if checkpoint.Watermark.Valid && len(page.items) > 0 && newestUpdatedFirst(page.next) {
			cutoff := checkpoint.Watermark.Time.Add(-5 * time.Minute)
			if !slices.ContainsFunc(page.items, func(p githubapp.PullRequest) bool { return !p.UpdatedAt.Before(cutoff) }) {
				page.next = ""
			}
		}
		_, err = tx.Exec(ctx, `UPDATE activity_resources SET scan_started_at=COALESCE(scan_started_at,$2),current_scan=ARRAY(SELECT DISTINCT x FROM unnest(current_scan || $3::bigint[]) AS x ORDER BY x),last_error_code=NULL WHERE repository_id=$1 AND resource='pull_requests'`, repoID, started, ids)
		if err != nil {
			return err
		}
		if page.next != "" {
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET page=page+1,cursor=$2 WHERE repository_id=$1 AND resource='pull_requests'`, repoID, page.next)
			return err
		}
		if scan.Phase == "backfill" && scan.Cursor != "" {
			err = db.New(tx).BeginActivityConfirmation(ctx, db.BeginActivityConfirmationParams{RepositoryID: repoID, Resource: "pull_requests"})
			return err
		}
		// Once a repository has a watermark, a scan settles in one pass: items added or moved to the top mid-scan only
		// repeat others, and a later scan lists them (the full scan at the latest). Backfill still confirms.
		settled := scan.Cursor == "" || checkpoint.Watermark.Valid
		stable, err := db.New(tx).IsActivityScanStable(ctx, db.IsActivityScanStableParams{SinglePage: settled, RepositoryID: repoID, Resource: "pull_requests"})
		if err != nil {
			return err
		}
		if stable {
			if !page.newestUpdatedFirst {
				if err = db.New(tx).MarkPullRequestFullScan(ctx, repoID); err != nil {
					return err
				}
			}
			if err = reopenStaleReviewChildren(ctx, tx, repoID, started); err != nil {
				return err
			}
		}
		err = db.New(tx).FinishActivityScan(ctx, db.FinishActivityScanParams{RepositoryID: repoID, Resource: "pull_requests", SinglePage: settled, FinishedAt: pgtype.Timestamptz{Time: d.Clock.Now(), Valid: true}})
		return err
	})
	if err != nil || skipped {
		return err
	}
	return &jobs.Defer{RetryAt: d.Clock.Now(), Reason: "continue"}
}

// newestUpdatedFirst reports whether a page query asks for the order early stopping depends on. A scan in GitHub's
// default order reads to its end.
func newestUpdatedFirst(query string) bool {
	q, err := url.ParseQuery(query)
	return err == nil && q.Get("sort") == "updated" && q.Get("direction") == "desc"
}
