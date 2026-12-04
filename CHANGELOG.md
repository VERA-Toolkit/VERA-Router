# Changelog

## Unreleased

- Bound the index-driven choice and tool-call collections in the
  `internal/deepseek` SSE decoder: an out-of-range index now fails the stream as
  `ErrMalformed` instead of driving unbounded allocation.
- Add a single-user SQLite bootstrap backend (`internal/sqlitestore`) for the
  admission store seam. Set `VERA_ROUTER_SQLITE_PATH` to choose the file (default
  `./vera-router.db`); the bootstrap schema is created on first open.
- `cmd/vera-router-dev` no longer requires `VERA_ROUTER_PG_DSN`. Without it the
  server admits and looks up managed calls in the SQLite bootstrap store instead
  of refusing to start; with it, the PostgreSQL path is unchanged. The bootstrap
  store is single-user, non-production and never an acceptance anchor.
- The bootstrap store's `Close` is safe to call concurrently and more than once.
- Add `internal/pgstore`: explicit PostgreSQL schema maintenance (`Migrate`) and
  a DDL-free startup compatibility check (`Check`) with a format conversion and
  compatibility matrix.
- Add `cmd/vera-router-maintain` as the explicit maintenance entry point.
- Add `internal/admission`: managed-call v1 start (P1 admission) and lookup with
  same-content idempotency, an explicit content conflict, and no overwrite of
  committed facts. No keyed fingerprint, subject/scope, cost, dispatch or
  provider dispatch.
- Add schema version 2: `router.managed_calls` with the contract's minimal column
  set, the logical call identity primary key and a unique `receipt_id`.
- Add `cmd/vera-router-dev`: development-only loopback entry point that is off by
  default, injects a fixed `dev:local` verifier explicitly, labels every
  response, and checks the schema without migrating.
- Add `internal/devstub`: deterministic synthetic Chat Completions response that
  proves codec wiring only.
- Add `scripts/pg-integration-test.sh`: one-off Podman PostgreSQL harness.
