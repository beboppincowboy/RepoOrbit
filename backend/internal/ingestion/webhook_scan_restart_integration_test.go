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
	"sync"
	"testing"
	"time"

	"github.com/repoorbit/repoorbit/backend/internal/githubapp/fake"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
)

func TestWebhookRestartsActiveIssueScan(t *testing.T) {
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
			if count > 1 {
				if _, ok := e.deps.SyncIssues(ctx, job, e.fence()).(*jobs.Defer); !ok {
					t.Fatal("first page did not advance")
				}
			}
			secret := []byte("test-secret")
			handler := ingestion.WebhookHandler(ingestion.WebhookDeps{Pool: e.pool, Secret: secret})
			var once sync.Once
			fence := txFence{pool: e.pool, before: func() {
				once.Do(func() {
					issues[0].Title = "after"
					issues[0].UpdatedAt = now.Add(time.Second)
					e.gh.SetIssues(repoID, issues...)
					body := fmt.Sprintf(`{"action":"edited","repository":{"id":%d}}`, repoID)
					signature := hmac.New(sha256.New, secret)
					_, _ = signature.Write([]byte(body))
					req := httptest.NewRequest(http.MethodPost, "/webhooks/github", strings.NewReader(body))
					req.Header.Set("X-GitHub-Event", "issues")
					req.Header.Set("X-GitHub-Delivery", "during-scan")
					req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(signature.Sum(nil)))
					resp := httptest.NewRecorder()
					handler.ServeHTTP(resp, req)
					if resp.Code != http.StatusOK {
						t.Fatalf("webhook returned %d: %s", resp.Code, resp.Body.String())
					}
				})
			}}
			err := e.deps.SyncIssues(ctx, job, fence)
			if deferred, ok := err.(*jobs.Defer); !ok || deferred.Reason != ingestion.CodeAccessMoved {
				t.Fatalf("stale in-flight page was not fenced: %v", err)
			}
			var cursor string
			var page int
			if err := e.pool.QueryRow(ctx, `SELECT cursor,page FROM activity_resources WHERE repository_id=$1 AND resource='issues'`, repoID).Scan(&cursor, &page); err != nil || cursor != "" || page != 1 {
				t.Fatalf("scan was not restarted: cursor=%q page=%d err=%v", cursor, page, err)
			}
			drain(t, func() error { return e.deps.SyncIssues(ctx, job, e.fence()) })
			var title string
			if err := e.pool.QueryRow(ctx, `SELECT title FROM activity_issues WHERE repository_id=$1 AND source_id=1`, repoID).Scan(&title); err != nil || title != "after" {
				t.Fatalf("webhook change lost: title=%q err=%v", title, err)
			}
		})
	}
}
