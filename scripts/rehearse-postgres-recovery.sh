#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 0 ]]; then
  printf 'This rehearsal starts its own PostgreSQL; it takes no arguments.\n' >&2
  exit 2
fi
cd "$(dirname "$0")/.."
work=$(mktemp -d)
container=
cleanup() {
  local status=$?
  if [[ -n $container ]] && ! docker rm -fv "$container" >/dev/null; then
    printf 'Could not remove rehearsal container %s\n' "$container" >&2
    status=1
  fi
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

"${GO:-go}" build -mod=readonly -trimpath -o "$work/holgut" ./cmd/holgut
password=$(od -An -N16 -tx1 /dev/urandom | tr -d '[:space:]')
container=$(docker run -d --label org.holgut.purpose=recovery-rehearsal \
  --publish 127.0.0.1::5432/tcp --tmpfs /var/lib/postgresql/data \
  -e POSTGRES_DB=holgut_rehearsal -e POSTGRES_USER=holgut_rehearsal \
  -e "POSTGRES_PASSWORD=$password" postgres:16-alpine)
port=$(docker port "$container" 5432/tcp)
if [[ ! $port =~ ^127\.0\.0\.1:([0-9]+)$ ]]; then
  printf 'Expected a single loopback port for rehearsal PostgreSQL\n' >&2
  exit 1
fi
port=${BASH_REMATCH[1]}
for ((i = 0; i < 30; i++)); do
  if docker exec "$container" pg_isready -h 127.0.0.1 -U holgut_rehearsal -d holgut_rehearsal >/dev/null; then
    break
  fi
  sleep 1
done
if ((i == 30)); then
  docker logs "$container" >&2
  exit 1
fi

unset HOLGUT_CONFIG OTEL_EXPORTER_OTLP_TRACES_ENDPOINT
HOLGUT_TEST_POSTGRES_DSN="postgres://holgut_rehearsal:$password@127.0.0.1:$port/holgut_rehearsal?sslmode=disable&connect_timeout=5" \
  HOLGUT_REHEARSAL_CLI="$work/holgut" \
  "${GO:-go}" test -mod=readonly -race -v -count=1 -run '^TestPostgresRecoveryRehearsal$' ./test/integration
