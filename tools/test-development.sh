#!/bin/sh
set -eu

tmp=$(mktemp -d)
trap 'rm -r "$tmp"' EXIT

# Stub Compose so a missing guard would let the build succeed.
for uid in 0 00; do
    if make tools-build ORPHEUS_UID="$uid" COMPOSE=true > "$tmp/log" 2>&1; then
        echo "Accepted container UID $uid"
        exit 1
    fi
    grep -q "Run make as a non-root user" "$tmp/log"
done

printf '#!/bin/sh\necho 0\n' > "$tmp/id"
chmod +x "$tmp/id"
if PATH="$tmp:$PATH" make tools-build ORPHEUS_UID=1000 COMPOSE=true > "$tmp/log" 2>&1; then
    echo "Accepted root on the host"
    exit 1
fi
grep -q "Run make as a non-root user" "$tmp/log"
