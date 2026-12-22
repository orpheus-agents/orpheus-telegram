.PHONY: check gofix-check lint deadcode test test-go-race govulncheck build

check: gofix-check lint deadcode test test-go-race govulncheck build

gofix-check:
	@set -e; diff=$$(go fix -diff ./...); test -z "$$diff" || { echo "$$diff"; exit 1; }

lint:
	go vet ./...
	golangci-lint run ./...

deadcode:
	@set -e; unused=$$(deadcode -test ./...); test -z "$$unused" || { echo "$$unused"; exit 1; }

test:
	go test ./...

test-go-race:
	go test -race ./...

govulncheck:
	govulncheck ./...

build:
	go build -trimpath -o /tmp/ ./...
