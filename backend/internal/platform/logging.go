package platform

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgconn"
)

type routeHolder struct {
	pattern  string
	captured bool
}
type routeKey struct{}

// NewJSONLogger creates a structured logger without including request data by default.
func NewJSONLogger(w io.Writer) *slog.Logger { return slog.New(slog.NewJSONHandler(w, nil)) }

// DiscardRequestID ensures the following chi RequestID middleware always generates the ID.
func DiscardRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Request-Id")
		next.ServeHTTP(w, r)
	})
}

type capturedMux struct{ mux *http.ServeMux }

// CaptureRoute records the innermost matched ServeMux pattern across request context copies.
func CaptureRoute(mux *http.ServeMux) http.Handler { return capturedMux{mux} }

func (c capturedMux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() { // deferred so a panicking handler is still attributed
		if h, ok := r.Context().Value(routeKey{}).(*routeHolder); ok && !h.captured {
			h.pattern = r.Pattern
			h.captured = true
		}
	}()
	c.mux.ServeHTTP(w, r)
}

// MatchRoute records the pattern mux would match before next runs, so a request next rejects without reaching the
// mux is still attributed to its route. CaptureRoute on the served mux overrides it.
func MatchRoute(mux *http.ServeMux, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := r.Context().Value(routeKey{}).(*routeHolder); ok {
			h.pattern = matchedPattern(mux, r)
		}
		next.ServeHTTP(w, r)
	})
}

// matchedPattern looks up the innermost pattern without running any handler.
func matchedPattern(mux *http.ServeMux, r *http.Request) string {
	handler, pattern := mux.Handler(r)
	switch inner := handler.(type) {
	case *http.ServeMux:
		return matchedPattern(inner, r)
	case capturedMux:
		return matchedPattern(inner.mux, r)
	}
	return pattern
}

// AccessLog observes only bounded method, route and status values; observe may be nil.
func AccessLog(observe func(method, route, status string, duration time.Duration)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			started := time.Now()
			holder := &routeHolder{}
			r = r.WithContext(context.WithValue(r.Context(), routeKey{}, holder))
			wrapped := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			completed := false
			defer func() { // deferred so a panicking request is still logged and counted
				route := holder.pattern
				if route == "" {
					if routeCtx := chi.RouteContext(r.Context()); routeCtx != nil {
						route = routeCtx.RoutePattern()
					}
					if strings.Contains(route, "*") || route == "" {
						route = "unmatched"
					}
				}
				method := r.Method
				switch method {
				case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
				default:
					method = "other"
				}
				status := "other"
				switch code := wrapped.Status(); {
				case code >= 200 && code < 300:
					status = "2xx"
				case code >= 300 && code < 400:
					status = "3xx"
				case code >= 400 && code < 500:
					status = "4xx"
				case code >= 500 && code < 600:
					status = "5xx"
				case code == 0 && completed:
					status = "2xx"
				case code == 0:
					status = "5xx" // the handler panicked before writing
				}
				duration := time.Since(started)
				fields := []any{"method", method, "route", route, "status_class", status, "duration", duration, "request_id", middleware.GetReqID(r.Context())}
				if status == "5xx" {
					class := "http_" + strconv.Itoa(wrapped.Status())
					if !completed {
						class = "handler_panic"
					}
					slog.Error("http request", append(fields, "error_class", class)...)
				} else {
					slog.Info("http request", fields...)
				}
				if observe != nil {
					observe(method, route, status, duration)
				}
			}()
			next.ServeHTTP(wrapped, r)
			completed = true
		})
	}
}

// MaxBytesReader is http.MaxBytesReader applied to the server's own ResponseWriter, so an oversized body still closes
// the connection when middleware has wrapped w.
func MaxBytesReader(w http.ResponseWriter, body io.ReadCloser, limit int64) io.ReadCloser {
	for {
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return http.MaxBytesReader(w, body, limit)
		}
		w = wrapped.Unwrap()
	}
}

type startupError struct {
	stage string
	err   error
}

func (e *startupError) Error() string { return e.stage + ": " + e.err.Error() }
func (e *startupError) Unwrap() error { return e.err }

// Startup tags err with the startup step that failed (config, migrate, seed, open_db).
func Startup(stage string, err error) error { return &startupError{stage, err} }

// ErrorStage names the step Startup recorded, or "serve" for a failure after startup.
func ErrorStage(err error) string {
	var s *startupError
	if errors.As(err, &s) {
		return s.stage
	}
	return "serve"
}

// ErrorClass describes an error without copying its potentially sensitive message.
func ErrorClass(err error) string {
	if err == nil {
		return "none"
	}
	var connectErr *pgconn.ConnectError
	var pgErr *pgconn.PgError
	// Checked first: a failed dial also satisfies net.Error. Classes 08 and 57P are connection loss and shutdown.
	if errors.As(err, &connectErr) || errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "08") || strings.HasPrefix(pgErr.Code, "57P")) {
		return "db_unavailable"
	}
	var api interface {
		Unauthorized() bool
		RateLimited() bool
	}
	if errors.As(err, &api) {
		if api.RateLimited() {
			return "github_rate_limited"
		}
		if api.Unauthorized() {
			return "github_unauthorized"
		}
		if s, ok := api.(interface{ ServerError() bool }); ok && s.ServerError() {
			return "github_5xx"
		}
		return "github_error"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "listen" {
		return "listener_error"
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return "upstream_transport"
	}
	return "internal_error"
}
