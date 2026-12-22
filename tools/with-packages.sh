#!/bin/sh
set -eu

packages=$(go list ./...)
if [ -z "$packages" ]; then
    echo "No Go packages found. Skipping package checks."
    exit 0
fi
exec "$@"
