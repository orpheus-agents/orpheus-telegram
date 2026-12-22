#!/bin/sh
set -eu

gate="$PWD/tools/with-packages.sh"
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
