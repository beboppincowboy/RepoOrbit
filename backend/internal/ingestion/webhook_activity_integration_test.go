//go:build integration

package ingestion

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/testutil"
)

func selectedRepo(t *testing.T, pool *pgxpool.Pool, repoID int64) {
	t.Helper()
	ctx := context.Background()
	var uid int64
	if err := pool.QueryRow(ctx, `INSERT INTO users (github_id, login, access_token_enc, refresh_token_enc) VALUES ($1,'u','\x01','\x02') RETURNING id`, repoID+1000).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		fmt.Sprintf(`INSERT INTO repositories (id, name, description) VALUES (%d, 'o/r', '')`, repoID),
		fmt.Sprintf(`INSERT INTO selections (user_id, repository_id, source, selected_at) VALUES (%d, %d, 'owned', now())`, uid, repoID),
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}

// Signed comment and release deliveries reopen caught-up streams exactly once and, without a metadata refresh,
// leave unselected repositories untouched.
func TestActivityEventsSignalCaughtUpStreamsOnce(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	tx, _ := pool.Begin(ctx)
	if err := RequestActivity(ctx, tx, 42, time.Now()); err != nil {
		t.Fatal(err)
	}
	tx.Commit(ctx)
	if _, err := pool.Exec(ctx, `UPDATE activity_resources SET phase='current'; UPDATE jobs SET state='queued'`); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	body := `{"action":"edited","repository":{"id":42},"comment":{"id":9}}`
	for i := 0; i < 2; i++ {
		if w := post(h, testSecret, "issue_comment", "d-1", body, ""); w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
	}
	var reopened int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_resources WHERE phase='catchup' AND generation=1 AND resource='comments'`).Scan(&reopened); err != nil || reopened != 1 {
		t.Fatalf("reopened %d (%v), want comments once", reopened, err)
	}
	if n := count(t, pool, "activity_resources WHERE phase='current' AND generation=0"); n != 6 {
		t.Fatalf("unrelated streams = %d, want 6", n)
	}
	if n := count(t, pool, "jobs WHERE kind='repo_metadata_refresh'"); n != 0 {
		t.Fatalf("%d metadata refreshes for an activity-only event", n)
	}
	// A repeated delivery id must not reopen anything even once the streams are caught up again.
	if _, err := pool.Exec(ctx, `UPDATE activity_resources SET phase='current'`); err != nil {
		t.Fatal(err)
	}
	if w := post(h, testSecret, "issue_comment", "d-1", body, ""); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if n := count(t, pool, "activity_resources WHERE phase='current' AND generation=1"); n != 1 {
		t.Fatalf("repeated delivery reopened streams (%d still current, want 1)", n)
	}
	if w := post(h, testSecret, "release", "d-2", `{"action":"published","repository":{"id":99},"release":{"id":1}}`, ""); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if n := count(t, pool, "activity_resources WHERE repository_id=99"); n != 0 {
		t.Fatalf("unselected repository scheduled %d streams", n)
	}
}

func TestDeliveryWebhookSchedulesOnlyItsStream(t *testing.T) {
	for _, tc := range []struct{ event, resource string }{
		{"workflow_run", "actions"},
		{"workflow_job", "actions"},
		{"deployment_status", "deployments"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			_, pool := testutil.Database(t)
			ctx := context.Background()
			selectedRepo(t, pool, 42)
			h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
			deliver := func(id string, repoID int) {
				t.Helper()
				if w := post(h, testSecret, tc.event, id, fmt.Sprintf(`{"repository":{"id":%d}}`, repoID), ""); w.Code != 200 {
					t.Fatalf("%s status %d", id, w.Code)
				}
			}
			onlyJob := fmt.Sprintf("jobs WHERE key='repo:42' AND kind='activity_%s'", tc.resource)
			// A repository with no streams yet gets only this one.
			deliver("first", 42)
			deliver("unselected", 99)
			if all, one := count(t, pool, "jobs"), count(t, pool, onlyJob); all != 1 || one != 1 {
				t.Fatalf("jobs = %d (matching %d), want only activity_%s", all, one, tc.resource)
			}
			if n := count(t, pool, "activity_resources"); n != 1 {
				t.Fatalf("resources = %d, want 1", n)
			}
			// With every stream caught up, only the matching one reopens.
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := RequestActivity(ctx, tx, 42, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `UPDATE activity_resources SET phase='current'; DELETE FROM jobs`); err != nil {
				t.Fatal(err)
			}
			deliver("reopen", 42)
			if all, one := count(t, pool, "jobs"), count(t, pool, onlyJob); all != 1 || one != 1 {
				t.Fatalf("reopen jobs = %d (matching %d), want only activity_%s", all, one, tc.resource)
			}
			if n := count(t, pool, fmt.Sprintf("activity_resources WHERE phase='catchup' AND resource='%s'", tc.resource)); n != 1 {
				t.Fatalf("matching stream not reopened")
			}
			if n := count(t, pool, "activity_resources WHERE phase='current'"); n != 6 {
				t.Fatalf("untouched streams = %d, want 6", n)
			}
		})
	}
}

// A signed deletion removes the stored copy and a stale page can never bring it back; an unselected repository stores nothing.
func TestSignedDeletionTombstonesAndBlocksResurrection(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	if _, err := pool.Exec(ctx, `INSERT INTO activity_releases(source_id,repository_id,name,tag_name,body,html_url,created_at,published_at,observed_at,prerelease) VALUES (7,42,'n','v1','','u',now(),now(),now(),false)`); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	if w := post(h, testSecret, "release", "del-1", `{"action":"deleted","repository":{"id":42},"release":{"id":7}}`, ""); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if n := count(t, pool, "activity_releases"); n != 0 {
		t.Fatalf("%d releases remain", n)
	}
	// A stale page replays the deleted release.
	if _, err := pool.Exec(ctx, `INSERT INTO activity_releases(source_id,repository_id,name,tag_name,body,html_url,created_at,published_at,observed_at,prerelease) VALUES (7,42,'n','v1','','u',now(),now(),now(),false)`); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "activity_releases"); n != 0 {
		t.Fatal("tombstoned release was resurrected")
	}
	if w := post(h, testSecret, "release", "del-2", `{"action":"deleted","repository":{"id":50},"release":{"id":8}}`, ""); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if n := count(t, pool, "activity_tombstones"); n != 1 {
		t.Fatalf("%d tombstones, want only the selected repository's", n)
	}
}

// Deselecting leaves the stored evidence behind, so a signed deletion must still remove it and tombstone the id;
// otherwise reselecting would serve a copy GitHub no longer has.
func TestSignedDeletionAppliesToDeselectedRepositoryWithStoredEvidence(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	if _, err := pool.Exec(ctx, `INSERT INTO activity_releases(source_id,repository_id,name,tag_name,body,html_url,created_at,published_at,observed_at,prerelease) VALUES (7,42,'n','v1','','u',now(),now(),now(),false);
UPDATE selections SET deselected_at=now() WHERE repository_id=42`); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	if w := post(h, testSecret, "release", "del-ds", `{"action":"deleted","repository":{"id":42},"release":{"id":7}}`, ""); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	if n := count(t, pool, "activity_releases"); n != 0 {
		t.Fatalf("%d releases remain for a deselected repository", n)
	}
	if n := count(t, pool, "activity_tombstones WHERE repository_id=42"); n != 1 {
		t.Fatalf("%d tombstones, want 1", n)
	}
	if n := count(t, pool, "jobs WHERE key='repo:42' AND kind LIKE 'activity_%'"); n != 0 {
		t.Fatalf("deselected repository scheduled %d activity jobs", n)
	}
}

// Deleting an issue removes its comments, events and child-history work, and the issue cannot be re-imported.
func TestSignedIssueDeletionRemovesDependents(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	for _, q := range []string{
		`INSERT INTO activity_issues(source_id,repository_id,number,title,state,html_url,created_at,updated_at,author_id,author_login,author_type) VALUES (5,42,3,'t','open','u',now(),now(),1,'a','User')`,
		`INSERT INTO activity_comments(source_id,repository_id,issue_number,body,html_url,created_at,updated_at) VALUES (6,42,3,'b','u',now(),now())`,
		`INSERT INTO activity_issue_events(source_id,repository_id,issue_id,issue_number,event,url,created_at,observed_at) VALUES (7,42,5,3,'closed','u',now(),now())`,
		`INSERT INTO issue_pull_request_links(repository_id,issue_number,pull_request_number,source,created_at) VALUES(42,3,8,'cross-referenced',now())`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	if w := post(h, testSecret, "issues", "del-i", `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`, ""); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	for _, table := range []string{"activity_issues", "activity_comments", "activity_issue_events", "issue_pull_request_links"} {
		if n := count(t, pool, table); n != 0 {
			t.Errorf("%s has %d rows", table, n)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO activity_issues(source_id,repository_id,number,title,state,html_url,created_at,updated_at,author_id,author_login,author_type) VALUES (5,42,3,'t','open','u',now(),now(),1,'a','User')`); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, "activity_issues"); n != 0 {
		t.Fatal("deleted issue was resurrected")
	}
}

// waitForLockWait blocks until some other backend is waiting on a lock, or the timeout passes.
func waitForLockWait(t *testing.T, pool *pgxpool.Pool, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var waiting int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// A deletion that arrives while a sync commit is inserting the same release (checkpoint row locked, insert not yet
// visible) must wait for that commit and then remove the row: otherwise the row survives next to its tombstone.
func TestSignedDeletionSerializesWithInFlightSyncCommit(t *testing.T) {
	cases := []struct {
		name, resource, event, payload, insert string
	}{
		{"release", "releases", "release", `{"action":"deleted","repository":{"id":42},"release":{"id":7}}`,
			`INSERT INTO activity_releases(source_id,repository_id,name,tag_name,body,html_url,created_at,published_at,observed_at,prerelease) VALUES (7,42,'n','v1','','u',now(),now(),now(),false)`},
		{"issue event", "issue_events", "issues", `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`,
			`INSERT INTO activity_issue_events(source_id,repository_id,issue_id,issue_number,event,url,created_at,observed_at) VALUES (9,42,5,3,'closed','u',now(),now())`},
		{"comment", "comments", "issue_comment", `{"action":"deleted","repository":{"id":42},"issue":{"number":3},"comment":{"id":6}}`,
			`INSERT INTO activity_comments(source_id,repository_id,issue_number,body,html_url,created_at,updated_at) VALUES (6,42,3,'b','u',now(),now())`},
		{"comment on deleted issue", "comments", "issues", `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`,
			`INSERT INTO activity_comments(source_id,repository_id,issue_number,body,html_url,created_at,updated_at) VALUES (6,42,3,'b','u',now(),now())`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, pool := testutil.Database(t)
			ctx := context.Background()
			selectedRepo(t, pool, 42)
			tx, _ := pool.Begin(ctx)
			if err := RequestActivity(ctx, tx, 42, time.Now()); err != nil {
				t.Fatal(err)
			}
			tx.Commit(ctx)
			// The sync side: checkpoint row locked FOR UPDATE, tombstone check (none yet), insert, commit pending.
			sync, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer sync.Rollback(ctx)
			if _, err = sync.Exec(ctx, `SELECT 1 FROM activity_resources WHERE repository_id=42 AND resource=$1 FOR UPDATE`, tc.resource); err != nil {
				t.Fatal(err)
			}
			if _, err = sync.Exec(ctx, tc.insert); err != nil {
				t.Fatal(err)
			}
			h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
			done := make(chan int, 1)
			go func() { done <- post(h, testSecret, tc.event, "del-race", tc.payload, "").Code }()
			if !waitForLockWait(t, pool, 3*time.Second) {
				t.Log("deletion did not wait for the in-flight sync commit")
			}
			if err = sync.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if code := <-done; code != 200 {
				t.Fatalf("status %d", code)
			}
			if n := count(t, pool, "activity_tombstones WHERE repository_id=42"); n != 1 {
				t.Fatalf("%d tombstones, want 1", n)
			}
			for _, table := range []string{"activity_releases", "activity_issue_events", "activity_comments"} {
				if n := count(t, pool, table); n != 0 {
					t.Fatalf("%s has %d rows next to the tombstone", table, n)
				}
			}
			// A comment page fetched before the deletion but committed after it fails its generation check and refetches.
			if tc.resource == "comments" {
				if n := count(t, pool, "activity_resources WHERE repository_id=42 AND resource='comments' AND generation>0"); n != 1 {
					t.Fatal("deletion did not invalidate in-flight comment pages")
				}
			}
		})
	}
}

// An issue-write readback projects GitHub's confirmed copy under the per-issue lock (LockIssue), with no checkpoint
// lock. A signed deletion must serialize with it too, or each misses the other's uncommitted write and the deleted
// issue is stored again next to its tombstone.
func TestSignedDeletionSerializesWithInFlightConfirmedProjection(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	write, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer write.Rollback(ctx)
	now := time.Now()
	if err = LockIssue(ctx, write, 42, 3); err != nil {
		t.Fatal(err)
	}
	if err = ProjectConfirmedIssue(ctx, write, 42, githubapp.Issue{ID: 5, Number: 3, Title: "t", State: "open", HTMLURL: "u", CreatedAt: now, UpdatedAt: now,
		User: &githubapp.IssueUser{ID: 1, Login: "a", Type: "User"}}); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	done := make(chan int, 1)
	go func() {
		done <- post(h, testSecret, "issues", "del-write", `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`, "").Code
	}()
	if !waitForLockWait(t, pool, 3*time.Second) {
		t.Log("deletion did not wait for the in-flight readback projection")
	}
	if err = write.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 200 {
		t.Fatalf("status %d", code)
	}
	if n := count(t, pool, "activity_issues"); n != 0 {
		t.Fatalf("%d issues stored next to the tombstone", n)
	}
}

func TestWebhookRoutesOnlyAffectedStreams(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = RequestActivity(ctx, tx, 42, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	for _, tc := range []struct{ event, action, expected string }{
		{"release", "published", "releases"}, {"issue_comment", "edited", "comments"},
		{"issues", "opened", "issue_events,issues"}, {"pull_request", "opened", "pull_requests"},
		{"workflow_run", "completed", "actions"}, {"workflow_job", "completed", "actions"},
		{"deployment_status", "created", "deployments"}, {"repository", "edited", ""},
		{"repository", "renamed", ""}, {"pull_request_review_comment", "created", ""},
	} {
		t.Run(tc.event+"_"+tc.action, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `UPDATE activity_resources SET phase='current', generation=0`); err != nil {
				t.Fatal(err)
			}
			payload := fmt.Sprintf(`{"action":%q,"repository":{"id":42}}`, tc.action)
			if w := post(h, testSecret, tc.event, tc.event+tc.action, payload, ""); w.Code != 200 {
				t.Fatalf("status %d", w.Code)
			}
			var got string
			if err := pool.QueryRow(ctx, `SELECT COALESCE(string_agg(resource, ',' ORDER BY resource), '') FROM activity_resources WHERE phase='catchup' AND generation=1`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.expected {
				t.Fatalf("reopened %q, want %q", got, tc.expected)
			}
		})
	}
}

func TestReviewWebhookReopensTrackedChildOrPullRequests(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = RequestActivity(ctx, tx, 42, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE activity_resources SET phase='current'; INSERT INTO activity_children(repository_id,resource,parent_id,parent_number,complete) VALUES(42,'reviews',101,3,true)`); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	if w := post(h, testSecret, "pull_request_review", "tracked", `{"action":"submitted","repository":{"id":42},"pull_request":{"id":101}}`, ""); w.Code != 200 {
		t.Fatalf("tracked status %d", w.Code)
	}
	if n := count(t, pool, "activity_children WHERE parent_id=101 AND NOT complete AND generation=1"); n != 1 {
		t.Fatal("tracked review child not reopened")
	}
	if n := count(t, pool, "jobs WHERE kind='activity_reviews' AND key='repo:42:parent:101'"); n != 1 {
		t.Fatal("review job not scheduled")
	}
	if n := count(t, pool, "activity_resources WHERE phase='catchup'"); n != 0 {
		t.Fatalf("tracked review reopened %d parent streams", n)
	}
	if w := post(h, testSecret, "pull_request_review", "unknown", `{"action":"submitted","repository":{"id":42},"pull_request":{"id":102}}`, ""); w.Code != 200 {
		t.Fatalf("unknown status %d", w.Code)
	}
	if n := count(t, pool, "activity_resources WHERE resource='pull_requests' AND phase='catchup'"); n != 1 {
		t.Fatal("untracked review did not reopen pull requests")
	}
	if n := count(t, pool, "activity_resources WHERE resource<>'pull_requests' AND phase='catchup'"); n != 0 {
		t.Fatalf("unknown review reopened %d unrelated streams", n)
	}
}

func TestConcurrentIssueDeletionAndFullActivitySignal(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%v", existing), func(t *testing.T) {
			_, pool := testutil.Database(t)
			selectedRepo(t, pool, 42)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if existing {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err = RequestActivity(ctx, tx, 42, time.Now()); err != nil {
					t.Fatal(err)
				}
				if err = tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
			for i := 0; i < 5; i++ {
				start := make(chan struct{})
				done := make(chan error, 2)
				go func() {
					<-start
					tx, err := pool.Begin(ctx)
					if err != nil {
						done <- err
						return
					}
					defer tx.Rollback(ctx)
					_, err = SignalActivity(ctx, tx, 42, time.Now())
					if err == nil {
						err = tx.Commit(ctx)
					}
					done <- err
				}()
				go func(i int) {
					<-start
					w := post(h, testSecret, "issues", fmt.Sprintf("delete-%d", i), `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`, "")
					if w.Code != 200 {
						done <- fmt.Errorf("webhook status %d", w.Code)
						return
					}
					done <- nil
				}(i)
				close(start)
				for j := 0; j < 2; j++ {
					select {
					case err := <-done:
						if err != nil {
							t.Fatal(err)
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
			}
		})
	}
}

func TestIssueDeletionSerializesWithNewCommentsCheckpoint(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	creator, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer creator.Rollback(ctx)
	if _, err = creator.Exec(ctx, `INSERT INTO activity_resources(repository_id,resource,boundary) VALUES(42,'comments',now())`); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret})
	done := make(chan int, 1)
	go func() {
		done <- post(h, testSecret, "issues", "new-comments", `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`, "").Code
	}()
	if !waitForLockWait(t, pool, 3*time.Second) {
		t.Error("deletion did not wait for the new comments checkpoint")
	}
	if err = creator.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if code := <-done; code != 200 {
		t.Fatalf("status %d", code)
	}
	if n := count(t, pool, "activity_resources WHERE repository_id=42 AND resource='comments' AND generation>0"); n != 1 {
		t.Fatal("deletion did not invalidate the concurrently created comments checkpoint")
	}
}

func TestDeletionBeforeSelectionDoesNotSetBackfillBoundary(t *testing.T) {
	for _, tc := range []struct{ event, payload, stream string }{
		{"issues", `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`, "issues"},
		{"issue_comment", `{"action":"deleted","repository":{"id":42},"comment":{"id":6}}`, "comments"},
		{"release", `{"action":"deleted","repository":{"id":42},"release":{"id":7}}`, "releases"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			_, pool := testutil.Database(t)
			ctx := context.Background()
			selectedRepo(t, pool, 42)
			if _, err := pool.Exec(ctx, `UPDATE selections SET deselected_at=now() WHERE repository_id=42`); err != nil {
				t.Fatal(err)
			}
			deletionAt := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
			h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret, Clock: &fakeClock{now: deletionAt}})
			if w := post(h, testSecret, tc.event, "pre-selection", tc.payload, ""); w.Code != 200 {
				t.Fatalf("status %d", w.Code)
			}
			if n := count(t, pool, "activity_tombstones WHERE repository_id=42"); n != 1 {
				t.Fatalf("tombstones=%d", n)
			}
			if n := count(t, pool, "jobs WHERE key='repo:42'"); n != 0 {
				t.Fatalf("jobs=%d for unselected repository", n)
			}
			if _, err := pool.Exec(ctx, `UPDATE selections SET deselected_at=NULL WHERE repository_id=42`); err != nil {
				t.Fatal(err)
			}
			selectedAt := deletionAt.Add(180 * 24 * time.Hour)
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err = RequestActivity(ctx, tx, 42, selectedAt); err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var boundary time.Time
			if err := pool.QueryRow(ctx, `SELECT boundary FROM activity_resources WHERE repository_id=42 AND resource=$1`, tc.stream).Scan(&boundary); err != nil {
				t.Fatal(err)
			}
			if want := selectedAt.Add(-90 * 24 * time.Hour); !boundary.Equal(want) {
				t.Fatalf("boundary=%s, want selection boundary %s", boundary, want)
			}
		})
	}
}

func TestDeselectedDeletionPreservesExistingBackfillBoundary(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	selectedAt := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = RequestActivity(ctx, tx, 42, selectedAt); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM jobs; UPDATE selections SET deselected_at=now() WHERE repository_id=42`); err != nil {
		t.Fatal(err)
	}
	h := WebhookHandler(WebhookDeps{Pool: pool, Secret: testSecret, Clock: &fakeClock{now: selectedAt.Add(180 * 24 * time.Hour)}})
	if w := post(h, testSecret, "issues", "previously-selected", `{"action":"deleted","repository":{"id":42},"issue":{"id":5,"number":3}}`, ""); w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_resources WHERE repository_id=42 AND boundary=$1`, selectedAt.Add(-90*24*time.Hour)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 7 {
		t.Fatalf("resources preserving original boundary=%d, want 7", n)
	}
}

func TestSelectionWaitsForDeletedTemporaryCheckpoints(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx := context.Background()
	selectedRepo(t, pool, 42)
	if _, err := pool.Exec(ctx, `UPDATE selections SET deselected_at=now() WHERE repository_id=42`); err != nil {
		t.Fatal(err)
	}
	deletionAt := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	deletion, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer deletion.Rollback(ctx)
	var payload webhookPayload
	payload.Issue.ID, payload.Issue.Number = 5, 3
	if err := applyDeletion(ctx, deletion, 42, "issues", "deleted", payload, deletionAt); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE selections SET deselected_at=NULL WHERE repository_id=42`); err != nil {
		t.Fatal(err)
	}
	selectedAt := deletionAt.Add(180 * 24 * time.Hour)
	done := make(chan error, 1)
	go func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer tx.Rollback(ctx)
		if err = RequestActivity(ctx, tx, 42, selectedAt); err == nil {
			err = tx.Commit(ctx)
		}
		done <- err
	}()
	if !waitForLockWait(t, pool, 3*time.Second) {
		t.Error("selection did not wait for the deletion transaction")
	}
	if err := deletion.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var countAtBoundary int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM activity_resources WHERE repository_id=42 AND boundary=$1`, selectedAt.Add(-90*24*time.Hour)).Scan(&countAtBoundary); err != nil {
		t.Fatal(err)
	}
	if countAtBoundary != 7 {
		t.Fatalf("resources with selection boundary=%d, want 7", countAtBoundary)
	}
}
