# List available recipes
default:
    @just --list

# Regenerate sqlc and GraphQL code
generate:
    make generate

# Run formatting, vet, codegen drift, web lint/typecheck/build, and govulncheck
check:
    make check

# Run Go vulnerability check
vuln:
    make vuln

# Run Go unit tests
test:
    make test

# Run Go unit tests with race detector
test-race:
    make test-race

# Run Go integration tests (requires Postgres)
test-integration:
    make test-integration

# Run Go integration tests with race detector (requires Postgres)
test-integration-race:
    make test-integration-race

# Run Go integration tests with race detector and coverage (matches CI)
test-integration-ci:
    make test-integration-ci

# Run frontend unit tests (Vitest)
test-unit-web:
    make test-unit-web

# Run Go unit test coverage
coverage-backend:
    make coverage

# Run Go integration test coverage (requires Postgres)
coverage-integration:
    make coverage-integration

# Run frontend unit test coverage (Vitest)
coverage-web:
    make coverage-web

# Generate frontend E2E coverage report (Playwright)
coverage-e2e-web:
    make coverage-e2e-web

# Merge frontend unit and E2E coverage reports
coverage-merge-web:
    make coverage-merge-web

# Run backend integration coverage and frontend coverage
coverage:
    make coverage-integration
    make coverage-web

# Run Playwright E2E tests (requires stack running)
test-e2e:
    make test-e2e

# Run E2E auth script (requires stack running)
test-e2e-auth:
    make test-e2e-auth

# Run k6 GraphQL load test (requires stack running)
test-load:
    k6 run tests/load/graphql.js

# Build and start local Docker Compose stack
up:
    docker compose up -d --build --wait

# Stop local Docker Compose stack
down:
    docker compose down

# Run E2E tests with coverage against a coverage build, then write coverage/e2e (matches CI's e2e-tests job)
coverage-e2e:
    VITE_COVERAGE=1 docker compose up -d --build --wait
    cd apps/web && bun run coverage:e2e:clean
    VITE_COVERAGE=1 PW_COVERAGE=1 make test-e2e
    VITE_COVERAGE=1 PW_COVERAGE=1 make test-e2e-auth
    make coverage-e2e-web

# Run the full CI pipeline locally (mirrors .github/workflows/ci.yml, including merged Unit + E2E coverage)
ci: check test test-race coverage-web coverage-e2e test-integration-ci coverage-merge-web
