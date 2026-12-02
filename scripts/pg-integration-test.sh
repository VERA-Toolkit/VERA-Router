#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
#
# One-off PostgreSQL harness for the Router integration tests.
#
# It starts exactly one disposable Podman container and removes exactly that
# container. It never prunes, never drops databases it did not create, and never
# touches an existing instance such as 127.0.0.1:5433/vera_dev. Concurrency is
# refused: only one harness instance may run at a time, so two packages (or two
# workers) cannot race on the shared `router` schema.
#
# Every value that distinguishes this run is printed: container name, image and
# image digest/ID, loopback port, database name, and the container inventory
# before and after.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."

image="postgres:18"
name="vera-router-pg-it-$(date -u +%Y%m%d%H%M%S)-${RANDOM}"
db="vera_router_it"
db_user="vera_router_it"
password="$(head -c 16 /dev/urandom | od -An -tx1 | tr -d ' \n')"

export GOWORK=off
export GOTOOLCHAIN=local

# Git Bash (MSYS) rewrites absolute Unix paths in arguments. Paths below are
# interpreted inside the container, so they must be passed verbatim.
export MSYS_NO_PATHCONV=1
export MSYS2_ARG_CONV_EXCL='*'

if ! command -v podman >/dev/null 2>&1; then
  echo "podman is required for the PostgreSQL integration tests" >&2
  exit 2
fi

# Refuse to start if another harness instance is already running. The tests
# share one `router` schema, so two runs must never overlap.
running="$(podman ps --filter 'name=^vera-router-pg-it-' --format '{{.Names}}')"
if [[ -n "$running" ]]; then
  echo "another PostgreSQL test harness is running: $running" >&2
  echo "wait for it to finish, then retry; this harness must not run concurrently" >&2
  exit 3
fi

echo "== container inventory before =="
podman ps -a --format '{{.Names}}\t{{.Image}}\t{{.Status}}'

if ! podman image exists "$image"; then
  echo "pulling $image"
  podman pull "$image"
fi
image_facts="$(podman image inspect --format 'digest={{.Digest}} id={{.ID}}' "$image")"
echo "image $image $image_facts"

cleanup() {
  status=$?
  podman rm -f "$name" >/dev/null 2>&1 || true
  echo "== container inventory after =="
  podman ps -a --format '{{.Names}}\t{{.Image}}\t{{.Status}}'
  exit "$status"
}
trap cleanup EXIT INT TERM

echo "starting container $name from $image (loopback random port)"
podman run -d --name "$name" \
  -e POSTGRES_PASSWORD="$password" \
  -e POSTGRES_USER="$db_user" \
  -e POSTGRES_DB="$db" \
  -e POSTGRES_HOST_AUTH_METHOD=scram-sha-256 \
  -e POSTGRES_INITDB_ARGS='--auth-host=scram-sha-256 --auth-local=scram-sha-256' \
  -p 127.0.0.1::5432 \
  "$image" >/dev/null

port=""
for _ in $(seq 1 60); do
  if out="$(podman port "$name" 5432/tcp 2>/dev/null)"; then
    if [[ "$out" != 127.0.0.1:* ]]; then
      echo "container $name published on $out; refusing to use a non-loopback binding" >&2
      exit 1
    fi
    port="${out##*:}"
    [[ -n "$port" ]] && break
  fi
  sleep 1
done
if [[ -z "$port" ]]; then
  echo "container $name published no loopback port" >&2
  exit 1
fi
if [[ "$port" == "5433" ]]; then
  echo "refusing to use port 5433 (an existing development instance may own it)" >&2
  exit 1
fi

for _ in $(seq 1 60); do
  if podman exec "$name" pg_isready -U "$db_user" -d "$db" >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
podman exec "$name" pg_isready -U "$db_user" -d "$db" >/dev/null

echo "== authentication is password-based, not trust =="
podman exec -e PGPASSWORD="$password" "$name" psql -h 127.0.0.1 -U "$db_user" -d "$db" -Atc 'SHOW password_encryption'
hba_file="$(podman exec -e PGPASSWORD="$password" "$name" psql -h 127.0.0.1 -U "$db_user" -d "$db" -Atc 'SHOW hba_file')"
if podman exec "$name" grep -Eq '^[[:space:]]*(host|hostssl)[[:space:]].*[[:space:]]trust([[:space:]]|$)' "$hba_file"; then
  echo "$hba_file contains a host trust rule; refusing to run" >&2
  exit 1
fi
podman exec "$name" grep -E '^[[:space:]]*(local|host)' "$hba_file"
if podman exec -e PGPASSWORD="wrong-$password" "$name" \
  psql -h 127.0.0.1 -p 5432 -U "$db_user" -d "$db" -Atc 'SELECT 1' >/dev/null 2>&1; then
  echo "a wrong password was accepted over loopback TCP; refusing to run" >&2
  exit 1
fi
podman exec -e PGPASSWORD="$password" "$name" \
  psql -h 127.0.0.1 -p 5432 -U "$db_user" -d "$db" -Atc 'SELECT 1' >/dev/null

dsn="postgres://${db_user}:${password}@127.0.0.1:${port}/${db}?sslmode=disable"
echo "dsn prepared for 127.0.0.1:${port}/${db} (credentials redacted)"
echo "container=$name port=$port database=$db $image_facts"

# One package at a time: the integration tests share the router schema. Extra
# arguments (for example -v) are forwarded to `go test`.
VERA_TEST_PG_DSN="$dsn" go test -count=1 -p 1 "$@" ./internal/pgstore/ ./internal/admission/
