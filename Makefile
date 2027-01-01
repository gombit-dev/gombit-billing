.DEFAULT_GOAL := help
.PHONY: help fmt-check vet lint test race test-integration test-example test-sandbox vuln tidy-check check

## help: list the targets
help:
	@grep -hE '^## [a-z][a-z-]*:' $(MAKEFILE_LIST) | sed -E 's/^## /  make /'

## fmt-check: fail if any file is not gofmt-formatted
fmt-check:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "not gofmt-formatted:"; echo "$$out"; exit 1; fi

## vet: run go vet
vet:
	go vet ./...
	cd examples/gombit-saas && go vet ./...

## lint: run golangci-lint (version pinned in .github/workflows/ci.yml)
lint:
	golangci-lint run ./...
	cd examples/gombit-saas && golangci-lint run ./...

## test: run the tests, uncached; PostgreSQL, MySQL and stripe-mock are skipped without a server
test:
	go test ./... -count=1
	cd examples/gombit-saas && go test ./... -count=1

## race: run the tests with the race detector
race:
	go test -race ./... -count=1
	cd examples/gombit-saas && go test -race ./... -count=1

## test-integration: run the tests with the race detector on all three databases and stripe-mock, and check the migrations (needs Docker and Atlas)
test-integration:
	scripts/test-integration.sh -race -count=1

## test-example: migrate, build and run the example, and compare its contract and client (needs Atlas and Node.js)
test-example:
	scripts/test-example.sh

## test-sandbox: run a whole subscription with the real Stripe, in a sandbox (needs its key, the Stripe CLI and jq)
test-sandbox:
	scripts/test-sandbox.sh

## vuln: check the code and its dependencies for known vulnerabilities
vuln:
	govulncheck ./...
	cd examples/gombit-saas && govulncheck ./...

## tidy-check: fail if go mod tidy would change something, and build without a C compiler
tidy-check:
	go mod tidy -diff && go mod verify
	cd examples/gombit-saas && go mod tidy -diff
	cd internal/atlas && go mod tidy -diff && go vet ./...
	CGO_ENABLED=0 go build ./...

## check: the checks of CI, with one version of everything
check: fmt-check vet lint tidy-check test test-integration test-example vuln
