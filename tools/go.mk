.PHONY: check gofix-check lint deadcode test test-go-race govulncheck build

check: gofix-check lint deadcode test test-go-race govulncheck build

gofix-check:
	go fix -diff ./...

lint:
	go vet ./...
	golangci-lint run ./...

deadcode:
	@set -e; mains=$$(go list -test -f '{{if eq .Name "main"}}{{.ImportPath}}{{end}}' ./...); \
	if [ -z "$$mains" ]; then echo "No commands or test binaries. Skipping deadcode."; exit 0; fi; \
	unused=$$(deadcode -test ./...); test -z "$$unused" || { echo "$$unused"; exit 1; }

test:
	go test ./...

test-go-race:
	go test -race ./...

govulncheck:
	govulncheck ./...

build:
	go build -trimpath -o /dev/null ./...
