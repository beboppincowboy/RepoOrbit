//go:build integration

package ingestion

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/testutil"
)

// The metadata job must precede the global fence in both transactions.
func TestMetadataPollAndRepositorySecurityWebhookDoNotDeadlock(t *testing.T) {
	_, pool := testutil.Database(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	selectedRepo(t, pool, 42)
	now := time.Now()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = jobs.Enqueue(ctx, tx, jobs.KindRepoMetadataRefresh, repoKey(42), now); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	pollResult := make(chan error, 1)
	started := false
	deps := WebhookDeps{Pool: pool, Secret: testSecret}
	deps.refresh = func(_ context.Context, tx pgx.Tx, repoID int64) (bool, error) {
		scheduled, err := RequestMetadataRefresh(ctx, tx, repoID, now)
		if err != nil {
			return false, err
		}
		started = true
		go func() {
			pollResult <- (SchedulerDeps{Pool: pool, Rand: func() float64 { return 0 }}).pollMetadata(ctx, now)
		}()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			var blocked bool
			err = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%name: UpsertJob%' AND cardinality(pg_blocking_pids(pid)) > 0)`).Scan(&blocked)
			if err != nil {
				return false, err
			}
			if blocked {
				return scheduled, nil
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return false, fmt.Errorf("metadata poll did not block on job: %w", ctx.Err())
			}
		}
	}
	h := WebhookHandler(deps)
	w := post(h, testSecret, "repository", "metadata-poll-privatized", `{"action":"privatized","repository":{"id":42}}`, "")
	if w.Code != 200 {
		t.Errorf("webhook status = %d, body %s", w.Code, w.Body.String())
	}
	if started {
		select {
		case err := <-pollResult:
			if err != nil {
				t.Errorf("metadata poll: %v", err)
			}
		case <-ctx.Done():
			t.Errorf("metadata poll did not finish: %v", ctx.Err())
		}
	}
	if t.Failed() {
		return
	}
	var private bool
	var epoch int64
	if err := pool.QueryRow(ctx, `SELECT r.is_private, f.epoch FROM repositories r JOIN access_fences f ON f.scope='global' AND f.subject_id=0 WHERE r.id=42`).Scan(&private, &epoch); err != nil {
		t.Fatal(err)
	}
	if !private || epoch != 2 {
		t.Fatalf("private=%v global epoch=%d, want true and 2", private, epoch)
	}
	if n := count(t, pool, "webhook_deliveries WHERE delivery_id='metadata-poll-privatized'"); n != 1 {
		t.Fatalf("deliveries=%d, want 1", n)
	}
	if n := count(t, pool, "jobs WHERE kind='activity_cleanup' AND key='repo:42'"); n != 1 {
		t.Fatalf("cleanup jobs=%d, want 1", n)
	}
}
