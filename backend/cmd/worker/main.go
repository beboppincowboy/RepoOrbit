package main

import (
	"context"
	"errors"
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

func main() { start(":8081") }

func start(addr string) {
	slog.SetDefault(platform.NewJSONLogger(os.Stdout))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := run(ctx, addr); err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return
		}
		slog.Error("worker stopped", "stage", platform.ErrorStage(err), "error_class", platform.ErrorClass(err))
		os.Exit(1)
	}
}

func run(ctx context.Context, addr string) error {
	cfg, err := platform.LoadConfig()
	if err != nil {
		// LoadConfig errors are fixed text naming the bad variable, so they are safe to log.
		slog.Error("invalid configuration", "detail", err.Error())
		return platform.Startup("config", err)
	}
	pool, err := platform.OpenDB(ctx, cfg.DatabaseURL)
	if err != nil {
		return platform.Startup("open_db", err)
	}
	defer pool.Close()
	registry := prometheus.NewRegistry()
	workerMetrics := jobs.NewMetrics(registry, pool)
	ingestion.RegisterSyncMetrics(registry, pool)
	// Demo mode performs no remote ingestion: the worker stays healthy and idle.
	var runJobs func(context.Context) error
	if !cfg.Demo {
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
		deps := &ingestion.Deps{ChildPool: ingestion.NewChildPool(cfg.ChildPerCredential, cfg.ChildGlobal), ChildRepairWindow: cfg.ChildRepairWindow, Pool: pool, GitHub: gh, Tokens: authSvc, Access: repos, Clock: clock, Inventory: gh, AppKey: cfg.AppPrivateKey, InstallationCredentials: githubapp.NewInstallationCredentials(gh, cfg.AppPrivateKey), Sources: ingestion.GitHubSources(gh)}
		if err := deps.Validate(); err != nil {
			return platform.Startup("ingestion", err)
		}
		deps.Register(worker)
		runJobs = func(ctx context.Context) error {
			return runScheduled(ctx, ingestion.SchedulerDeps{Pool: pool, Worker: worker, Stars: starRefresher{repos}, Clock: clock})
		}
	}
	internal := http.NewServeMux()
	internal.Handle("/metrics", jobs.MetricsHandler(registry))
	internal.Handle("/", platform.Health(pool))
	return platform.Serve(ctx, runJobs, platform.NewServer(addr, internal))
}

func runScheduled(ctx context.Context, deps ingestion.SchedulerDeps) error {
	ctx, cancel := context.WithCancel(ctx)
	done := ingestion.StartScheduler(ctx, deps)
	// Selections made before durable scheduling existed get work too; the queue coalesces repeats.
	if n, err := ingestion.ReconcileSelections(ctx, deps.Pool, deps.Clock.Now()); err != nil {
		slog.Error("startup reconcile failed", "error_class", platform.ErrorClass(err))
	} else {
		slog.Info("startup reconcile scheduled repositories", "count", n)
	}
	err := deps.Worker.Run(ctx)
	cancel()
	<-done
	return err
}
