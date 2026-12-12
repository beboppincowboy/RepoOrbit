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

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	graph "github.com/repoorbit/repoorbit/backend/graphql"
	"github.com/repoorbit/repoorbit/backend/internal/auth"
	"github.com/repoorbit/repoorbit/backend/internal/db"
	"github.com/repoorbit/repoorbit/backend/internal/githubapp"
	"github.com/repoorbit/repoorbit/backend/internal/ingestion"
	"github.com/repoorbit/repoorbit/backend/internal/issues"
	"github.com/repoorbit/repoorbit/backend/internal/jobs"
	"github.com/repoorbit/repoorbit/backend/internal/platform"
	"github.com/repoorbit/repoorbit/backend/internal/repositories"
)

func main() {
	slog.SetDefault(platform.NewJSONLogger(os.Stdout))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := run(ctx); err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return
		}
		slog.Error("api stopped", "stage", platform.ErrorStage(err), "error_class", platform.ErrorClass(err))
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg, err := platform.LoadConfig()
	if err != nil {
		// LoadConfig errors are fixed text naming the bad variable, so they are safe to log.
		slog.Error("invalid configuration", "detail", err.Error())
		return platform.Startup("config", err)
	}
	if err = platform.Migrate(ctx, cfg.DatabaseURL); err != nil {
		return platform.Startup("migrate", err)
	}
	if cfg.Demo {
		if err = platform.SeedDemo(ctx, cfg.DatabaseURL); err != nil {
			return platform.Startup("seed", err)
		}
	}
	pool, err := platform.OpenDB(ctx, cfg.DatabaseURL)
	if err != nil {
		return platform.Startup("open_db", err)
	}
	defer pool.Close()
	queries := db.New(pool)
	registry := prometheus.NewRegistry()
	observeHTTP := platform.HTTPMetrics(registry)
	authHandler := &auth.Handler{Demo: cfg.Demo, AppURL: cfg.AppURL}
	resolver := &graph.Resolver{Queries: queries, Demo: cfg.Demo, DemoPool: pool}
	var repoAPI, webhooks http.Handler
	if !cfg.Demo {
		gh := githubapp.New(cfg.ClientID, cfg.ClientSecret, cfg.GitHubURL, cfg.GitHubAPIURL, cfg.AppURL+"/auth/github/callback")
		gh.HTTP.Transport = githubapp.NewTelemetry(registry, gh.HTTP.Transport)
		authHandler.Service = &auth.Service{Pool: pool, Queries: queries, GitHub: gh, Key: cfg.TokenKey}
		repos := &repositories.Service{Queries: queries, Pool: pool, GitHub: gh, TokenSource: authHandler.Service, AppURL: cfg.AppURL}
		// A selection and its durable refresh intent commit together.
		repos.OnSelect = func(ctx context.Context, tx pgx.Tx, repoID int64) error {
			now := time.Now()
			if _, err := ingestion.RequestMetadataRefresh(ctx, tx, repoID, now); err != nil {
				return err
			}
			return ingestion.RequestActivity(ctx, tx, repoID, now)
		}
		repos.OnEligibilityChange = func(ctx context.Context, tx pgx.Tx, userID int64) error {
			return ingestion.RecheckEligibility(ctx, tx, userID, time.Now())
		}
		repos.SignalActivity = func(ctx context.Context, tx pgx.Tx, repoID int64) (string, error) {
			out, err := ingestion.SignalActivity(ctx, tx, repoID, time.Now())
			return string(out), err
		}
		authHandler.Service.OnSignIn = repos.OnEligibilityChange
		webhooks = ingestion.WebhookHandler(ingestion.WebhookDeps{Pool: pool, Secret: cfg.WebhookSecret, Clock: jobs.SystemClock{}})
		if cfg.AppSlug != "" {
			repos.InstallURL = cfg.GitHubURL + "/apps/" + cfg.AppSlug + "/installations/new"
		}
		authHandler.Installed = http.HandlerFunc(repos.Installed)
		api := http.NewServeMux()
		api.Handle("/api/", repos.Routes())
		(&issues.Service{Pool: pool, Queries: queries, GitHub: gh, Access: repos, GitHubURL: cfg.GitHubURL, Metrics: issues.NewMetrics(registry)}).Register(api)
		resolver.RepoAccess, repoAPI = repos, platform.MatchRoute(api, authHandler.Protect(platform.CaptureRoute(api)))
	}
	router := chi.NewRouter()
	router.Use(platform.DiscardRequestID, middleware.RequestID, platform.AccessLog(observeHTTP))
	router.Mount("/", platform.Health(pool))
	router.Mount("/auth", authHandler.Routes())
	if repoAPI != nil {
		router.Mount("/api", repoAPI)
	}
	if webhooks != nil {
		// GitHub sends no session cookie: authenticated by HMAC signature, so it stays outside Protect.
		router.Handle("/webhooks/github", webhooks)
	}
	router.Handle("/graphql", authHandler.Protect(graph.Server(resolver)))
	servers := []*http.Server{platform.NewServer(cfg.ListenAddr, router)}
	if cfg.MetricsAddr != "" {
		metricsMux := http.NewServeMux()
		metricsMux.Handle("/metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{}))
		servers = append(servers, platform.NewServer(cfg.MetricsAddr, metricsMux))
	}
	return platform.Serve(ctx, nil, servers...)
}
