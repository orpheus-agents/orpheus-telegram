#!/bin/sh
set -eu

gate="$PWD/tools/with-packages.sh"
checks="$PWD/tools/go.mk"
dir=$(mktemp -d)
trap 'rm -r "$dir"' EXIT
cd "$dir"
go mod init example.com/checks

# No packages, even with Go fixtures.
sh "$gate" false
mkdir testdata
echo 'package fixture' > testdata/fixture.go
sh "$gate" false

# Run the requested command and preserve its exit status.
echo 'package example' > example.go
sh "$gate" touch checked
test -f checked
status=0
sh "$gate" sh -c 'exit 42' || status=$?
test "$status" -eq 42

# Libraries without test binaries have no entry point for deadcode.
make -f "$checks" deadcode build
cat > example_test.go <<'GO'
package example

import "testing"

func TestExample(t *testing.T) {}
GO
echo 'func unused() {}' >> example.go
if make -f "$checks" deadcode > log 2>&1; then
    echo "Expected deadcode to report unused()"
    exit 1
fi
grep -q 'unreachable func: unused' log
