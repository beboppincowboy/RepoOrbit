package githubapp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTelemetryBoundedLabelsAndOutcomes(t *testing.T) {
	reg := prometheus.NewRegistry()
	status := 200
	headers := http.Header{}
	transport := NewTelemetry(reg, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(""))}, nil
	}))
	for _, tc := range []struct {
		path, method, kind, outcome string
		status                      int
		headers                     http.Header
	}{
		{"/repos/private/name/issues", "GET", "user", "2xx", 200, nil},
		{"/repos/private/name/actions/runs/123/jobs", "GET", "installation", "304", 304, nil},
		{"/app/installations/22/access_tokens", "POST", "app_jwt", "403_ratelimit", 403, http.Header{"Retry-After": []string{"5"}}},
		{"/login/oauth/access_token", "POST", "oauth", "403_permission", 403, nil},
		{"/unknown/secret", "BOGUS", "bad", "429", 429, nil},
	} {
		status, headers = tc.status, tc.headers
		req, _ := http.NewRequestWithContext(WithCredentialContext(context.Background(), tc.kind, 123), tc.method, "https://example.test"+tc.path, nil)
		if _, err := transport.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
	}
	metrics, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	outcomes := map[string]bool{}
	for _, family := range metrics {
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if family.GetName() == "repoorbit_github_requests_total" && label.GetName() == "outcome" {
					outcomes[label.GetValue()] = true
				}
				if strings.Contains(label.GetValue(), "private") || strings.Contains(label.GetValue(), "123") || strings.Contains(label.GetValue(), "secret") || label.GetValue() == "bad" || label.GetValue() == "BOGUS" {
					t.Fatalf("unsafe label %s=%s", label.GetName(), label.GetValue())
				}
			}
		}
	}
	for _, outcome := range []string{"2xx", "304", "403_ratelimit", "403_permission", "429"} {
		if !outcomes[outcome] {
			t.Errorf("missing outcome %s", outcome)
		}
	}
	if n := testutil.CollectAndCount(reg, "repoorbit_github_requests_total"); n != 5 {
		t.Fatalf("got %d series", n)
	}
	if n := testutil.CollectAndCount(reg, "repoorbit_github_rate_limited_total"); n != 2 {
		t.Fatalf("got %d rate-limit series", n)
	}
}

func TestEndpointFamilies(t *testing.T) {
	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/repos/a/b/issues", "issues"},
		{"GET", "/repos/a/b/issues/comments", "comments"},
		{"GET", "/repos/a/b/issues/events", "issue_events"},
		{"GET", "/repos/a/b/issues/1/timeline", "timeline"},
		{"POST", "/repos/a/b/issues/1/labels", "issue_writes"},
		{"GET", "/repos/a/b/labels/bug", "other"},
		{"GET", "/repos/a/b/assignees", "other"},
		{"POST", "/repos/a/b/labels", "issue_writes"},
		{"GET", "/repos/a/b/pulls/1/reviews", "reviews"},
		{"GET", "/repos/a/b/pulls", "pulls"},
		{"GET", "/repos/a/b/releases", "releases"},
		{"GET", "/repos/a/b/actions/workflows", "actions_workflows"},
		{"GET", "/repos/a/b/actions/runs", "actions_runs"},
		{"GET", "/repos/a/b/actions/runs/1/jobs", "actions_jobs"},
		{"GET", "/repos/a/b/deployments", "deployments"},
		{"GET", "/repos/a/b/deployments/1/statuses", "deployment_statuses"},
		{"GET", "/repositories/1", "repo_meta"},
		{"GET", "/user/installations/1/repositories", "user_listings"},
		{"GET", "/app/installations", "app_installations"},
		{"POST", "/app/installations/1/access_tokens", "app_tokens"},
		{"GET", "/app/hook/deliveries", "app_hook_deliveries"},
		{"POST", "/login/oauth/access_token", "oauth"},
		{"GET", "/unrecognized/private", "other"},
	} {
		if got := endpointFamily(tc.method, tc.path); got != tc.want {
			t.Errorf("%s %s: got %s, want %s", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestSharedClientEmitsSeparateCredentialKinds(t *testing.T) {
	reg := prometheus.NewRegistry()
	c := New("", "", "", "https://example.test", "")
	c.HTTP.Transport = NewTelemetry(reg, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":1}`))}, nil
	}))
	for _, kind := range []string{"user", "installation"} {
		if _, err := c.FetchRepo(WithCredentialContext(platform.WithJobKind(context.Background(), "activity_issues"), kind, 1), "private-token", 1); err != nil {
			t.Fatal(err)
		}
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, family := range families {
		if family.GetName() != "repoorbit_github_requests_total" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() == "job_kind" && label.GetValue() != "activity_issues" {
					t.Fatalf("job_kind = %q", label.GetValue())
				}
				if label.GetName() == "credential_kind" {
					kinds[label.GetValue()] = true
				}
			}
		}
	}
	if !kinds["user"] || !kinds["installation"] || len(kinds) != 2 {
		t.Fatalf("unexpected credential kinds: %v", kinds)
	}
}

func TestSecondaryRateLimitPreservesResponseBody(t *testing.T) {
	reg := prometheus.NewRegistry()
	body := `{"message":"You have exceeded a secondary rate limit."}`
	transport := NewTelemetry(reg, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	req, _ := http.NewRequest("GET", "https://example.test/repos/a/b/issues", nil)
	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != body {
		t.Fatalf("body = %q, %v", got, err)
	}
	if n := testutil.CollectAndCount(reg, "repoorbit_github_rate_limited_total"); n != 1 {
		t.Fatalf("got %d rate-limit series", n)
	}
}

func TestQuotaRatioIgnoresUnusableHeadersAndBoundsResource(t *testing.T) {
	reg := prometheus.NewRegistry()
	var headers http.Header
	transport := NewTelemetry(reg, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: headers, Body: http.NoBody}, nil
	}))
	for _, h := range [][3]string{{"50", "5000", "core"}, {"1", "10", "secret"}, {"", "5000", "core"}, {"5", "0", "core"}, {"NaN", "10", "core"}} {
		headers = http.Header{}
		headers.Set("X-RateLimit-Remaining", h[0])
		headers.Set("X-RateLimit-Limit", h[1])
		headers.Set("X-RateLimit-Resource", h[2])
		req, _ := http.NewRequestWithContext(WithCredentialContext(context.Background(), "user", 1), "GET", "https://example.test/user", nil)
		if _, err := transport.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "repoorbit_github_quota_remaining_ratio" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() == "resource" {
					if metric.Histogram.GetSampleCount() != 1 {
						t.Fatalf("samples = %d", metric.Histogram.GetSampleCount())
					}
					got[label.GetValue()] = metric.Histogram.GetSampleSum()
				}
			}
		}
	}
	if len(got) != 2 || got["core"] != 0.01 || got["other"] != 0.1 {
		t.Fatalf("ratios = %v", got)
	}
}

func TestStalledForbiddenBodyDoesNotHoldTheResponse(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "secondary rate limit")
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)
	reg := prometheus.NewRegistry()
	transport := NewTelemetry(reg, nil).(*telemetryTransport)
	transport.bodyWait = 50 * time.Millisecond
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	started := time.Now()
	resp, err := client.Get(srv.URL + "/repos/a/b/issues")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if elapsed := time.Since(started); elapsed > 5*time.Second || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d after %v", resp.StatusCode, elapsed)
	}
	if n := testutil.CollectAndCount(reg, "repoorbit_github_rate_limited_total"); n != 1 {
		t.Fatalf("the message that did arrive was not counted: %d series", n)
	}
}
