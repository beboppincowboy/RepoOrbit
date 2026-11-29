//go:build integration

package ingestion_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
)

func TestSyncMetricsCoverEligibleRepositoriesOnly(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	uid := e.signIn("alice")
	selected := e.gh.AddRepo("alice", "selected", false)
	e.store(uid, selected, false)
	ignored := e.gh.AddRepo("alice", "ignored", false)
	e.store(uid, ignored, false)
	exec(`UPDATE selections SET deselected_at = now() WHERE repository_id = $1`, ignored)
	exec(`DELETE FROM activity_resources`)
	for _, repo := range []int64{selected, ignored} {
		exec(`INSERT INTO activity_resources (repository_id, resource, boundary, phase, last_success_at, last_error_code) VALUES
			($1, 'issues', now(), 'current', now() - interval '1 hour', NULL),
			($1, 'comments', now(), 'backfill', NULL, 'rate_limited'),
			($1, 'pull_requests', now(), 'current', NULL, 'pull_requests_disabled')`, repo)
		exec(`INSERT INTO activity_children (repository_id, resource, parent_id, parent_number, complete) VALUES ($1, 'reviews', 1, 1, false), ($1, 'reviews', 2, 2, true)`, repo)
	}
	reg := prometheus.NewRegistry()
	ingestion.RegisterSyncMetrics(reg, e.pool)
	want := `# HELP repoorbit_sync_pending_children Per-item child scans not yet complete.
# TYPE repoorbit_sync_pending_children gauge
repoorbit_sync_pending_children{resource="comments"} 0
repoorbit_sync_pending_children{resource="reviews"} 1
# HELP repoorbit_sync_streams Activity streams by resource, progress state and last failure.
# TYPE repoorbit_sync_streams gauge
repoorbit_sync_streams{failure="none",resource="issues",state="current"} 1
repoorbit_sync_streams{failure="none",resource="pull_requests",state="disabled"} 1
repoorbit_sync_streams{failure="rate_limited",resource="comments",state="backfill"} 1
# HELP repoorbit_sync_streams_never_succeeded Activity streams that have not completed a scan.
# TYPE repoorbit_sync_streams_never_succeeded gauge
repoorbit_sync_streams_never_succeeded{resource="comments"} 1
repoorbit_sync_streams_never_succeeded{resource="issues"} 0
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "repoorbit_sync_pending_children", "repoorbit_sync_streams", "repoorbit_sync_streams_never_succeeded"); err != nil {
		t.Fatal(err)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "repoorbit_sync_oldest_success_age_seconds" {
			continue
		}
		if len(family.Metric) != 1 || family.Metric[0].Gauge.GetValue() < (59*time.Minute).Seconds() {
			t.Fatalf("oldest success age: %v", family.Metric)
		}
		return
	}
	t.Fatal("oldest success age missing")
}
