#!/bin/sh
set -eu

tmp=$(mktemp -d)
trap 'rm -r "$tmp"' EXIT

# Control both identities independently of the caller running the test.
printf '#!/bin/sh\necho "$TEST_UID"\n' > "$tmp/id"
chmod +x "$tmp/id"
export PATH="$tmp:$PATH" TEST_UID=1000
make -s tools-build ORPHEUS_UID=1000 COMPOSE=echo > "$tmp/log"
grep -qx 'build tools' "$tmp/log"

for uid in 0 00; do
    if make tools-build ORPHEUS_UID="$uid" COMPOSE=true > "$tmp/log" 2>&1; then
        echo "Accepted container UID $uid"
        exit 1
    fi
    grep -q "Run make as a non-root user" "$tmp/log"
done

export TEST_UID=0
if make tools-build ORPHEUS_UID=1000 COMPOSE=true > "$tmp/log" 2>&1; then
    echo "Accepted root on the host"
    exit 1
fi
grep -q "Run make as a non-root user" "$tmp/log"
