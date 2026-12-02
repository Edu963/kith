SHELL := /bin/bash
GO ?= go
GOLANGCI_LINT ?= $(shell command -v $(shell go env GOPATH)/bin/golangci-lint 2>/dev/null || command -v golangci-lint)
COMPOSE ?= docker compose -f dev/docker-compose.yml
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)
# goolm: pure-Go olm implementation, so no cgo or libolm is needed.
TAGS := goolm

export CGO_ENABLED := 0

.PHONY: all build test test-race lint integration dev-up dev-down dev-users run image clean cover

all: lint test build

build:
	$(GO) build -tags $(TAGS) -trimpath -ldflags "$(LDFLAGS)" -o bin/kith ./cmd/kith

test:
	$(GO) test -tags $(TAGS) -count=1 ./...

test-race:
	CGO_ENABLED=1 $(GO) test -tags $(TAGS) -race -count=1 ./...

cover:
	$(GO) test -tags $(TAGS) -coverprofile=coverage.out ./... && $(GO) tool cover -func=coverage.out | tail -1

lint:
	$(GOLANGCI_LINT) run --build-tags $(TAGS) ./...

dev-up:
	$(COMPOSE) up -d --wait synapse

dev-down:
	$(COMPOSE) down -v

# Creates @alice (admin, password alice-dev-password) and @kith (kith-dev-password).
dev-users: dev-up
	$(GO) run -tags $(TAGS) ./dev/devusers

integration: dev-up
	KITH_IT_HOMESERVER=http://localhost:8008 KITH_IT_SHARED_SECRET=kith-dev-shared-secret \
		$(GO) test -tags "$(TAGS) integration" -count=1 -timeout 15m -v ./test/integration/...

run: build
	KITH_MATRIX_PASSWORD=kith-dev-password KITH_PICKLE_KEY=kith-dev-pickle-key ./bin/kith run -config dev/kith.dev.yaml

image:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t kith:dev .

clean:
	rm -rf bin dist coverage.out
