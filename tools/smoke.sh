#!/bin/sh
set -eu

image=$1
net=telegram-smoke-$$
tmp=$(mktemp -d)
cleanup() {
    docker rm -f "$net-app" "$net-api" "$net-db" >/dev/null 2>&1 || true
    docker network rm "$net" >/dev/null 2>&1 || true
    rm -r "$tmp"
}
trap cleanup EXIT
[ "$(docker image inspect -f '{{.Config.User}}' "$image")" = '65532:65532' ]
docker network create --internal "$net" >/dev/null
docker run -d --name "$net-db" --network "$net" --network-alias db \
    --tmpfs /var/lib/postgresql/data -e POSTGRES_PASSWORD=localtest postgres:16.10 >/dev/null
docker run -d --name "$net-api" --network "$net" --network-alias api.telegram.org --network-alias core.test \
    --sysctl net.ipv4.ip_unprivileged_port_start=0 \
    -v "$PWD/tools/smoke-server.py:/fixture.py:ro" "$ORPHEUS_TOOLS_IMAGE" \
    sh -ec 'openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=api.telegram.org \
        -addext subjectAltName=DNS:api.telegram.org,DNS:core.test -keyout /tmp/test.key -out /tmp/test.crt 2>/dev/null
        exec python3 /fixture.py' >/dev/null
wait_for() {
    i=0
    until "$@"; do
        i=$((i + 1))
        if [ "$i" -ge 25 ]; then
            docker logs "$net-api"
            docker logs "$net-app" 2>/dev/null || true
            exit 1
        fi
        sleep 1
    done
}
api_logged() { docker logs "$net-api" 2>&1 | grep -qx "$1"; }
wait_for docker exec "$net-db" pg_isready -h 127.0.0.1 -U postgres
docker exec -i "$net-db" psql -v ON_ERROR_STOP=1 -U postgres <<'SQL'
CREATE ROLE connector LOGIN PASSWORD 'localtest';
CREATE DATABASE telegram OWNER connector;
SQL
wait_for api_logged ready
docker cp "$net-api:/tmp/test.crt" "$tmp/test.crt"
chmod 644 "$tmp/test.crt"
cat > "$tmp/test.env" <<'ENV'
DATABASE_URL=postgres://connector:localtest@db/telegram?sslmode=disable
ORPHEUS_BASE_URL=https://core.test
ORPHEUS_API_KEY=test
TELEGRAM_BOT_TOKEN=123:xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx
WORKFLOWS_DIR=/app/workflows
SSL_CERT_FILE=/test.crt
ENV
app() {
    mode=$1
    shift
    docker run "$@" --read-only --cap-drop=ALL --security-opt=no-new-privileges --network "$net" --env-file "$tmp/test.env" \
        -v "$PWD/workflows:/app/workflows:ro" -v "$tmp/test.crt:/test.crt:ro" "$image" "$mode"
}
docker run --rm --network "$net" --env-file "$tmp/test.env" "$image" migrate up
app validate --rm
docker exec "$net-api" touch /tmp/incompatible
exited() { [ "$(docker inspect -f '{{.State.Status}}' "$net-app")" = exited ]; }
for cmd in validate serve; do
    app "$cmd" -d --name "$net-app" >/dev/null
    wait_for exited
    [ "$(docker inspect -f '{{.State.ExitCode}}' "$net-app")" = 1 ]
    docker logs "$net-app" 2>&1 | grep -q incompatible_harness
    docker rm "$net-app" >/dev/null
done
docker exec "$net-api" rm /tmp/incompatible
if app validate --rm -e WORKFLOWS_DIR=/missing >/dev/null 2>&1; then
    echo 'Accepted a missing workflow directory'
    exit 1
fi
check_stop() {
    app "$1" -d --name "$net-app" >/dev/null
    if [ "$1" = serve ]; then
        wait_for api_logged "waiting catalog"
        if api_logged "waiting getUpdates" || docker exec "$net-app" /orpheus-telegram healthcheck; then
            echo "Became ready or polled before catalog validation"
            exit 1
        fi
        docker exec "$net-api" rm /tmp/offline
    fi
    wait_for api_logged "waiting $2"
    if [ "$1" = serve ]; then
        docker exec "$net-app" /bin/sleep 0
        docker exec "$net-app" /orpheus-telegram healthcheck
        docker exec "$net-api" python3 -c "import urllib.request as u; assert b'orpheus_telegram_last_poll_timestamp_seconds' in u.urlopen('http://$net-app:8080/metrics',timeout=3).read()"
    fi
    docker stop -t 10 "$net-app" >/dev/null
    code=$(docker inspect -f '{{.State.ExitCode}}' "$net-app")
    [ "$code" = "$3" ] || { echo "$1 exited with $code, expected $3"; exit 1; }
    docker rm "$net-app" >/dev/null
}
docker exec "$net-api" touch /tmp/offline
check_stop serve getUpdates 0
docker exec "$net-api" touch /tmp/hold
check_stop validate getMe 1
echo 'Production image passed migration, validation and signal checks.'
