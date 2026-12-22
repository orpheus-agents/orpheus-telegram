# Local checks

Install Make and Docker with the Compose plugin. Run `make check` from the
repository root. The first run builds the tools image and downloads the Trivy
database. You can run `make fix gofix` to format Go files and apply Go fixes.

The checks validate the module, linter configuration and Dockerfile, scan for
vulnerabilities, and test package detection. When `go list ./...` finds packages
in the Linux container, the checks also run Go fix diagnostics, vet, linters,
tests with and without the race detector, govulncheck and a build. Dead code
analysis also requires a command or a test binary as an entry point.

Run `make smoke` after changing startup, validation or migrations. The
production image uses a disposable PostgreSQL database owned by a non-admin
role and a local Telegram fixture on an isolated Docker network. The test
checks migrations, successful validation, interrupted validation and
graceful shutdown during long polling.

Run Make as a non-root user. On Linux, Make detects your UID and primary GID.
On other systems it defaults to 1000:1000. Each Compose project keeps separate
caches per UID and GID pair. Changing either ID starts with fresh caches.

Docker Compose defaults to 1000:1000 when run directly. To use your Linux
IDs, run `export ORPHEUS_UID=$(id -u) ORPHEUS_GID=$(id -g)` before building
and running the containers.
