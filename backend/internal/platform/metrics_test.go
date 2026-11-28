package platform

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func TestHTTPMetrics(t *testing.T) {
	r := prometheus.NewRegistry()
	observe := HTTPMetrics(r)
	observe("POST", "POST /api/repositories/{id}/issues", "2xx", time.Second)
	observe("POST", "POST /api/repositories/{id}/issues", "2xx", time.Second)
	families, err := r.Gather()
	if err != nil || len(families) != 2 {
		t.Fatalf("gather: %v, families: %d", err, len(families))
	}
	for _, f := range families {
		if len(f.Metric) != 1 {
			t.Fatalf("%s has %d series", f.GetName(), len(f.Metric))
		}
	}
}
