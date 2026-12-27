#!/usr/bin/env bash
# Run the multi-replica relay on an isolated PostgreSQL 16 database.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ "$(podman info --format '{{.Host.Security.Rootless}}')" == true ]] || {
    echo "Rootless Podman is required" >&2
    exit 1
}
export POSTGRES_PASSWORD="$(openssl rand -hex 16)"
cid=$(podman run --rm -d -e POSTGRES_PASSWORD -p 127.0.0.1::5432 docker.io/library/postgres:16-alpine)
trap 'podman stop --time 10 "$cid" >/dev/null' EXIT
addr=$(podman port "$cid" 5432/tcp)
for ((i=0; i<60; i++)); do
    if podman exec "$cid" pg_isready -h 127.0.0.1 -U postgres; then
        export GGO_OUTBOX_POSTGRES_DSN="postgres://postgres:$POSTGRES_PASSWORD@$addr/postgres?sslmode=disable"
        go test -tags=integration -race -count=1 -v -run '^TestOutboxSQLStore_PostgresMultiReplicaSkipLocked$' ./examples/outbox
        exit 0
    fi
    sleep 1
done
echo "PostgreSQL did not become ready" >&2
exit 1
