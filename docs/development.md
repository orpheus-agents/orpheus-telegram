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

## Verify a release

After the tag workflow publishes the image, check Docker Hub before
updating deployment examples. Set `version` to the tag without the leading
`v`. Confirm that both Linux architectures are present and that the image
revision matches the tagged commit.

```sh
image="retailcrm/orpheus-telegram:${version:?set version}"
docker buildx imagetools inspect "$image"
docker pull "$image"
test "$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")" = "$(git rev-parse "v$version^{commit}")"
```
