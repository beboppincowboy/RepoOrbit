//go:build integration

package ingestion_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

func TestWebhookDuringScanPreservesProgressAndReplays(t *testing.T) {
	for _, count := range []int{1, 101} {
		t.Run(fmt.Sprintf("%d_issues", count), func(t *testing.T) {
			e := setup(t)
			ctx := context.Background()
			uid := e.signIn("alice")
			repoID := e.gh.AddRepo("alice", "restart", false)
			e.store(uid, repoID, false)
			signalActivity(t, e, repoID, true)
			now := time.Now().UTC().Truncate(time.Second)
			actor := fake.IssueActor{ID: 1, Login: "alice", Type: "User"}
			issues := make([]fake.IssueFixture, count)
			for i := range issues {
				issues[i] = fake.IssueFixture{ID: int64(i + 1), Number: int64(i + 1), Title: "before", State: "open", CreatedAt: now, UpdatedAt: now, User: actor}
			}
			e.gh.SetIssues(repoID, issues...)
			job := jobs.Job{Key: fmt.Sprintf("repo:%d", repoID)}
			secret := []byte("test-secret")
			handler := ingestion.WebhookHandler(ingestion.WebhookDeps{Pool: e.pool, Secret: secret})
			delivery := 0
			fence := txFence{pool: e.pool, before: func() {
				delivery++
				issues[0].Title = "after"
				issues[0].UpdatedAt = now.Add(time.Second)
				e.gh.SetIssues(repoID, issues...)
				body := fmt.Sprintf(`{"action":"edited","repository":{"id":%d}}`, repoID)
				postDuringScan(t, handler, secret, "issues", delivery, body)
			}}
			for page := 1; page <= (count+99)/100; page++ {
				err := e.deps.SyncIssues(ctx, job, fence)
				if deferred, ok := err.(*jobs.Defer); !ok || deferred.Reason != "continue" {
					t.Fatalf("webhook interrupted page %d: %v", page, err)
				}
			}
			var stored int
			if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM activity_issues WHERE repository_id=$1`, repoID).Scan(&stored); err != nil || stored != count {
				t.Fatalf("first traversal stored %d of %d issues: %v", stored, count, err)
			}
			drain(t, func() error { return e.deps.SyncIssues(ctx, job, e.fence()) })
			var title string
			if err := e.pool.QueryRow(ctx, `SELECT title FROM activity_issues WHERE repository_id=$1 AND source_id=1`, repoID).Scan(&title); err != nil || title != "after" {
				t.Fatalf("webhook change lost: title=%q err=%v", title, err)
			}
		})
	}
}

func postDuringScan(t *testing.T, handler http.Handler, secret []byte, event string, delivery int, body string) {
	t.Helper()
	signature := hmac.New(sha256.New, secret)
	_, _ = signature.Write([]byte(body))
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("%s-%d", event, delivery))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
	}
}

func TestWebhookBurstCoalescesActionsAndReviewCatchup(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	uid := e.signIn("alice")
	id := e.gh.AddRepo("alice", "burst", false)
	e.store(uid, id, false)
	signalActivity(t, e, id, true)
	if _, err := e.pool.Exec(ctx, `INSERT INTO activity_children(repository_id,resource,parent_id,parent_number) VALUES($1,'reviews',101,3)`, id); err != nil {
		t.Fatal(err)
	}
	secret := []byte("test-secret")
	handler := ingestion.WebhookHandler(ingestion.WebhookDeps{Pool: e.pool, Secret: secret})
	for _, tc := range []struct {
		event, endpoint, key string
		run                  func(context.Context, jobs.Job, jobs.ClaimFence) error
	}{
		{"workflow_job", "/actions/workflows", fmt.Sprintf("repo:%d", id), e.deps.SyncActions},
		{"pull_request_review", "/pulls/3/reviews", fmt.Sprintf("repo:%d:parent:101", id), e.deps.SyncReviews},
	} {
		t.Run(tc.event, func(t *testing.T) {
			job := jobs.Job{Key: tc.key}
			body := fmt.Sprintf(`{"action":"submitted","repository":{"id":%d},"pull_request":{"id":101}}`, id)
			fence := txFence{pool: e.pool, before: func() {
				for i := 0; i < 3; i++ {
					postDuringScan(t, handler, secret, tc.event, i, body)
				}
			}}
			if d, ok := tc.run(ctx, job, fence).(*jobs.Defer); !ok || d.Reason != "continue" {
				t.Fatalf("webhooks interrupted %s", tc.event)
			}
			drain(t, func() error { return tc.run(ctx, job, e.fence()) })
			if hits := e.gh.Hits("/repos/alice/burst" + tc.endpoint); hits != 2 {
				t.Fatalf("%s requested %d times, want one scan plus one replay", tc.endpoint, hits)
			}
		})
	}
}
