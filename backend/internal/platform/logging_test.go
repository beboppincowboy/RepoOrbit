package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestAccessLogUsesSafeRouteAndServerRequestID(t *testing.T) {
	var output bytes.Buffer
	old := slog.Default()
	slog.SetDefault(NewJSONLogger(&output))
	defer slog.SetDefault(old)
	inner := http.NewServeMux()
	inner.HandleFunc("POST /api/repositories/{id}/issues", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusCreated) })
	outer := http.NewServeMux()
	outer.Handle("/api/", CaptureRoute(inner))
	router := chi.NewRouter()
	router.Use(DiscardRequestID, middleware.RequestID, AccessLog(nil))
	router.Mount("/api", CaptureRoute(outer))
	router.Get("/graphql", func(w http.ResponseWriter, r *http.Request) {})
	for _, path := range []string{"/api/repositories/42/issues?x=secret", "/nope", "/api/not-found"} {
		req := httptest.NewRequest("POST", path, strings.NewReader("private-body"))
		req.Header.Set("X-Request-Id", "forged")
		router.ServeHTTP(httptest.NewRecorder(), req)
	}
	got := output.String()
	for _, secret := range []string{"/42/", "secret", "private-body", "forged"} {
		if strings.Contains(got, secret) {
			t.Fatalf("log leaked %q: %s", secret, got)
		}
	}
	for _, want := range []string{"POST /api/repositories/{id}/issues", "unmatched", "request_id", "duration", "2xx"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q: %s", want, got)
		}
	}
}

func TestAccessLogServerError(t *testing.T) {
	var output bytes.Buffer
	old := slog.Default()
	slog.SetDefault(NewJSONLogger(&output))
	defer slog.SetDefault(old)
	router := chi.NewRouter()
	router.Use(middleware.RequestID, AccessLog(nil))
	router.Get("/api/{id}", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "secret-token", http.StatusServiceUnavailable)
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/42", nil))
	var entry map[string]any
	if err := json.Unmarshal(output.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	id, _ := entry["request_id"].(string)
	if entry["level"] != "ERROR" || entry["route"] != "/api/{id}" || id == "" ||
		entry["error_class"] != "http_503" || entry["status_class"] != "5xx" || strings.Contains(output.String(), "secret-token") {
		t.Fatal(output.String())
	}
}

type apiStub struct{ unauthorized, limited, server bool }

func (apiStub) Error() string        { return "secret-token" }
func (a apiStub) Unauthorized() bool { return a.unauthorized }
func (a apiStub) RateLimited() bool  { return a.limited }
func (a apiStub) ServerError() bool  { return a.server }

func TestErrorClassDoesNotExposeError(t *testing.T) {
	_, dialErr := pgconn.Connect(context.Background(), "postgres://secret-token@127.0.0.1:1/none?sslmode=disable")
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errors.New("secret-token"), "internal_error"},
		{apiStub{unauthorized: true}, "github_unauthorized"},
		{apiStub{limited: true}, "github_rate_limited"},
		{apiStub{server: true}, "github_5xx"},
		{apiStub{}, "github_error"},
		{dialErr, "db_unavailable"},
		{&pgconn.PgError{Code: "57P01", Message: "secret-token"}, "db_unavailable"},
		{&pgconn.PgError{Code: "23505", Message: "secret-token"}, "internal_error"},
		{&net.OpError{Op: "dial", Err: errors.New("secret-token")}, "upstream_transport"},
		{fmt.Errorf("secret-token: %w", context.DeadlineExceeded), "timeout"},
		{context.Canceled, "cancelled"},
	} {
		if got := ErrorClass(tc.err); got != tc.want {
			t.Errorf("ErrorClass(%T) = %s, want %s", tc.err, got, tc.want)
		}
	}
}

func TestOversizedBodyStillClosesTheConnectionThroughAccessLog(t *testing.T) {
	h := AccessLog(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(MaxBytesReader(w, r.Body, 4)); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}
	}))
	srv := httptest.NewServer(h)
	defer srv.Close()
	resp, err := http.Post(srv.URL, "text/plain", strings.NewReader("oversized"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge || !resp.Close {
		t.Fatalf("status %d, close %v", resp.StatusCode, resp.Close)
	}
}

func TestRouteSeriesAndPanics(t *testing.T) {
	counts := map[string]int{}
	api := http.NewServeMux()
	api.HandleFunc("POST /api/repositories/{id}/issues", func(http.ResponseWriter, *http.Request) {})
	api.HandleFunc("POST /api/repositories/{id}/issues/{number}/updates", func(http.ResponseWriter, *http.Request) { panic("boom") })
	router := chi.NewRouter()
	router.Use(AccessLog(func(_, route, status string, _ time.Duration) { counts[route+" "+status]++ }))
	router.Mount("/api", CaptureRoute(api))
	for _, path := range []string{"/api/repositories/1/issues", "/api/repositories/2/issues", "/api/repositories/1/issues/3/updates"} {
		func() {
			defer func() { _ = recover() }()
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", path, nil))
		}()
	}
	if counts["POST /api/repositories/{id}/issues 2xx"] != 2 || counts["POST /api/repositories/{id}/issues/{number}/updates 5xx"] != 1 || len(counts) != 2 {
		t.Fatal(counts)
	}
}

func TestAccessObserverReceivesBoundedValues(t *testing.T) {
	var got []string
	h := AccessLog(func(method, route, status string, _ time.Duration) { got = []string{method, route, status} })(http.NotFoundHandler())
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("FOO", "/private/123", nil))
	b, _ := json.Marshal(got)
	if string(b) != `["other","unmatched","4xx"]` {
		t.Fatal(string(b))
	}
}

func TestRejectedRequestsKeepTheirRoute(t *testing.T) {
	var got []string
	inner := http.NewServeMux()
	inner.HandleFunc("GET /api/repositories/owned", func(http.ResponseWriter, *http.Request) { t.Error("handler ran") })
	api := http.NewServeMux()
	api.Handle("/api/", CaptureRoute(inner)) // as repositories.Routes mounts it
	reject := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	router := chi.NewRouter()
	router.Use(AccessLog(func(_, route, status string, _ time.Duration) { got = append(got, route+" "+status) }))
	router.Mount("/api", MatchRoute(api, reject))
	for _, path := range []string{"/api/repositories/owned", "/api/private/42"} {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	if strings.Join(got, ";") != "GET /api/repositories/owned 4xx;unmatched 4xx" {
		t.Fatal(got)
	}
}

func TestErrorStage(t *testing.T) {
	err := Startup("migrate", context.Canceled)
	if ErrorStage(err) != "migrate" || !errors.Is(err, context.Canceled) || ErrorStage(errors.New("x")) != "serve" {
		t.Fatal(ErrorStage(err))
	}
}
