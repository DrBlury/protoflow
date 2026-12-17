#!/usr/bin/env bash
# Run the race suite against disposable PostgreSQL, NATS, JetStream and Moto.
# Additional arguments go to go test, e.g. -run TestNATSBrokers .
set -euo pipefail
cd "$(dirname "$0")/.."

pg=""
nats=""
moto=""
cleanup() {
  if [[ -n "$moto" ]]; then docker rm -f "$moto" >/dev/null 2>&1 || true; fi
  if [[ -n "$nats" ]]; then docker rm -f "$nats" >/dev/null 2>&1 || true; fi
  if [[ -n "$pg" ]]; then docker rm -f "$pg" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

wait_for() {
  local name=$1
  shift
  for ((attempt=0; attempt<60; attempt++)); do
    if "$@" >/dev/null 2>&1; then return; fi
    sleep 1
  done
  echo "$name startup timed out" >&2
  exit 1
}

pull="${PROTOFLOW_TEST_PULL:-missing}"
POSTGRES_PASSWORD=$(openssl rand -hex 32)
export POSTGRES_PASSWORD
if [[ "${GITHUB_ACTIONS:-}" == true ]]; then
  echo "::add-mask::$POSTGRES_PASSWORD"
fi
pg=$(docker run --pull="$pull" --rm -d -p 127.0.0.1::5432 -e POSTGRES_PASSWORD \
  --tmpfs /var/lib/postgresql/data:rw,size=256m postgres:16-alpine)
nats=$(docker run --pull="$pull" --rm -d -p 127.0.0.1::4222 \
  --tmpfs /data:rw,size=64m nats:2.11-alpine -js -sd /data -m 8222)
moto=$(docker run --pull="$pull" --rm -d -p 127.0.0.1::5000 motoserver/moto:5.1.12)
wait_for Moto docker exec "$moto" python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:5000/', timeout=2)"
wait_for PostgreSQL docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres
wait_for NATS docker exec "$nats" wget -qO- http://127.0.0.1:8222/healthz

pg_addr=$(docker port "$pg" 5432/tcp)
nats_addr=$(docker port "$nats" 4222/tcp)
export PROTOFLOW_TEST_POSTGRES_URL="postgres://postgres:$POSTGRES_PASSWORD@$pg_addr/postgres?sslmode=disable"
export PROTOFLOW_TEST_NATS_URL="nats://$nats_addr"
export PROTOFLOW_TEST_MOTO_URL="http://$(docker port "$moto" 5000/tcp)"
if [[ $# == 0 ]]; then set -- ./...; fi
go test -count=1 -race -timeout=4m "$@" 2>&1 | awk '{gsub(ENVIRON["POSTGRES_PASSWORD"], "[redacted]"); print}'
