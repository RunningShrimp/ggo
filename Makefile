GO ?= go
MODULES = $(shell $(GO) list -m -f '{{.Dir}}')

.PHONY: test test-race vet lint bench check audit cover build dev-up dev-down

## test: run all unit tests across go.work modules
test:
	@set -e; for d in $(MODULES); do echo "--- test $$d ---"; (cd "$$d" && $(GO) test ./...); done

## test-race: run all tests with race detector and coverage across go.work modules
test-race:
	@set -e; for d in $(MODULES); do echo "--- test-race $$d ---"; (cd "$$d" && $(GO) test -race -count=1 -cover ./...); done

## vet: static analysis across go.work modules
vet:
	@set -e; for d in $(MODULES); do echo "--- vet $$d ---"; (cd "$$d" && $(GO) vet ./...); done

## lint: golangci-lint v2 across go.work modules (install separately)
lint:
	@set -e; for d in $(MODULES); do echo "--- lint $$d ---"; (cd "$$d" && golangci-lint run --config "$(CURDIR)/.golangci.yml" ./...); done

## bench: core/httpx hot-path benchmarks (count=6 for benchstat comparison)
bench:
	cd core && $(GO) test -bench=. -benchmem -count=6 ./httpx/...

## audit: run ggo static analysis audit across go.work modules
audit:
	@set -e; bin="$$(mktemp "$${TMPDIR:-/tmp}/ggo-audit.XXXXXX")"; trap 'rm -f "$$bin"' EXIT; \
	(cd cmd/ggo && $(GO) build -o "$$bin" .); \
	for d in $(MODULES); do echo "--- audit $$d ---"; "$$bin" check --mode=audit --format=json --root "$$d"; done

## check: one-shot gate used by CI and agents (build + vet + race tests)
check: build vet test-race

## cover: core coverage profile
cover:
	cd core && $(GO) test -race -coverprofile=../coverage.txt -covermode=atomic ./...
	$(GO) tool cover -func=coverage.txt | tail -5

## build: compile all packages across go.work modules
build:
	@set -e; out="$$(mktemp -d)"; trap 'rm -rf "$$out"' EXIT; \
	for d in $(MODULES); do echo "--- build $$d ---"; \
	if (cd "$$d" && $(GO) list -f '{{.Name}}' ./...) | grep -qx main; then \
		(cd "$$d" && $(GO) build -o "$$out/" ./...); \
	else \
		(cd "$$d" && $(GO) build ./...); \
	fi; done

## dev-up: start local postgres and aspire dashboard via podman compose
dev-up:
	podman compose -f compose.yaml up -d

## dev-down: stop local postgres and aspire dashboard
dev-down:
	podman compose -f compose.yaml down
