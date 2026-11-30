package githubapp

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
)

type credentialContextKey struct{}

// WithCredentialContext tags requests by credential type without putting an identity in metrics.
func WithCredentialContext(ctx context.Context, kind string, _ int64) context.Context {
	switch kind {
	case "user", "installation", "app_jwt", "oauth":
	default:
		kind = "unknown"
	}
	return context.WithValue(ctx, credentialContextKey{}, kind)
}

type telemetryTransport struct {
	base        http.RoundTripper
	requests    *prometheus.CounterVec
	duration    *prometheus.HistogramVec
	rateLimited *prometheus.CounterVec
	quota       *prometheus.HistogramVec
	bodyWait    time.Duration // longest a 403 is held while looking for a secondary-limit message
}

// NewTelemetry wraps a transport and registers bounded GitHub request metrics.
func NewTelemetry(reg prometheus.Registerer, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	labels := []string{"method", "endpoint_family", "credential_kind", "outcome", "job_kind"}
	t := &telemetryTransport{
		base:        base,
		bodyWait:    time.Second,
		requests:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repoorbit_github_requests_total", Help: "GitHub HTTP requests by bounded endpoint and outcome."}, labels),
		duration:    prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "repoorbit_github_request_duration_seconds", Help: "GitHub HTTP request duration."}, labels),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "repoorbit_github_rate_limited_total", Help: "GitHub rate-limited responses."}, labels),
	}
	// A distribution, because every user and installation has its own limit and none may be named in a label.
	t.quota = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "repoorbit_github_quota_remaining_ratio", Help: "Share of the rate limit left after each GitHub response.",
		Buckets: []float64{0, 0.01, 0.1, 0.25, 0.5, 0.75, 1}}, []string{"credential_kind", "resource"})
	reg.MustRegister(t.requests, t.duration, t.rateLimited, t.quota)
	return t
}

func (t *telemetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	// Cancelling is the only way to stop a read that has stalled; the context is released when the body closes.
	ctx, cancel := context.WithCancel(req.Context())
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	kind, _ := req.Context().Value(credentialContextKey{}).(string)
	if kind == "" {
		kind = "unknown"
	}
	method := req.Method
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
	default:
		method = "other"
	}
	outcome := "transport_error"
	if resp != nil {
		switch {
		case resp.StatusCode == 304:
			outcome = "304"
		case resp.StatusCode == 429:
			outcome = "429"
		case resp.StatusCode == 403 && (rateLimitHeaders(resp.Header) || t.secondaryRateLimit(resp, cancel)):
			outcome = "403_ratelimit"
		case resp.StatusCode == 403:
			outcome = "403_permission"
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			outcome = "2xx"
		case resp.StatusCode >= 300 && resp.StatusCode < 400:
			outcome = "3xx"
		case resp.StatusCode >= 400 && resp.StatusCode < 500:
			outcome = "4xx"
		case resp.StatusCode >= 500 && resp.StatusCode < 600:
			outcome = "5xx"
		default:
			outcome = "other"
		}
		t.observeQuota(kind, resp.Header)
	}
	if resp != nil && resp.Body != nil {
		resp.Body = cancelOnClose{resp.Body, cancel}
	} else {
		cancel()
	}
	labels := []string{method, endpointFamily(req.Method, req.URL.Path), kind, outcome, platform.JobKind(req.Context())}
	t.requests.WithLabelValues(labels...).Inc()
	t.duration.WithLabelValues(labels...).Observe(time.Since(start).Seconds())
	if outcome == "429" || outcome == "403_ratelimit" {
		t.rateLimited.WithLabelValues(labels...).Inc()
	}
	return resp, err
}

func (t *telemetryTransport) observeQuota(kind string, h http.Header) {
	remaining, remainingErr := strconv.ParseFloat(h.Get("X-RateLimit-Remaining"), 64)
	limit, limitErr := strconv.ParseFloat(h.Get("X-RateLimit-Limit"), 64)
	if remainingErr != nil || limitErr != nil || !(limit > 0 && remaining >= 0 && remaining <= limit) {
		return
	}
	resource := h.Get("X-RateLimit-Resource")
	switch resource {
	case "core", "search", "graphql":
	default:
		resource = "other"
	}
	t.quota.WithLabelValues(kind, resource).Observe(remaining / limit)
}

func endpointFamily(method, path string) string {
	if strings.HasPrefix(path, "/login/oauth/") {
		return "oauth"
	}
	p := strings.Split(strings.Trim(path, "/"), "/")
	if p[0] == "user" {
		return "user_listings"
	}
	if p[0] == "app" {
		if len(p) >= 4 && p[1] == "installations" && p[3] == "access_tokens" {
			return "app_tokens"
		}
		if len(p) >= 3 && p[1] == "hook" && p[2] == "deliveries" {
			return "app_hook_deliveries"
		}
		if len(p) >= 2 && p[1] == "installations" {
			return "app_installations"
		}
	}
	if p[0] == "installation" && len(p) >= 2 && p[1] == "repositories" {
		return "app_installations"
	}
	var rest []string
	if p[0] == "repos" && len(p) >= 3 {
		rest = p[3:]
	} else if p[0] == "repositories" && len(p) >= 2 {
		rest = p[2:]
	} else {
		return "other"
	}
	if len(rest) == 0 {
		return "repo_meta"
	}
	switch rest[0] {
	case "installation":
		return "app_installations"
	case "issues":
		if method != "GET" && method != "HEAD" {
			return "issue_writes"
		}
		if len(rest) > 1 && rest[1] == "comments" {
			return "comments"
		}
		if len(rest) > 1 && rest[1] == "events" {
			return "issue_events"
		}
		if len(rest) > 2 && rest[2] == "timeline" {
			return "timeline"
		}
		return "issues"
	case "labels", "assignees":
		if method != "GET" && method != "HEAD" {
			return "issue_writes"
		}
	case "pulls":
		if len(rest) > 2 && rest[2] == "reviews" {
			return "reviews"
		}
		return "pulls"
	case "releases":
		return "releases"
	case "actions":
		if len(rest) > 1 {
			switch rest[1] {
			case "workflows":
				return "actions_workflows"
			case "runs":
				if len(rest) > 3 && rest[3] == "jobs" {
					return "actions_jobs"
				}
				return "actions_runs"
			case "jobs":
				return "actions_jobs"
			}
		}
	case "deployments":
		if len(rest) > 2 && rest[2] == "statuses" {
			return "deployment_statuses"
		}
		return "deployments"
	}
	return "other"
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelOnClose) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// secondaryRateLimit inspects a bounded prefix without removing it from the caller's response. A body that has not
// arrived within bodyWait is cancelled, and only what did arrive is inspected.
func (t *telemetryTransport) secondaryRateLimit(resp *http.Response, cancel context.CancelFunc) bool {
	if resp.Body == nil {
		return false
	}
	reader := bufio.NewReaderSize(resp.Body, 4096)
	stalled := time.AfterFunc(t.bodyWait, cancel)
	prefix, _ := reader.Peek(4096)
	stalled.Stop()
	resp.Body = struct {
		io.Reader
		io.Closer
	}{reader, resp.Body}
	return secondaryRateLimitMessage(prefix)
}

func secondaryRateLimitMessage(prefix []byte) bool {
	body := strings.ToLower(string(prefix))
	return strings.Contains(body, "secondary rate limit") || strings.Contains(body, "abuse detection")
}
