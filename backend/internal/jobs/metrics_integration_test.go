//go:build integration

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
)

func TestQueueMetricsScrape(t *testing.T) {
	e := setup(t)
	_, err := e.pool.Exec(context.Background(), `INSERT INTO jobs (kind, key, state, run_at) VALUES ('activity_issues','one','queued',now() - interval '1 minute'), ('activity_issues','two','queued',now()), ('activity_issues','three','paused',now())`)
	e.must(err)
	reg := prometheus.NewRegistry()
	NewMetrics(reg, e.pool)
	families, err := reg.Gather()
	e.must(err)
	gotDepth, gotAge := false, false
	for _, f := range families {
		for _, metric := range f.Metric {
			if f.GetName() == "repoorbit_queue_depth" && len(metric.Label) == 1 && metric.Label[0].GetValue() == "queued" && metric.Gauge.GetValue() == 2 {
				gotDepth = true
			}
			if f.GetName() == "repoorbit_queue_oldest_age_seconds" && metric.Gauge.GetValue() >= 60 {
				gotAge = true
			}
		}
	}
	if !gotDepth || !gotAge {
		t.Fatalf("queue scrape depth=%v age=%v", gotDepth, gotAge)
	}
}

func TestExecuteLogsAndCountsTheRecordedOutcome(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	var output bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	defer slog.SetDefault(old)
	e.w.Metrics = NewMetrics(prometheus.NewRegistry(), nil)
	fail := errors.New("secret-token")
	cases := []struct {
		key, want string
		attempt   int
		handle    func() error
	}{
		{"ok", "succeeded", 1, func() error { return nil }},
		{"retry", "retry", 1, func() error { return fail }},
		{"exhausted", "dead", maxAttempts, func() error { return fail }},
		{"permanent", "dead", 1, func() error { return Permanent(fail) }},
		{"defer", "defer", 1, func() error { return &Defer{RetryAt: e.clk.Now().Add(time.Hour), Reason: "rate limited"} }},
		{"pause", "pause", 1, func() error { return &Pause{} }},
		{"stolen", "lease_lost", 1, func() error {
			_, err := e.pool.Exec(ctx, `UPDATE jobs SET generation = generation + 1 WHERE key = 'stolen'`)
			e.must(err)
			return fail
		}},
	}
	for _, tc := range cases {
		e.w.Register(kind, func(ctx context.Context, _ Job, _ ClaimFence) error {
			if got := platform.JobKind(ctx); got != string(kind) {
				t.Errorf("handler context job kind = %q", got)
			}
			return tc.handle()
		})
		e.enqueue(tc.key)
		_, err := e.pool.Exec(ctx, `UPDATE jobs SET attempts = $1 WHERE key = $2`, tc.attempt-1, tc.key)
		e.must(err)
		output.Reset()
		e.runOnce()
		var line struct {
			Msg, Kind, Outcome string
			Attempt            int
		}
		e.must(json.Unmarshal(output.Bytes(), &line))
		if line.Msg != "job executed" || line.Kind != string(kind) || line.Attempt != tc.attempt || line.Outcome != tc.want {
			t.Errorf("%s: logged %s", tc.key, output.String())
		}
	}
	for outcome, want := range map[string]float64{"succeeded": 1, "retry": 1, "dead": 2, "defer": 1, "pause": 1, "lease_lost": 1} {
		if got := testutil.ToFloat64(e.w.Metrics.outcomes.WithLabelValues(string(kind), outcome)); got != want {
			t.Errorf("%s outcomes = %v, want %v", outcome, got, want)
		}
	}
	wantDelay := `# HELP repoorbit_jobs_defer_delay_seconds Delay requested by deferred jobs, by reason.
# TYPE repoorbit_jobs_defer_delay_seconds histogram
`
	for _, le := range []string{"0", "5", "30", "60", "300", "900"} {
		wantDelay += `repoorbit_jobs_defer_delay_seconds_bucket{kind="` + string(kind) + `",reason="rate_limited",le="` + le + `"} 0` + "\n"
	}
	for _, line := range []string{`_bucket{kind="K",reason="rate_limited",le="3600"} 1`, `_bucket{kind="K",reason="rate_limited",le="+Inf"} 1`, `_sum{kind="K",reason="rate_limited"} 3600`, `_count{kind="K",reason="rate_limited"} 1`} {
		wantDelay += "repoorbit_jobs_defer_delay_seconds" + strings.ReplaceAll(line, "K", string(kind)) + "\n"
	}
	if err := testutil.CollectAndCompare(e.w.Metrics.deferDelay, strings.NewReader(wantDelay)); err != nil {
		t.Error(err)
	}
	if got := testutil.ToFloat64(e.w.Metrics.claims.WithLabelValues(string(kind))); got != float64(len(cases)) {
		t.Errorf("claims = %v", got)
	}

	// A heartbeat that errors cancels with ErrLostClaim, yet a handler that still succeeded keeps its success.
	e.enqueue("heartbeat")
	j, _, err := e.w.claim(ctx)
	e.must(err)
	if outcome, err := e.w.finish(ctx, j, nil, ErrLostClaim, nil); outcome != "succeeded" || err != nil {
		t.Errorf("outcome = %s, %v", outcome, err)
	}
	e.gone("heartbeat")
}
