# Changelog

## Unreleased

- Project provider tool-call fragments as `tool_call.delta` events in the
  managed dispatch stream. A fragment is emitted verbatim (index,
  `tool_call_id`, name, argument fragment) and is never assembled, parsed or
  executed by the Router; the caller decides what a complete proposal means.
  The stream still carries exactly one terminal event.
- Add `deepseek.DecodeStreamWithCallbacks(r, onDelta, onToolCall)` and extend
  the `internal/modelchain` provider `Sender.Stream` seam with the tool-call
  callback. `DecodeStreamWithDelta` remains the content-only wrapper; a callback
  error aborts the read and is reported as a failed stream.
- Add `internal/modelchain`: the development-only minimal real model chain.
  After P1 admission, `POST /vera/managed/v1/calls/dispatch` validates the
  re-submitted start envelope, verifies it matches the admitted content, allows
  exactly one dispatch, gates on the fixed local credential/model/price
  configuration (zero upstream sends on any rejection) and sends the admitted
  original request bytes verbatim to DeepSeek Chat Completions. The provider
  stream is projected as VERA-owned `call.started`/`content.delta`/
  `tool_call.delta`/`call.*` SSE events; usage is reported, cost stays
  unsettled and a local price estimate
  is explicitly marked unsettled. No `/chat/completions` bypass is added.
- Add `POST /vera/managed/v1/calls/stop`: minimal Stop that cancels the
  in-flight upstream request, reports `stop_requested`/`already_finished`/
  `unknown` without claiming provider stop or settling cost, and never rewrites
  a completed call.
- Add `deepseek.DecodeRequest` (strict request decode) and
  `deepseek.DecodeStreamWithDelta` (incremental content callback) for the
  managed model chain.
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
