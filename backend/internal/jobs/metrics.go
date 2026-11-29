package jobs

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/repoorbit/repoorbit/backend/internal/db"
)

// Metrics records worker activity and collects queue state on scrape.
type Metrics struct {
	claims, outcomes, leaseLosses *prometheus.CounterVec
	duration, deferDelay          *prometheus.HistogramVec
	pool                          *pgxpool.Pool
	depth, oldest                 *prometheus.Desc
}

func NewMetrics(reg prometheus.Registerer, pool *pgxpool.Pool) *Metrics {
	m := &Metrics{
		claims:      prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repoorbit_jobs_claims_total", Help: "Jobs claimed by kind."}, []string{"kind"}),
		outcomes:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repoorbit_jobs_outcomes_total", Help: "Job execution outcomes."}, []string{"kind", "outcome"}),
		leaseLosses: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repoorbit_jobs_lease_losses_total", Help: "Jobs whose lease was lost."}, []string{"kind"}),
		duration:    prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "repoorbit_jobs_duration_seconds", Help: "Job execution duration in seconds."}, []string{"kind", "outcome"}),
		deferDelay: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "repoorbit_jobs_defer_delay_seconds", Help: "Delay requested by deferred jobs, by reason.",
			Buckets: []float64{0, 5, 30, 60, 300, 900, 3600}}, []string{"kind", "reason"}),
		pool:   pool,
		depth:  prometheus.NewDesc("repoorbit_queue_depth", "Jobs by queue state.", []string{"state"}, nil),
		oldest: prometheus.NewDesc("repoorbit_queue_oldest_age_seconds", "Age of the oldest queued job in seconds.", nil, nil),
	}
	reg.MustRegister(m.claims, m.outcomes, m.leaseLosses, m.duration, m.deferDelay, m)
	return m
}

// MetricsHandler serves reg, running one scrape at a time because each runs the queue aggregate. A failed queue query
// omits only the queue gauges.
func MetricsHandler(reg *prometheus.Registry) http.Handler {
	return promhttp.HandlerFor(reg, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError, MaxRequestsInFlight: 1})
}

func (m *Metrics) Describe(ch chan<- *prometheus.Desc) { ch <- m.depth; ch <- m.oldest }
func (m *Metrics) Collect(ch chan<- prometheus.Metric) {
	if m.pool == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.New(m.pool).QueueMetrics(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(m.depth, errors.New("queue metrics unavailable"))
		return
	}
	var oldest float64
	for _, row := range rows {
		ch <- prometheus.MustNewConstMetric(m.depth, prometheus.GaugeValue, float64(row.Depth), row.State)
		if row.State == "queued" {
			oldest = max(0, row.OldestAgeSeconds)
		}
	}
	ch <- prometheus.MustNewConstMetric(m.oldest, prometheus.GaugeValue, oldest)
}
func (m *Metrics) claim(kind Kind) {
	if m != nil {
		m.claims.WithLabelValues(metricKind(kind)).Inc()
	}
}
func (m *Metrics) deferred(kind Kind, reason string, delay time.Duration) {
	if m != nil {
		m.deferDelay.WithLabelValues(metricKind(kind), reason).Observe(delay.Seconds())
	}
}
func (m *Metrics) finish(kind Kind, outcome string, duration time.Duration) {
	if m == nil {
		return
	}
	k := metricKind(kind)
	m.outcomes.WithLabelValues(k, outcome).Inc()
	m.duration.WithLabelValues(k, outcome).Observe(duration.Seconds())
	if outcome == "lease_lost" {
		m.leaseLosses.WithLabelValues(k).Inc()
	}
}
