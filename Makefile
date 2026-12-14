export GOTOOLCHAIN := go1.27.5
DATABASE_URL ?= postgres://repoorbit:repoorbit@localhost:54329/repoorbit?sslmode=disable
.PHONY: check generate test test-integration test-integration-race test-integration-ci test-e2e test-e2e-auth test-race coverage coverage-integration test-unit-web coverage-web coverage-e2e-web coverage-merge-web vuln

generate:
	cd backend && go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.29.0 generate && go tool gqlgen generate
check:
	cd backend && test -z "$$(gofmt -l $$(find . -name '*.go' -not -name 'generated.go'))" && go vet ./...
	@tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; cp -R backend/internal/db "$$tmp/db"; cp -R backend/graphql/model "$$tmp/model"; cp backend/graphql/generated.go "$$tmp/generated.go"; cp backend/graphql/schema.resolvers.go "$$tmp/resolvers.go"; $(MAKE) generate && diff -ru "$$tmp/db" backend/internal/db && diff -ru "$$tmp/model" backend/graphql/model && diff -u "$$tmp/generated.go" backend/graphql/generated.go && diff -u "$$tmp/resolvers.go" backend/graphql/schema.resolvers.go
	cd apps/web && bun run lint && bun run typecheck && bun run build
	$(MAKE) vuln
# Fails when the code reaches a known vulnerability in the Go toolchain or a module.
vuln:
	cd backend && go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
test:
	cd backend && go test ./...
test-integration:
	cd backend && DATABASE_URL='$(DATABASE_URL)' go test -tags=integration ./...
test-integration-race:
	cd backend && DATABASE_URL='$(DATABASE_URL)' go test -race -tags=integration -count=1 ./...
test-integration-ci:
	cd backend && DATABASE_URL='$(DATABASE_URL)' go run gotest.tools/gotestsum@v1.13.0 --junitfile junit.xml -- -race -tags=integration -count=1 -covermode=atomic -coverpkg=./... -coverprofile=coverage-integration.out ./...
	cd backend && ../scripts/filter-go-coverage.sh coverage-integration.out coverage-integration-business.out
	cd backend && go tool cover -func=coverage-integration-business.out
	cd backend && go tool cover -html=coverage-integration-business.out -o coverage-integration-business.html
test-e2e-auth:
	./scripts/e2e-auth.sh
test-e2e:
	cd apps/web && bun run test:e2e
test-race:
	cd backend && go test -race ./...
coverage:
	cd backend && go test -covermode=atomic -coverpkg=./... -coverprofile=coverage.out ./...
	cd backend && ../scripts/filter-go-coverage.sh coverage.out coverage-business.out
	cd backend && go tool cover -func=coverage-business.out
	cd backend && go tool cover -html=coverage-business.out -o coverage-business.html
coverage-integration:
	cd backend && DATABASE_URL='$(DATABASE_URL)' go test -tags=integration -covermode=atomic -coverpkg=./... -coverprofile=coverage-integration.out ./...
	cd backend && ../scripts/filter-go-coverage.sh coverage-integration.out coverage-integration-business.out
	cd backend && go tool cover -func=coverage-integration-business.out
test-unit-web:
	cd apps/web && bun run test:unit
coverage-web:
	cd apps/web && bun run test:coverage
coverage-e2e-web:
	cd apps/web && bun run coverage:e2e:report
coverage-merge-web:
	cd apps/web && bun run coverage:merge
