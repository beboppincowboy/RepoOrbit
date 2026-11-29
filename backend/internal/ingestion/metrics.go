package ingestion

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/repoorbit/repoorbit/backend/internal/db"
)

// syncMetrics reports how far synchronization has got and how stale it is, read from PostgreSQL on each scrape.
type syncMetrics struct {
	pool                                *pgxpool.Pool
	streams, never, oldest, pendingKids *prometheus.Desc
}

// RegisterSyncMetrics adds sync coverage and lag gauges for eligible repositories to reg.
func RegisterSyncMetrics(reg prometheus.Registerer, pool *pgxpool.Pool) {
	reg.MustRegister(&syncMetrics{
		pool:        pool,
		streams:     prometheus.NewDesc("repoorbit_sync_streams", "Activity streams by resource, progress state and last failure.", []string{"resource", "state", "failure"}, nil),
		never:       prometheus.NewDesc("repoorbit_sync_streams_never_succeeded", "Activity streams that have not completed a scan.", []string{"resource"}, nil),
		oldest:      prometheus.NewDesc("repoorbit_sync_oldest_success_age_seconds", "Age of the stalest completed scan; absent until one completes.", []string{"resource"}, nil),
		pendingKids: prometheus.NewDesc("repoorbit_sync_pending_children", "Per-item child scans not yet complete.", []string{"resource"}, nil),
	})
}

func (m *syncMetrics) Describe(ch chan<- *prometheus.Desc) {
	ch <- m.streams
	ch <- m.never
	ch <- m.oldest
	ch <- m.pendingKids
}

// syncFailure bounds a stored error code to the fixed set used as a label.
func syncFailure(code string) string {
	switch code {
	case "", CodePullRequestsDisabled: // a disabled stream is a state, not a failure
		return "none"
	case CodeNoCredential, CodeRateLimited, CodeUnverified, CodeAccessMoved, CodeUpstream, CodePermissionDenied:
		return code
	default:
		return "other"
	}
}

func (m *syncMetrics) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q := db.New(m.pool)
	rows, err := q.SyncStreamMetrics(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(m.streams, errors.New("sync metrics unavailable"))
		return
	}
	children, err := q.SyncPendingChildMetrics(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(m.pendingKids, errors.New("sync metrics unavailable"))
		return
	}
	type series struct{ resource, state, failure string }
	streams := map[series]int64{}
	never := map[string]int64{}
	oldest := map[string]float64{}
	for _, row := range rows {
		switch row.Resource {
		case "issues", "pull_requests", "releases", "issue_events", "comments", "actions", "deployments":
		default:
			continue
		}
		// Distinct stored codes can share one bounded label, so rows are summed before emitting.
		streams[series{row.Resource, row.State, syncFailure(row.ErrorCode)}] += row.Streams
		if row.State == "disabled" {
			continue // nothing to wait for
		}
		never[row.Resource] += row.NeverSucceeded
		if row.Streams > row.NeverSucceeded {
			oldest[row.Resource] = max(oldest[row.Resource], row.OldestSuccessAgeSeconds)
		}
	}
	for s, n := range streams {
		ch <- prometheus.MustNewConstMetric(m.streams, prometheus.GaugeValue, float64(n), s.resource, s.state, s.failure)
	}
	for resource, n := range never {
		ch <- prometheus.MustNewConstMetric(m.never, prometheus.GaugeValue, float64(n), resource)
	}
	for resource, age := range oldest {
		ch <- prometheus.MustNewConstMetric(m.oldest, prometheus.GaugeValue, age, resource)
	}
	pending := map[string]int64{"reviews": 0, "comments": 0}
	for _, row := range children {
		if _, known := pending[row.Resource]; known {
			pending[row.Resource] = row.Pending
		}
	}
	for resource, n := range pending {
		ch <- prometheus.MustNewConstMetric(m.pendingKids, prometheus.GaugeValue, float64(n), resource)
	}
}
