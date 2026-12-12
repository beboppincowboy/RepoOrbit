package platform

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

func NewServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second}
}

// Serve keeps health and metrics available while jobs drain, then joins all listeners.
func Serve(ctx context.Context, runJobs func(context.Context) error, servers ...*http.Server) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			err := srv.ListenAndServe()
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			results <- err
			cancel()
		}()
	}
	var err error
	if runJobs != nil {
		err = runJobs(ctx)
		if err == nil && ctx.Err() == nil {
			err = errors.New("worker exited unexpectedly")
		}
		cancel()
	} else {
		<-ctx.Done()
	}
	shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	for _, srv := range servers {
		if e := srv.Shutdown(shutdown); e != nil {
			slog.Error("HTTP shutdown failed", "error_class", ErrorClass(e))
			if e := srv.Close(); e != nil {
				slog.Error("HTTP close failed", "error_class", ErrorClass(e))
			}
		}
	}
	for range servers {
		err = errors.Join(err, <-results)
	}
	return err
}
