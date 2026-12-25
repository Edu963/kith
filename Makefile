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

.PHONY: all build test test-race lint integration dev-up dev-stop dev-reset dev-down dev-users run image clean cover check-deploy check-workflows check-release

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
	$(GOLANGCI_LINT) run ./...

# Starts the local chat server (Synapse, :8008) and the chat app (Element Web, :8080).
dev-up:
	$(COMPOSE) up -d --wait synapse element

# Stops the dev stack and keeps everything (users, rooms, kith's keys).
dev-stop:
	-pkill -x kith
	$(COMPOSE) stop

# Deletes the dev stack's data AND kith's local data (./data), for a clean start.
# kith's saved encryption keys belong to the old chat server, so both go together.
dev-reset:
	-pkill -x kith
	$(COMPOSE) down -v
	rm -rf data

# Kept for compatibility: same as dev-reset.
dev-down: dev-reset

# Creates @alice (admin, password alice-dev-password) and @kith (kith-dev-password).
dev-users: dev-up
	$(GO) run -tags $(TAGS) ./dev/devusers

integration: dev-up
	KITH_IT_HOMESERVER=http://localhost:8008 KITH_IT_SHARED_SECRET=kith-dev-shared-secret \
		$(GO) test -tags "$(TAGS) integration" -count=1 -timeout 15m -v ./test/integration/...

run: build
	KITH_MATRIX_PASSWORD=kith-dev-password KITH_PICKLE_KEY=kith-dev-pickle-key ./bin/kith run -config dev/kith.dev.yaml

# Validation tools run from pinned images, so local runs and CI match.
KUSTOMIZE_IMAGE   ?= registry.k8s.io/kustomize/kustomize:v5.8.3
KUBECONFORM_IMAGE ?= ghcr.io/yannh/kubeconform:v0.8.0
PROMETHEUS_IMAGE  ?= prom/prometheus:v3.17.0
ACTIONLINT_IMAGE  ?= rhysd/actionlint:1.7.12
GORELEASER_IMAGE  ?= goreleaser/goreleaser:v2.20.7
DOCKER_RUN := docker run --rm -v $(CURDIR):/src:ro,z -w /src

# Validates the deployment examples: Kubernetes manifests (schema, strict),
# Prometheus rules, both Compose profiles, and that the two kith.yaml copies match.
check-deploy:
	diff -u deploy/compose/kith.yaml deploy/kubernetes/kith.yaml
	$(DOCKER_RUN) $(KUSTOMIZE_IMAGE) build deploy/kubernetes \
		| docker run --rm -i $(KUBECONFORM_IMAGE) -strict -summary -kubernetes-version 1.31.0 -
	$(DOCKER_RUN) --entrypoint promtool $(PROMETHEUS_IMAGE) check rules deploy/prometheus/alerts.yml
	KITH_VERSION=0.0.0 docker compose -f deploy/compose/docker-compose.yml config -q
	KITH_VERSION=0.0.0 docker compose -f deploy/compose/docker-compose.yml --profile postgres config -q

# Lints the GitHub workflows and checks every action is pinned to a commit SHA
# with its version in a comment (Dependabot keeps the pins current).
check-workflows:
	$(DOCKER_RUN) $(ACTIONLINT_IMAGE) -color
	@! grep -nE 'uses: [^ ]+@[^ ]+' .github/workflows/*.yml | grep -vE '@[0-9a-f]{40} # v[0-9]' \
		|| { echo "unpinned actions above: pin to a full commit SHA with a # vX.Y.Z comment"; exit 1; }

# Validates .goreleaser.yaml.
check-release:
	$(DOCKER_RUN) $(GORELEASER_IMAGE) check

image:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t kith:dev .

clean:
	rm -rf bin dist coverage.out
