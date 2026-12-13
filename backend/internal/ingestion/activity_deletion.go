package ingestion

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/repoorbit/repoorbit/backend/internal/db"
)

// applyDeletion turns a signed, deduplicated deletion delivery into a tombstone plus removal of the stored copy.
// Only issues, issue comments and releases are deletable by signal; everything else is repaired by polling. A
// repository the app never stored has nothing to protect or remove; a stored one is handled whether or not anyone
// still selects it. The tombstone is written even if a follow-up lookup would be unavailable: the signature is the evidence.
func applyDeletion(ctx context.Context, tx pgx.Tx, repoID int64, event, action string, p webhookPayload, now time.Time) (result error) {
	if action != "deleted" {
		return nil
	}
	var resource string
	var id int64
	switch event {
	case "issues":
		resource, id = "issues", p.Issue.ID
	case "issue_comment":
		resource, id = "comments", p.Comment.ID
	case "release":
		resource, id = "releases", p.Release.ID
	default:
		return nil
	}
	if id <= 0 {
		return errWebhookPayload{}
	}
	// Gate on the repository being stored, not on a current selection: deselecting keeps the evidence, so a
	// deletion must still reach it. A repository this app never stored has nothing to remove (and no row for the
	// tombstone to reference).
	var stored bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM repositories WHERE id=$1 AND NOT is_demo)`, repoID).Scan(&stored); err != nil || !stored {
		return err
	}
	exec := func(sql string, args ...any) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	}
	created, err := lockCheckpoints(ctx, tx, repoID, resource, now)
	if err != nil {
		return err
	}
	defer func() {
		if result == nil && len(created) != 0 {
			result = db.New(tx).DeleteTemporaryActivityResources(ctx, db.DeleteTemporaryActivityResourcesParams{RepositoryID: repoID, Resources: created})
		}
	}()
	// Serialize the confirmed issue readback after checkpoint locks.
	if resource == "issues" && p.Issue.Number > 0 {
		if err := LockIssue(ctx, tx, repoID, p.Issue.Number); err != nil {
			return err
		}
	}
	if err := exec(`INSERT INTO activity_tombstones(repository_id,resource,source_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, repoID, resource, id); err != nil {
		return err
	}
	switch resource {
	case "issues":
		if p.Issue.Number <= 0 {
			return errWebhookPayload{}
		}
		if err := db.New(tx).DeleteIssueTimelineChild(ctx, db.DeleteIssueTimelineChildParams{RepositoryID: repoID, ParentID: id}); err != nil {
			return err
		}
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{`DELETE FROM activity_issue_labels WHERE issue_id=$1`, []any{id}},
			{`DELETE FROM activity_issue_assignees WHERE issue_id=$1`, []any{id}},
			{`DELETE FROM activity_issue_events WHERE repository_id=$1 AND issue_id=$2`, []any{repoID, id}},
			{`DELETE FROM activity_comments WHERE repository_id=$1 AND issue_number=$2`, []any{repoID, p.Issue.Number}},
			{`DELETE FROM issue_pull_request_links WHERE repository_id=$1 AND issue_number=$2`, []any{repoID, p.Issue.Number}},
			{`DELETE FROM activity_issues WHERE repository_id=$1 AND source_id=$2`, []any{repoID, id}},
		} {
			if err := exec(stmt.sql, stmt.args...); err != nil {
				return err
			}
		}
		return nil
	case "comments":
		return exec(`DELETE FROM activity_comments WHERE repository_id=$1 AND source_id=$2`, repoID, id)
	default: // releases
		return exec(`DELETE FROM activity_releases WHERE repository_id=$1 AND source_id=$2`, repoID, id)
	}
}

// lockCheckpoints takes the checkpoint rows of every stream that can write the deleted item, before the tombstone is
// written. Sync commits lock their checkpoint FOR UPDATE and only then insert, so waiting here means either their
// insert is committed (and the deletes below remove it) or they see the committed tombstone. Issue and comment
// deletions also bump the comment stream's generation: a comment page fetched before the deletion (which may hold a
// deleted issue's comments, which carry no tombstone of their own) then fails its generation check and is refetched.
// Lock order matches the sync side, stream rows sorted by resource; callers must have finished touching job rows
// first (jobs, then checkpoints).
func lockCheckpoints(ctx context.Context, tx pgx.Tx, repoID int64, resource string, now time.Time) ([]string, error) {
	var streams []string
	switch resource {
	case "issues":
		streams = []string{"comments", "issue_events", "issues"}
	case "comments":
		streams = []string{"comments"}
	case "releases":
		streams = []string{"releases"}
	}
	created, err := ensureAndLockActivityResources(ctx, tx, repoID, streams, now)
	if err != nil {
		return nil, err
	}
	if resource == "releases" {
		return created, nil
	}
	_, err = tx.Exec(ctx, `UPDATE activity_resources SET generation=generation+1 WHERE repository_id=$1 AND resource='comments'`, repoID)
	return created, err
}
