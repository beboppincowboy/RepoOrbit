package jobs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestMetricsBoundKindsAndOutcomes(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry(), nil)
	m.claim(Kind("secret"))
	m.finish(Kind("secret"), "lease_lost", time.Second)
	if got := testutil.ToFloat64(m.claims.WithLabelValues("other")); got != 1 {
		t.Fatalf("claims = %v", got)
	}
	if got := testutil.ToFloat64(m.leaseLosses.WithLabelValues("other")); got != 1 {
		t.Fatalf("lease losses = %v", got)
	}
}

func TestMetricsHandlerServesCountersWhenTheQueueQueryFails(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	reg := prometheus.NewRegistry()
	NewMetrics(reg, pool).claim(KindStarReconcile)
	rec := httptest.NewRecorder()
	MetricsHandler(reg).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "repoorbit_jobs_claims_total") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}
