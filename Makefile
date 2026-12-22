COMPOSE = docker compose
RUN = $(COMPOSE) run --rm --no-deps tools
export ORPHEUS_UID ?= $(shell if [ "$$(uname -s)" = Linux ]; then id -u; else echo 1000; fi)
export ORPHEUS_GID ?= $(shell if [ "$$(uname -s)" = Linux ]; then id -g; else echo 1000; fi)
export ORPHEUS_TOOLS_IMAGE := orpheus-telegram-tools:$(shell cksum < .docker/tools/Dockerfile | awk '{print $$1 "-" $$2}')-$(ORPHEUS_UID)-$(ORPHEUS_GID)

.PHONY: tools tools-build fix gofix tidy-check gofix-check config-check lint deadcode test test-go-race vuln govulncheck build check

tools:
	@docker image inspect "$(ORPHEUS_TOOLS_IMAGE)" >/dev/null 2>&1 || $(COMPOSE) build tools
tools-build:
	$(COMPOSE) build tools

tidy-check: tools
	$(RUN) go mod tidy -diff

config-check: tools
	$(RUN) golangci-lint config verify
	$(RUN) hadolint .docker/tools/Dockerfile

vuln: tools
	$(RUN) trivy fs --no-progress --db-repository ghcr.io/aquasecurity/trivy-db:2 --db-repository mirror.gcr.io/aquasec/trivy-db:2 --scanners vuln,misconfig --exit-code 1 --severity HIGH,CRITICAL --skip-dirs .git --skip-dirs .live .

GO_SOURCE := $(shell find . -name '*.go' -type f -print -quit)

fix: tools
	$(RUN) golangci-lint fmt

gofix: tools
ifneq ($(GO_SOURCE),)
	$(RUN) go fix ./...
endif

gofix-check: tools
	$(RUN) sh -ec 'diff=$$(go fix -diff ./...); test -z "$$diff" || { echo "$$diff"; exit 1; }'

lint: tools
	$(RUN) go vet ./...
	$(RUN) golangci-lint run ./...

deadcode: tools
	$(RUN) sh -ec 'unused=$$(deadcode -test ./...); test -z "$$unused" || { echo "$$unused"; exit 1; }'

test: tools
	$(RUN) go test ./...

test-go-race: tools
	$(RUN) go test -race ./...

govulncheck: tools
	$(RUN) govulncheck ./...

build: tools
	$(RUN) go build -trimpath -o /tmp/ ./...

check: tidy-check config-check vuln
ifneq ($(GO_SOURCE),)
check: gofix-check lint deadcode test test-go-race govulncheck build
else
check:
	@echo "No Go sources yet. Skipped package checks."
endif
