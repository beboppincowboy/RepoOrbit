package ingestion

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

// activityPage is one fetched page of a repository-wide event stream.
type activityPage[T any] struct {
	items []T
	next  string
}

// eventStream is one repository-wide event resource: how a page is listed and how its items are committed.
type eventStream[T any] struct {
	resource string
	fetch    func(ctx context.Context, token, fullName, cursor string, since time.Time) ([]T, string, error)
	// commit writes the page's items inside the fenced transaction and returns the source IDs the scan saw.
	commit func(ctx context.Context, tx pgx.Tx, repoID int64, started time.Time, items []T) ([]int64, error)
}

func supportedIssueEvent(event string) bool {
	switch event {
	case "closed", "reopened", "assigned", "unassigned", "labeled", "unlabeled":
		return true
	}
	return false
}
func (d *Deps) SyncReleases(ctx context.Context, j jobs.Job, f jobs.ClaimFence) error {
	return syncEventResource(ctx, d, j, f, eventStream[githubapp.Release]{
		resource: "releases",
		fetch: func(ctx context.Context, token, fullName, cursor string, _ time.Time) ([]githubapp.Release, string, error) {
			return d.Releases.FetchReleasesCursor(ctx, token, fullName, cursor)
		},
		commit: commitReleases,
	})
}
func (d *Deps) SyncIssueEvents(ctx context.Context, j jobs.Job, f jobs.ClaimFence) error {
	return syncEventResource(ctx, d, j, f, eventStream[githubapp.IssueEvent]{
		resource: "issue_events",
		fetch: func(ctx context.Context, token, fullName, cursor string, since time.Time) ([]githubapp.IssueEvent, string, error) {
			items, next, err := d.IssueEvents.FetchIssueEventsCursor(ctx, token, fullName, cursor)
			// GitHub lists newest first. Keep timestamp ties across pages, including unsupported events.
			if len(items) > 0 && items[len(items)-1].CreatedAt.Before(since) {
				next = ""
			}
			return items, next, err
		},
		commit: commitIssueEvents,
	})
}

// SyncComments pages through the repository-wide comment listing. Each scan starts from the last converged scan's
// start time (or the activity boundary), so a catch-up lists only comments changed since then. Five minutes of
// overlap absorbs clock skew between this server and GitHub; re-listed comments upsert unchanged.
func (d *Deps) SyncComments(ctx context.Context, j jobs.Job, f jobs.ClaimFence) error {
	if strings.Contains(j.Key, ":parent:") {
		return nil // a per-issue job queued by a pre-00016 worker; the repository stream covers it
	}
	return syncEventResource(ctx, d, j, f, eventStream[githubapp.IssueComment]{
		resource: "comments",
		fetch: func(ctx context.Context, token, fullName, cursor string, since time.Time) ([]githubapp.IssueComment, string, error) {
			return d.Comments.FetchRepoCommentsCursor(ctx, token, fullName, cursor, since)
		},
		commit: commitComments,
	})
}

func syncEventResource[T any](ctx context.Context, d *Deps, job jobs.Job, fence jobs.ClaimFence, stream eventStream[T]) (result error) {
	resource := stream.resource
	repoID, err := parseRepoKey(job.Key)
	if err != nil {
		return jobs.Permanent(err)
	}
	defer func() {
		code, ok := activityFailureCode(result)
		if !ok {
			return
		}
		recordFailureCode(ctx, fence, `UPDATE activity_resources SET last_error_code=$3 WHERE repository_id=$1 AND resource=$2`, repoID, resource, code)
	}()
	var phase, cursor string
	var generation int64
	var since time.Time
	err = d.Pool.QueryRow(ctx, `SELECT phase,cursor,generation,COALESCE(watermark-interval '5 minutes',boundary) FROM activity_resources WHERE repository_id=$1 AND resource=$2`, repoID, resource).Scan(&phase, &cursor, &generation, &since)
	if errors.Is(err, pgx.ErrNoRows) || phase == "current" {
		return nil
	}
	if err != nil {
		return err
	}
	started := d.Clock.Now()
	err = withEvidencePage(ctx, d, job, fence, repoID, func(ctx context.Context, token string, repo githubapp.Repo) (activityPage[T], error) {
		items, next, err := stream.fetch(ctx, token, repo.FullName, cursor, since)
		return activityPage[T]{items: items, next: next}, err
	}, func(tx pgx.Tx, page activityPage[T]) error {
		var storedPhase, storedCursor string
		var storedGeneration int64
		err := tx.QueryRow(ctx, `SELECT phase,cursor,generation FROM activity_resources WHERE repository_id=$1 AND resource=$2 FOR UPDATE`, repoID, resource).Scan(&storedPhase, &storedCursor, &storedGeneration)
		if errors.Is(err, pgx.ErrNoRows) {
			return errRace
		}
		if err != nil {
			return err
		}
		if phase != storedPhase || cursor != storedCursor || generation != storedGeneration {
			return errRace
		}
		ids, err := stream.commit(ctx, tx, repoID, started, page.items)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE activity_resources SET scan_started_at=COALESCE(scan_started_at,$3),current_scan=ARRAY(SELECT DISTINCT x FROM unnest(current_scan || $4::bigint[]) AS x ORDER BY x),last_error_code=NULL WHERE repository_id=$1 AND resource=$2`, repoID, resource, started, ids)
		if err != nil {
			return err
		}
		if page.next != "" {
			_, err = tx.Exec(ctx, `UPDATE activity_resources SET page=page+1,cursor=$3 WHERE repository_id=$1 AND resource=$2`, repoID, resource, page.next)
			return err
		}
		if phase == "backfill" && cursor != "" {
			err = db.New(tx).BeginActivityConfirmation(ctx, db.BeginActivityConfirmationParams{RepositoryID: repoID, Resource: resource})
			return err
		}
		// A catch-up is stable when it repeats the previous scan, or when it fit in one response ($4): the two-scan rule
		// guards against items shifting between pages, which a single page cannot suffer.
		err = db.New(tx).FinishActivityScan(ctx, db.FinishActivityScanParams{RepositoryID: repoID, Resource: resource, SinglePage: cursor == "", FinishedAt: pgtype.Timestamptz{Time: d.Clock.Now(), Valid: true}})
		return err
	})
	if err != nil {
		return err
	}
	return &jobs.Defer{RetryAt: d.Clock.Now(), Reason: "continue"}
}

// commitReleases upserts a page's published releases.
func commitReleases(ctx context.Context, tx pgx.Tx, repoID int64, started time.Time, items []githubapp.Release) ([]int64, error) {
	ids := []int64{}
	for _, v := range items {
		if v.Draft || v.PublishedAt == nil {
			continue
		}
		if v.ID <= 0 || v.CreatedAt.IsZero() || v.PublishedAt.IsZero() {
			return nil, errors.New("invalid release")
		}
		aid, login, kind, err := evidenceActor(v.Author)
		if err != nil {
			return nil, err
		}
		ids = append(ids, v.ID)
		var updated any
		if !v.UpdatedAt.IsZero() {
			updated = v.UpdatedAt
		}
		_, err = tx.Exec(ctx, `INSERT INTO activity_releases(source_id,repository_id,name,tag_name,body,html_url,created_at,updated_at,published_at,observed_at,prerelease,author_id,author_login,author_type) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) ON CONFLICT(source_id) DO UPDATE SET name=EXCLUDED.name,tag_name=EXCLUDED.tag_name,body=EXCLUDED.body,html_url=EXCLUDED.html_url,updated_at=EXCLUDED.updated_at,published_at=EXCLUDED.published_at,observed_at=EXCLUDED.observed_at,prerelease=EXCLUDED.prerelease,author_id=EXCLUDED.author_id,author_login=EXCLUDED.author_login,author_type=EXCLUDED.author_type WHERE activity_releases.repository_id=EXCLUDED.repository_id AND (activity_releases.updated_at IS NULL OR EXCLUDED.updated_at IS NULL OR activity_releases.updated_at<EXCLUDED.updated_at)`, v.ID, repoID, v.Name, v.TagName, v.Body, v.HTMLURL, v.CreatedAt, updated, v.PublishedAt, started, v.Prerelease, aid, login, kind)
		if err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// commitComments upserts a page's issue comments.
func commitComments(ctx context.Context, tx pgx.Tx, repoID int64, started time.Time, items []githubapp.IssueComment) ([]int64, error) {
	ids := []int64{}
	for _, c := range items {
		if c.ID <= 0 || c.IssueNumber <= 0 || c.CreatedAt.IsZero() || c.UpdatedAt.IsZero() {
			return nil, errors.New("invalid comment page")
		}
		aid, login, kind, err := evidenceActor(c.User)
		if err != nil {
			return nil, err
		}
		ids = append(ids, c.ID)
		// The activity_comments tombstone trigger skips a comment a signed webhook deleted.
		_, err = tx.Exec(ctx, `INSERT INTO activity_comments(source_id,repository_id,issue_number,body,html_url,created_at,updated_at,author_id,author_login,author_type) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(source_id) DO UPDATE SET body=EXCLUDED.body,html_url=EXCLUDED.html_url,updated_at=EXCLUDED.updated_at,author_id=EXCLUDED.author_id,author_login=EXCLUDED.author_login,author_type=EXCLUDED.author_type WHERE activity_comments.repository_id=EXCLUDED.repository_id AND activity_comments.updated_at<EXCLUDED.updated_at`, c.ID, repoID, c.IssueNumber, c.Body, c.HTMLURL, c.CreatedAt, c.UpdatedAt, aid, login, kind)
		if err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// commitIssueEvents inserts a page's supported issue events.
func commitIssueEvents(ctx context.Context, tx pgx.Tx, repoID int64, started time.Time, items []githubapp.IssueEvent) ([]int64, error) {
	ids := []int64{}
	for _, v := range items {
		if !supportedIssueEvent(v.Event) {
			continue
		}
		if v.ID <= 0 || v.Issue == nil || v.Issue.ID <= 0 || v.Issue.Number <= 0 || v.CreatedAt.IsZero() {
			return nil, errors.New("invalid issue event")
		}
		aid, login, kind, err := evidenceActor(v.Actor)
		if err != nil {
			return nil, err
		}
		sid, slogin, skind, err := evidenceActor(v.Assignee)
		if err != nil {
			return nil, err
		}
		var label any
		if v.Label != nil {
			label = v.Label.Name
		}
		ids = append(ids, v.ID)
		_, err = tx.Exec(ctx, `INSERT INTO activity_issue_events(source_id,repository_id,issue_id,issue_number,event,url,created_at,observed_at,actor_id,actor_login,actor_type,assignee_id,assignee_login,assignee_type,label) SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15 WHERE NOT EXISTS (SELECT 1 FROM activity_tombstones WHERE resource='issues' AND source_id=$3) ON CONFLICT(source_id) DO NOTHING`, v.ID, repoID, v.Issue.ID, v.Issue.Number, v.Event, v.URL, v.CreatedAt, started, aid, login, kind, sid, slogin, skind, label)
		if err != nil {
			return nil, err
		}
	}
	return ids, nil
}
