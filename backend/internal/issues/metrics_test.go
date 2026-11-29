package issues

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/repoorbit/repoorbit/backend/internal/issues/application"
)

func TestWriteMetricsUseBoundedOutcomes(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry())
	m.record("create", application.Result{Kind: application.ResultOperation, Operation: application.Operation{State: "secret"}})
	m.record("update", application.Result{Kind: application.ResultConflict})
	if got := testutil.ToFloat64(m.outcomes.WithLabelValues("create", "other")); got != 1 {
		t.Fatalf("create = %v", got)
	}
	if got := testutil.ToFloat64(m.outcomes.WithLabelValues("update", "conflict")); got != 1 {
		t.Fatalf("update = %v", got)
	}
}
