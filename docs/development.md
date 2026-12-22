# Local checks

Install Make and Docker with the Compose plugin. Run `make check` from the
repository root. The first run builds the tools image and downloads the Trivy
database. You can run `make fix gofix` to format Go files and apply Go fixes.

The checks validate the module, linter configuration and Dockerfile, scan for
vulnerabilities, and test package detection. When `go list ./...` finds packages
in the Linux container, the checks also run Go fix diagnostics, vet, linters,
tests with and without the race detector, govulncheck and a build. Dead code
analysis also requires a command or a test binary as an entry point.

Run Make as a non-root user. On Linux the tools use your UID and primary GID.
On other systems both default to 1000. Each Compose project keeps separate Go
module and tool caches per UID and GID pair. Changing either ID starts with
fresh caches. Switching back reuses the previous pair's caches.
