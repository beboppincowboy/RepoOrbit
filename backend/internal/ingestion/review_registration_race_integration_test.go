//go:build integration

package ingestion_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

func TestParentRefreshDuringReviewScanRequestsFollowUp(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "review-race", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	e.gh.SetPullRequests(id, fake.PullRequestFixture{ID: 5, Number: 5, Title: "p", HTMLURL: "https://example.com/5", State: "open", CreatedAt: now, UpdatedAt: now, User: fake.IssueActor{ID: 1, Login: "alice", Type: "User"}})
	if _, err := e.pool.Exec(ctx, `INSERT INTO activity_children(repository_id,resource,parent_id,parent_number,complete,scan_started_at,watermark) VALUES($1,'reviews',5,5,false,$2,$2)`, id, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO jobs(kind,key,state,run_at) VALUES('activity_reviews',$1,'queued',now())`, fmt.Sprintf("repo:%d:parent:5", id)); err != nil {
		t.Fatal(err)
	}
	job := jobs.Job{Key: fmt.Sprintf("repo:%d", id)}
	if _, ok := e.deps.SyncPullRequests(ctx, job, e.fence()).(*jobs.Defer); !ok {
		t.Fatal("pull request scan did not advance")
	}
	var rescan bool
	if err := e.pool.QueryRow(ctx, `SELECT rescan_requested FROM activity_children WHERE repository_id=$1 AND parent_id=5 AND resource='reviews'`, id).Scan(&rescan); err != nil || !rescan {
		t.Fatalf("review follow-up requested=%t err=%v", rescan, err)
	}
}

func TestParentRefreshAfterReviewCommitReopensStaleChild(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "review-commit", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	e.gh.SetPullRequests(id, fake.PullRequestFixture{ID: 5, Number: 5, Title: "p", HTMLURL: "https://example.com/5", State: "open", CreatedAt: now, UpdatedAt: now, User: fake.IssueActor{ID: 1, Login: "alice", Type: "User"}})
	if _, err := e.pool.Exec(ctx, `INSERT INTO activity_children(repository_id,resource,parent_id,parent_number,complete,scan_started_at,watermark) VALUES($1,'reviews',5,5,false,$2,$2)`, id, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("repo:%d:parent:5", id)
	if _, err := e.pool.Exec(ctx, `INSERT INTO jobs(kind,key,state,run_at) VALUES('activity_reviews',$1,'queued',now())`, key); err != nil {
		t.Fatal(err)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `SELECT 1 FROM jobs WHERE kind='activity_reviews' AND key=$1 FOR UPDATE`, key); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.deps.SyncPullRequests(ctx, jobs.Job{Key: fmt.Sprintf("repo:%d", id)}, e.fence()) }()
	for {
		var blocked bool
		err := e.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%INSERT INTO jobs%')`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("parent finished before child commit: %v", err)
		case <-ctx.Done():
			t.Fatal("parent did not wait for child job")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE activity_children SET complete=true,watermark=scan_started_at,scan_started_at=NULL WHERE repository_id=$1 AND resource='reviews' AND parent_id=5`, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Fatal("parent did not advance")
	} else if _, ok := err.(*jobs.Defer); !ok {
		t.Fatal(err)
	}
	var complete bool
	if err := e.pool.QueryRow(ctx, `SELECT complete FROM activity_children WHERE repository_id=$1 AND parent_id=5 AND resource='reviews'`, id).Scan(&complete); err != nil || complete {
		t.Fatalf("stale child complete=%t err=%v", complete, err)
	}
}

func TestFreshReviewChildDoesNotEnqueue(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "fresh-review", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	now := time.Now().UTC().Truncate(time.Second)
	e.gh.SetPullRequests(id, fake.PullRequestFixture{ID: 5, Number: 5, Title: "p", HTMLURL: "https://example.com/5", State: "open", CreatedAt: now, UpdatedAt: now, User: fake.IssueActor{ID: 1, Login: "alice", Type: "User"}})
	if _, err := e.pool.Exec(ctx, `INSERT INTO activity_children(repository_id,resource,parent_id,parent_number,complete,watermark) VALUES($1,'reviews',5,5,true,$2)`, id, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.deps.SyncPullRequests(ctx, jobs.Job{Key: fmt.Sprintf("repo:%d", id)}, e.fence()).(*jobs.Defer); !ok {
		t.Fatal("pull request scan did not advance")
	}
	if _, err := e.pool.Exec(ctx, `UPDATE activity_children SET complete=false,scan_started_at=$2,watermark=$3 WHERE repository_id=$1 AND resource='reviews' AND parent_id=5`, id, now, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE activity_resources SET phase='catchup',previous_scan=NULL WHERE repository_id=$1 AND resource='pull_requests'`, id); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.deps.SyncPullRequests(ctx, jobs.Job{Key: fmt.Sprintf("repo:%d", id)}, e.fence()).(*jobs.Defer); !ok {
		t.Fatal("second pull request scan did not advance")
	}
	var count int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE kind='activity_reviews' AND key=$1`, fmt.Sprintf("repo:%d:parent:5", id)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("fresh child jobs=%d err=%v", count, err)
	}
}
