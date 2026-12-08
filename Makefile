GO ?= go

.PHONY: test test-race vet lint bench check cover build

## test: run all unit tests
test:
	$(GO) test ./...

## test-race: run all tests with race detector and coverage (Phase-1 DoD gate)
test-race:
	$(GO) test -race -cover ./...

## vet: static analysis
vet:
	$(GO) vet ./...

## lint: golangci-lint (install separately)
lint:
	golangci-lint run

## bench: core hot-path benchmarks (count=6 for benchstat comparison)
bench:
	$(GO) test -bench=. -benchmem -count=6 ./core/...

## check: one-shot gate used by CI and agents (build + vet + race tests)
check: build vet test-race

## cover: coverage profile
cover:
	$(GO) test -race -coverprofile=coverage.txt -covermode=atomic ./...
	$(GO) tool cover -func=coverage.txt | tail -5

## build: compile all packages
build:
	$(GO) build ./...
