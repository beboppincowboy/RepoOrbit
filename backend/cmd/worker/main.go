package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/repoorbit/repoorbit/backend/internal/auth"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
	"github.com/repoorbit/repoorbit/backend/internal/repositories"
)

// starRefresher adapts repositories.Service to ingestion.StarRefresher: it maps the fetch result type and turns
// repositories.ErrSignedOut into ingestion.ErrNoCredential.
type starRefresher struct{ repos *repositories.Service }

func (s starRefresher) FetchStars(ctx context.Context, userID int64) (ingestion.StarFetch, error) {
	f, err := s.repos.FetchStars(ctx, userID)
	if errors.Is(err, repositories.ErrSignedOut) {
		return ingestion.StarFetch{}, ingestion.ErrNoCredential
	}
	return ingestion.StarFetch{Repos: f.Repos, Complete: f.Complete, RetryAt: f.RetryAt}, err
}

func (s starRefresher) StoreStars(ctx context.Context, tx pgx.Tx, userID int64, repos []githubapp.Repo) error {
	return s.repos.StoreStars(ctx, tx, userID, repos)
}

func main() {
	slog.SetDefault(platform.NewJSONLogger(os.Stdout))
	cfg, err := platform.LoadConfig()
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	pool, err := platform.OpenDB(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database unavailable: %v", err)
	}
	defer pool.Close()
	registry := prometheus.NewRegistry()
	workerMetrics := jobs.NewMetrics(registry, pool)
	ingestion.RegisterSyncMetrics(registry, pool)
	// Demo mode performs no remote ingestion: the worker stays healthy and idle.
	done := make(chan struct{})
	if cfg.Demo {
		close(done)
	} else {
		queries := db.New(pool)
		gh := githubapp.New(cfg.ClientID, cfg.ClientSecret, cfg.GitHubURL, cfg.GitHubAPIURL, cfg.AppURL+"/auth/github/callback")
		gh.HTTP.Transport = githubapp.NewTelemetry(registry, gh.HTTP.Transport)
		authSvc := &auth.Service{Pool: pool, Queries: queries, GitHub: gh, Key: cfg.TokenKey}
		repos := &repositories.Service{Queries: queries, Pool: pool, GitHub: gh, TokenSource: authSvc, AppURL: cfg.AppURL}
		repos.OnEligibilityChange = func(ctx context.Context, tx pgx.Tx, userID int64) error {
			return ingestion.RecheckEligibility(ctx, tx, userID, time.Now())
		}
		clock := jobs.SystemClock{}
		worker := &jobs.Worker{Pool: pool, Clock: clock, Metrics: workerMetrics}
		(&ingestion.Deps{ChildPool: ingestion.NewChildPool(cfg.ChildPerCredential, cfg.ChildGlobal), Pool: pool, GitHub: gh, Tokens: authSvc, Access: repos, Clock: clock, Inventory: gh, AppKey: cfg.AppPrivateKey, InstallationCredentials: githubapp.NewInstallationCredentials(gh, cfg.AppPrivateKey)}).Register(worker)
		ingestion.StartScheduler(ctx, ingestion.SchedulerDeps{Pool: pool, Worker: worker, Stars: starRefresher{repos}, Clock: clock})
		// Selections made before durable scheduling existed get work too; the queue coalesces repeats.
		if n, err := ingestion.ReconcileSelections(ctx, pool, clock.Now()); err != nil {
			slog.Error("startup reconcile failed", "error_class", platform.ErrorClass(err))
		} else {
			slog.Info("startup reconcile scheduled repositories", "count", n)
		}
		go func() {
			defer close(done)
			if err := worker.Run(ctx); err != nil {
				slog.Error("worker stopped", "error_class", platform.ErrorClass(err))
				stop()
			}
		}()
	}
	internal := http.NewServeMux()
	internal.Handle("/metrics", jobs.MetricsHandler(registry))
	internal.Handle("/", platform.Health(pool))
	srv := &http.Server{Addr: ":8081", Handler: internal, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Print(err)
			stop()
		}
	}()
	<-ctx.Done()
	<-done // in-flight jobs finish or are released (30s grace) before exit
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdown)
}
