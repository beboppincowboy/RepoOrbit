# Architecture

RepoOrbit is a modular monolith: one Go module, two Go processes that share one PostgreSQL database, and a separate web process that serves the single-page app.

## Overview

| Process | Source | What it does |
|---|---|---|
| web | `apps/web` (`server.mjs`) | Serves the built React SPA on port 3000 and proxies API calls to `API_ORIGIN`. Holds no state. |
| api | `backend/cmd/api` | HTTP API on port 8080: GitHub sign-in (`/auth`), REST (`/api`), GraphQL (`/graphql`), GitHub webhooks (`/webhooks/github`) and health (`/live`, `/ready`). Runs database migrations and, in Demo mode, the demo seed at startup. |
| worker | `backend/cmd/worker` | Runs the PostgreSQL job queue: GitHub ingestion, the periodic scheduler and startup reconcile. Serves health and metrics internally on port 8081. Idle in Demo mode. |
| db | `postgres:17.12-alpine`, with `gosu` replaced by `su-exec` | The only datastore. Holds application data and the job queue, so a job is enqueued in the same transaction as the change that needs it. |

## Module map

Backend packages and their imports of other `github.com/repoorbit/repoorbit/backend/...` packages. Generated with:

```bash
cd backend && go list -f '{{.ImportPath}}: {{join .Imports " "}}' ./...
```

| Package | Internal imports |
|---|---|
| `cmd/api` | `graphql`, `internal/auth`, `internal/db`, `internal/githubapp`, `internal/ingestion`, `internal/issues`, `internal/jobs`, `internal/platform`, `internal/repositories` |
| `cmd/worker` | `internal/auth`, `internal/db`, `internal/githubapp`, `internal/ingestion`, `internal/jobs`, `internal/platform`, `internal/repositories` |
| `cmd/fakegithub` | `internal/githubapp/fake` |
| `graphql` | `graphql/model`, `internal/analytics`, `internal/auth`, `internal/board`, `internal/db`, `internal/ingestion`, `internal/jobs`, `internal/platform`, `internal/readguard`, `internal/repositories` |
| `graphql/model` | `internal/analytics` |
| `internal/board` | `internal/db` |
| `internal/readguard` | `internal/accessfence`, `internal/db`, `internal/repositories` |
| `internal/issues` | `internal/accessfence`, `internal/auth`, `internal/db`, `internal/githubapp`, `internal/ingestion`, `internal/issues/application`, `internal/issues/domain`, `internal/platform`, `internal/repositories` |
| `internal/issues/application` | `internal/issues/domain` |
| `internal/issues/domain` | none (stdlib only) |
| `internal/archtest` | none (test-only boundary check) |
| `internal/ingestion` | `internal/accessfence`, `internal/auth`, `internal/db`, `internal/githubapp`, `internal/jobs`, `internal/platform`, `internal/repositories` |
| `internal/repositories` | `internal/accessfence`, `internal/auth`, `internal/db`, `internal/githubapp`, `internal/platform` |
| `internal/auth` | `internal/accessfence`, `internal/db`, `internal/githubapp`, `internal/platform` |
| `internal/accessfence` | `internal/db` |
| `internal/analytics` | `internal/db` |
| `internal/jobs` | `internal/db`, `internal/platform` |
| `internal/testutil` | `internal/platform` |
| `internal/db` | none (sqlc output) |
| `internal/githubapp` | `internal/platform` |
| `internal/githubapp/fake` | `internal/githubapp` |
| `internal/platform` | none |

[The Go boundary test](backend/internal/archtest/boundaries_test.go) checks direct imports in production files. Issue domain rules use only the standard library. The application layer cannot import HTTP, GraphQL, gqlgen, GitHub adapters, db, pgx, access fences, ingestion or repositories. This lets tests exercise commands through fake ports. Board and readguard exclude HTTP, GraphQL and gqlgen so resolvers handle transport details.

## Frontend dependencies

[ESLint](apps/web/eslint.config.mjs) enforces these directions under `apps/web/src`. Every feature can use `shared`. Shared code cannot import features. Both layers exclude routes, top-level components and the retired `lib` path. Routes compose the features.

| Feature | Other features it may import |
|---|---|
| issues | None |
| auth | issues |
| repositories | auth, issues |
| board | repositories, issues |
| analytics | repositories, issues |

Use static imports and the `@/` alias across folders. Parent-relative paths, bare `src/` paths and dynamic project imports could bypass these checks.

## Composition roots

Both binaries build their services by hand in `main.go`: no dependency-injection framework. Each loads `platform.LoadConfig()`, opens one `pgxpool` and creates one `db.Queries`.

**`backend/cmd/api`**

- Runs `platform.Migrate` and, when `cfg.Demo` is set, `platform.SeedDemo` before opening the pool.
- Demo mode exposes health, `/auth` and `/graphql`. The GitHub client, `/api` and `/webhooks/github` are not mounted.
- Otherwise it builds the GitHub client, `auth.Service` and `repositories.Service`, then connects repositories to ingestion through callbacks so neither package imports the other's write path:
  - `OnSelect` requests a metadata refresh and an activity sync in the selection's transaction.
  - `OnEligibilityChange` (also used as `auth.Service.OnSignIn`) schedules an eligibility recheck.
  - `SignalActivity` forwards activity signals to ingestion.
- `issues.Service` registers its routes on the `/api` mux and uses `repositories.Service` as its access check. The `/api` mux and `/graphql` sit behind `auth.Handler.Protect`. The webhook handler stays outside it because GitHub authenticates by HMAC signature.

**`backend/cmd/worker`**

- Builds the same `auth.Service` and `repositories.Service`, plus a `jobs.Worker` with `jobs.SystemClock`.
- `ingestion.Deps.Register(worker)` registers the job handlers. `ingestion.StartScheduler` adds periodic work, with `starRefresher` adapting `repositories.Service` to `ingestion.StarRefresher`.
- `ingestion.ReconcileSelections` schedules work for existing selections at startup.
- On shutdown it waits for in-flight jobs to finish or be released before closing the health server.

## Decisions

From #28. Every change follows these:

1. Modular monolith: the API and worker stay separate processes, one PostgreSQL database, no service split, no network RPC.
2. Interfaces (ports) are defined by the package that consumes them. No generic repository, ORM, dependency-injection framework, reflection-based command bus, or shared `ports` package.
3. Lightweight CQRS: explicit commands and queries. Existing SQL views and tables are the read models. Reads perform no business writes; the security bookkeeping that already happens on reads is allowed and documented.
4. Keep the PostgreSQL job queue and its transactional enqueue. No outbox, Kafka, RabbitMQ, SQS or Redis.
5. The #28 refactor excludes schema migrations and SQL rewrites. Later ingestion changes have separate migrations. Keep the database compatible with deployed API and worker versions during rollback. Additive read-only sqlc queries only where an issue says so.
6. Bun 1.4.5 is pinned in `apps/web/package.json` (`packageManager`), the Docker images and CI. Playwright, ESLint and tsc also run on Bun (this replaces the original decision in #28 to keep them on Node 22).
7. Production keeps a separate web process (`apps/web/server.mjs`, running on Bun). Go does not serve the SPA. `/webhooks/github`, `/live` and `/ready` stay reachable only on the API.
8. Observability uses `log/slog` and the Prometheus Go client, served on internal listeners only.
9. The architecture is documented in a tracked root `ARCHITECTURE.md`.
10. sqlc and gqlgen output is regenerated only with `make generate` (the Makefile pins `GOTOOLCHAIN=go1.27.5`; bump the toolchain and gqlgen together, since gqlgen v0.17.74 exited silently and left files missing under newer Go).

## Safety properties

The properties every change must keep are listed in the safety properties table in #28 ("Safety properties that must hold after every PR").

## Local development and testing

| Command | What it runs | Ports |
|---|---|---|
| `(cd apps/web && bun install --frozen-lockfile)` | Installs web dependencies | none |
| `make check` | gofmt, `go vet`, generated-code drift check, web lint, typecheck and build | none |
| `make test` | Go unit tests | none |
| `make test-race` | Go unit tests with the race detector | none |
| `docker compose up -d --build --wait` | Builds and starts db, api, worker and web | 54329 (db), 8080 (api), 3000 (web); internal API metrics 8082 and worker health and metrics 8081 |
| `make test-integration` | Go integration tests (`-tags=integration`) | Uses `DATABASE_URL`, default `postgres://repoorbit:repoorbit@localhost:54329/repoorbit?sslmode=disable` |
| `(cd apps/web && bun run --bun playwright install --with-deps chromium)` | Installs the Playwright browser | none |
| `make test-e2e` | Playwright suite against the compose web (`BASE_URL`, default `http://127.0.0.1:3000`). `demo.spec.ts` runs SQL through `docker compose exec db` | 3000 |
| `make test-e2e-auth` | Sign-in and repository-access tests against a fake GitHub with the API in real-auth mode (`scripts/e2e-auth.sh`) | 9090 (fake GitHub), 8090 (api), 3100 (web); db via `E2E_DB_HOST`, default `localhost:54329` |

If 3000, 8080 or 54329 are taken, add an untracked `compose.override.yaml` that replaces each service's ports with `ports: !override [...]`, then point `DATABASE_URL`, `BASE_URL` and `E2E_DB_HOST` at the new ports.

## Issue writes

`internal/issues/domain` validates drafts and determines step outcomes. The application commands coordinate create, update, recheck and status labels through [three ports](backend/internal/issues/application/ports.go). The outer `issues` package adapts access and credentials (`AccessChecker`), GitHub requests (`IssueGateway`) and PostgreSQL operations (`OperationStore`) to those interfaces. HTTP handlers translate results into status codes and the `RepoOrbit-Write-Disposition` header.

An update checks access, expected state and assignability before reserving an operation. It marks the operation sent before issuing GitHub requests. Settlement reads GitHub back under the issue lock so a competing local projection cannot slip between confirmation and persistence. An inconclusive read can leave the outcome unknown. Recheck the operation before retrying a write.

The expected-state check is a preflight read. GitHub offers no compare-and-swap for this sequence, so another writer can still change the issue between that read and the write. The local lock cannot prevent that race.

## Read side

### Guarded reads (`internal/readguard`)

Every non-demo GraphQL read goes through `backend/internal/readguard`, which takes the authenticated user ID from the caller (never a client-supplied viewer ID) and enforces a fixed four-step order:

1. Capture a user-scoped access fence (`accessfence.TakeSnapshotForUser`) before checking repository access.
2. Check repository access (`RepoAccess.Check(..., fresh=true)`), splitting repositories into allowed and withheld (unverified) while retaining the latest `retryAt`.
3. Execute the caller's read callback (closing rows inside the callback).
4. Re-check `fence.Current`; if the fence moved during the read, discard the read value and invoke the stale handler.

`readguard` exposes `AuthorizeSelected`, `AuthorizePreselected`, `FenceOnly`, and `Run[T]`. Database errors surface as `"database unavailable"`, never as withheld counts or `ACCESS_UNVERIFIED`. GraphQL owns only transport mapping (`null` for unselected/missing/denied single-repository fields, `ACCESS_UNVERIFIED` with `retryAt` for unverified access, `ACCESS_UNVERIFIED` without `retryAt` on mid-read fence movement, empty page with `withheld + allowed` on stale list reads, and skipping access checks in Demo mode). Request-scoped visibility memoization (`repositories.WithRequestVisibility`) deduplicates access checks within a request.

The REST issue guard in `backend/internal/issues` (`checkedAccess`, `access`, `fenceHolds`) is intentionally kept separate from `readguard`: it uses per-repository `accessfence.Take` snapshots that insert fence rows, retries once, maps to HTTP 503/404, wipes private drafts on denial, and also serves commands.

### Read models

- **Board (`internal/board`):** `board.Reader` wraps `GetBoardStatusLabels`, `ListRepositoryBoard`, and the 100-number include cap (`MaxInclude`). The flag and issue rows stay two separate statements (not batched), keeping the Board query count constant regardless of issue count. Status is derived solely in SQL via the `issue_board_states` view, gated by the repository's status-label flag. `backend/graphql/board.go` only authorizes and maps to GraphQL models.
- **Overview and delivery (`internal/analytics`):** `analytics.Load*` computes metrics and rollups inside a `REPEATABLE READ`, read-only PostgreSQL transaction. `gqlgen` binds analytics types directly as GraphQL models, so no separate mapping layer is added.

### Projection owner

`backend/internal/ingestion` is the single owner of issue projection writes (`ProjectIssue`, `ProjectConfirmedIssue`, `LockIssue`, and deletion with tombstones). Both background sync jobs and confirmed Issue command writes call it; `internal/issues` imports `internal/ingestion`, never the reverse, so there is no import cycle.

### Intentional read-path side effects

Reads perform no business writes. The following security and scheduling bookkeeping side effects remain on the read path on purpose:

- **User token refresh:** `UpdateUserTokens` under a row lock when an access token is refreshed during an access check.
- **Revoke and `InvalidateAccess`:** redacts write-operation drafts, deletes sessions, wipes tokens, and bumps access fences when GitHub rejects a token or access is revoked.
- **Installation sync:** `BumpAccess`, `PruneInstallations`, and `UpsertInstallation` when live installation visibility changes.
- **Eligibility-triggered job resume:** eligibility change → `RecheckEligibility` → `jobs.Resume`, so a GraphQL read can resume paused ingestion jobs.
- **Draft wipe on denial:** private-repository drafts are wiped when a check observes denial.
- **REST fence rows:** `access_fences` rows inserted by REST `accessfence.Take`.

## Deployment

A separate Bun web process runs `apps/web/server.mjs` on Bun 1.4.5 in `oven/bun:1.4.5-alpine` as user `bun`, with no node_modules at runtime. It serves static files from `dist/client` with an `_shell.html` fallback and proxies `/auth`, `/api` and `/graphql` to the API, streaming bodies so the API enforces its own request limits. Go does not serve the SPA; a separate web process keeps the option of per-route server rendering. `/webhooks/github`, `/live` and `/ready` are reachable only on the API.

Vite, Playwright, ESLint and tsc run on Bun through `bun run --bun`; without `--bun`, their `node` shebangs pick up a local Node. The behavior of `server.mjs` is pinned on Bun by `apps/web/tests/server-parity.spec.ts`.

## Observability

The API logs JSON request records with method, route, status class, duration and request ID. Worker records include job kind, attempt, duration in seconds and outcome. Use route patterns and bounded categories for metrics to keep individual identifiers out of labels.

Scrape `/metrics` on the internal API listener (8082 in Compose) and worker listener (8081). Keep both private. The `repoorbit_` families cover HTTP counts and latency, job claims, outcomes, lease losses, deferrals and duration, GitHub requests, latency, rate limits and quota, issue writes and rechecks, and sync coverage, lag and pending children. See [local scrape commands](README.md#metrics).

## Rollback

For a single regression, roll back the affected phase on a branch and run its tests before redeploying.

- **Observability (#26)**. Remove scrape targets when reverting the instrumentation and listener configuration.
- **Frontend (#23–#25)**. Restore routes and editors first, then feature clients and shared modules with their lint rules. Rebuild the web image and rerun Playwright.
- **Reads and ingestion (#21–#22)**. Restore callers with their original transaction, mapping and guard code. Run integration tests against an isolated database.
- **Issue writes (#17–#18)**. Restore command handlers before removing domain rules. Preserve recorded operations and reconcile unknown writes before retrying. Run issue integration tests.
- **Web tooling and runtime (#19–#20)**. Revert the Bun-only tooling change, then the Bun runtime change (#20) and the package-manager change (#19), to return to npm and Node. `server.mjs` is no longer tested on Node, so restore the Node half of the parity spec first and run it. No data or schema is involved.
