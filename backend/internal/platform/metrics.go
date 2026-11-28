package platform

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// HTTPMetrics records the bounded route, method, and status of API requests.
func HTTPMetrics(reg prometheus.Registerer) func(string, string, string, time.Duration) {
	labels := []string{"method", "route", "status_class"}
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repoorbit_http_requests_total", Help: "HTTP requests by route, method and status class."}, labels)
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "repoorbit_http_request_duration_seconds", Help: "HTTP request duration."}, labels)
	reg.MustRegister(requests, duration)
	return func(method, route, status string, elapsed time.Duration) {
		requests.WithLabelValues(method, route, status).Inc()
		duration.WithLabelValues(method, route, status).Observe(elapsed.Seconds())
	}
}
