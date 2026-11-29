package issues

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/repoorbit/repoorbit/backend/internal/issues/application"
)

// Metrics records write outcomes without identifiers or error messages.
type Metrics struct {
	outcomes        *prometheus.CounterVec
	recheckDuration prometheus.Histogram
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		outcomes:        prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repoorbit_issue_writes_total", Help: "Issue write outcomes by kind."}, []string{"kind", "outcome"}),
		recheckDuration: prometheus.NewHistogram(prometheus.HistogramOpts{Name: "repoorbit_issue_recheck_duration_seconds", Help: "Issue write recheck duration in seconds."}),
	}
	reg.MustRegister(m.outcomes, m.recheckDuration)
	return m
}
func (m *Metrics) record(kind string, res application.Result) {
	if m == nil {
		return
	}
	outcome := "rejected"
	switch res.Kind {
	case application.ResultOperation:
		switch res.Operation.State {
		case "pending", "succeeded", "failed", "unknown":
			outcome = res.Operation.State
		default:
			outcome = "other"
		}
	case application.ResultNoContent:
		outcome = "succeeded"
	case application.ResultMismatch, application.ResultConflict, application.ResultDuplicateCreate:
		outcome = "conflict"
	case application.ResultInternal, application.ResultUpstream, application.ResultCredentialUnavailable, application.ResultAccessUnverified,
		application.ResultAccessCheckMoved, application.ResultLoadAccessMoved, application.ResultSubmitAccessMoved,
		application.ResultRecordedAccessMoved, application.ResultDisableAccessMoved, application.ResultCreateChanged:
		outcome = "error"
	}
	m.outcomes.WithLabelValues(kind, outcome).Inc()
}
func (m *Metrics) observeRecheck(start time.Time) {
	if m != nil {
		m.recheckDuration.Observe(time.Since(start).Seconds())
	}
}
