COMPOSE = docker compose
RUN = $(COMPOSE) run --rm --no-deps tools
export ORPHEUS_UID ?= $(shell if [ "$$(uname -s)" = Linux ]; then id -u; else echo 1000; fi)
export ORPHEUS_GID ?= $(shell if [ "$$(uname -s)" = Linux ]; then id -g; else echo 1000; fi)
export ORPHEUS_TOOLS_IMAGE := orpheus-telegram-tools:$(shell cksum < .docker/tools/Dockerfile | awk '{print $$1 "-" $$2}')-$(ORPHEUS_UID)-$(ORPHEUS_GID)

.PHONY: check-user tools tools-build fix gofix tidy-check config-check vuln check

tools tools-build: check-user
check-user:
	@test "$$(id -u)" -gt 0 && test "$$ORPHEUS_UID" -gt 0 || { echo "Run make as a non-root user with a positive ORPHEUS_UID" >&2; exit 1; }

tools:
	@docker image inspect "$(ORPHEUS_TOOLS_IMAGE)" >/dev/null 2>&1 || $(COMPOSE) build tools
tools-build:
	$(COMPOSE) build tools

tidy-check: tools
	$(RUN) go mod tidy -diff

config-check: tools
	$(RUN) golangci-lint config verify
	$(RUN) hadolint .docker/tools/Dockerfile .docker/app/prod/Dockerfile

vuln: tools
	$(RUN) trivy fs --no-progress --db-repository ghcr.io/aquasecurity/trivy-db:2 --db-repository mirror.gcr.io/aquasec/trivy-db:2 --scanners vuln,misconfig --exit-code 1 --severity HIGH,CRITICAL --skip-dirs .git --skip-dirs .live .

fix: tools
	$(RUN) golangci-lint fmt

gofix: tools
	$(RUN) sh tools/with-packages.sh go fix ./...

.PHONY: test-integration
test-integration: tools
	$(COMPOSE) --profile test up -d --wait test-db
	$(RUN) env TEST_DATABASE_URL=postgres://tester:localtest@test-db/telegram_test?sslmode=disable go test -count=1 -race ./...

check: tidy-check config-check generate-check vuln test-integration
	$(RUN) sh tools/test-with-packages.sh
	$(RUN) sh tools/with-packages.sh make -f tools/go.mk check

.PHONY: generate generate-check
generate: tools
	$(RUN) sqlc generate
generate-check: tools
	$(RUN) sh -ec 'dir=$$(mktemp -d); cp -R migrations internal sqlc.yaml "$$dir"; cd "$$dir"; rm -rf internal/store/db; sqlc generate; diff -ru -x "*_test.go" /app/internal/store/db internal/store/db'

.PHONY: image smoke
IMAGE ?= orpheus-telegram:local
image:
	docker build -f .docker/app/prod/Dockerfile -t $(IMAGE) .
smoke: image
	$(COMPOSE) --profile test up -d --wait test-db
	docker run --rm --network "container:$$($(COMPOSE) --profile test ps -q test-db)" \
		-e "DATABASE_URL=postgres://tester:localtest@127.0.0.1/telegram_test?sslmode=disable" $(IMAGE) migrate up
