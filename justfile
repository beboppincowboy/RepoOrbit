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

# Run frontend unit tests (Vitest)
test-unit-web:
    make test-unit-web

# Run Go unit test coverage
coverage-backend:
    make coverage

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

# Run the full CI pipeline locally (mirrors .github/workflows/ci.yml)
ci: check test test-race test-unit-web up test-integration-race test-e2e test-e2e-auth
