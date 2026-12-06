# VERA-Router

Outbound request routing library.

## Status

The implemented areas are the explicit PostgreSQL schema maintenance and startup
compatibility check under `internal/pgstore`, a store seam for managed-call
admission under `internal/admission` with a PostgreSQL implementation and a
single-user SQLite bootstrap backend under `internal/sqlitestore`, the
managed-call v1 `start` (P1 admission) and `lookup` operations under
`internal/admission`, the Chat Completions codec under `internal/deepseek`, a
development-only minimal real model chain under `internal/modelchain`, and a
development-only HTTP entry point under `cmd/vera-router-dev`.

This is a deliberately partial, non-security slice. It stores no subject or
scope, computes no keyed request fingerprint, and performs no ownership or
existence-trimming check. Provider dispatch exists only in the development-only
managed model chain and is disabled unless the fixed local configuration is
complete. Observe cursor/ack, cost settlement, budget, generation control and
durable dispatch/terminal facts are not implemented, and the frozen persistence
contracts for them are unchanged and unproven here.

A P1 receipt is not evidence that a provider ran and not a cost fact: it records
only that the Router durably admitted the logical call once.

## Driver choice

PostgreSQL access uses `github.com/jackc/pgx/v5` v5.13.0 rather than `lib/pq`:
pgx is a pure-Go, actively maintained native PostgreSQL driver with a
connection pool (`pgxpool`) and typed `*pgconn.PgError` SQLSTATE codes, which
this package relies on to distinguish permission-denied from missing-schema
refusals; `lib/pq` is in maintenance mode and defers to pgx for new work.

The single-user bootstrap backend additionally uses `modernc.org/sqlite`
v1.63.0 (BSD-3-Clause, pure Go, no CGO), the same driver the client already
ships. It is selected only when no PostgreSQL DSN is configured. Its transitive
modules (`modernc.org/libc`, `modernc.org/memory`, `modernc.org/mathutil`,
`bigfft`, `go-humanize`, `go-isatty`, `go-strftime`, `google/uuid`,
`golang.org/x/sys`) are MIT or BSD-3-Clause and add roughly 240 MB of extracted
module cache on a clean machine. Because the driver is pure Go, `check.sh` needs
no C toolchain. Adopting the driver also raised the indirect
`golang.org/x/sync` requirement from v0.22.0 to v0.24.0; this module does not use
its API, it is a module-graph consequence of the new dependency.

## Zero-dependency bootstrap (SQLite)

A single device can run the development Router with no external service. When
`VERA_ROUTER_PG_DSN` is unset, `cmd/vera-router-dev` opens a single-user SQLite
file instead (default `./vera-router.db`, override with
`VERA_ROUTER_SQLITE_PATH`) and creates its schema on first open:

```sh
VERA_ROUTER_SQLITE_PATH=./vera-router.db go run ./cmd/vera-router-dev \
  --dev-unauthenticated --addr 127.0.0.1:8080
```

The SQLite backend is **single-user, bootstrap-only and non-production**; it is
never an acceptance anchor. PostgreSQL remains the authority for every managed
call admission claim. Startup prints the bootstrap status, and the PostgreSQL
readiness check/migration path is unchanged when a DSN is set.

## Requirements and checks

- Go 1.27.4.
- Module: `github.com/VERA-Toolkit/VERA-Router` (repository path casing is
  intentional).
- From MSYS2 UCRT64 or another Bash-capable development shell:

```sh
bash scripts/check.sh
```

The checks run `gofmt`, `go vet`, `go test`, and `go build` with `GOWORK=off`
and `GOTOOLCHAIN=local`. PostgreSQL integration tests skip unless
`VERA_TEST_PG_DSN` is set.

`scripts/pg-integration-test.sh` starts one disposable Podman container
(`postgres:18`, loopback random port, password/scram authentication, no trust
rule), runs the PostgreSQL tests against it with `-p 1`, and removes only that
container. It refuses to start while another harness instance is running, never
prunes, and never touches an existing instance such as
`127.0.0.1:5433/vera_dev`.

## PostgreSQL hosting

`internal/pgstore` owns the Router's PostgreSQL connection and schema
lifecycle:

- `pgstore.NewPool(dsn)` only parses configuration and performs no network I/O.
- `pgstore.Pool.Connect` dials and pings; the pool owner calls `Close`, and
  connections borrowed through `Acquire` stay owned by the borrower.
- `pgstore.Pool.Migrate` applies the versioned schema explicitly. Normal
  startup never migrates, never creates databases, and never falls back to an
  in-memory store.
- `pgstore.Pool.Check` verifies the connection, schema version, and persistence
  format before the Router admits traffic. It performs no DDL; passing it only
  means persistence is ready.

Schema versioning records each applied version and its on-disk format in
`router.schema_migrations`. Version 1 establishes the Router persistence format
only. Version 2 adds exactly one table for managed-call P1 admission:

```sql
router.managed_calls(namespace, generation, call_id, protocol,
                     content_sha256, receipt_id, admitted_at)
PRIMARY KEY (namespace, generation, call_id)
UNIQUE (receipt_id)
```

That is the frozen contract's minimal column set. Security and later-lifecycle
columns (subject, scope, keyed fingerprint, digest/key versions) are deliberately
absent, and the cost, dispatch and terminal-fact persistence contracts are not
implemented or proven by this migration.

The explicit maintenance entry point is:

```sh
VERA_ROUTER_PG_DSN='postgres://user@127.0.0.1:5433/vera_dev?sslmode=disable' \
  go run ./cmd/vera-router-maintain -migrate
VERA_ROUTER_PG_DSN='postgres://user@127.0.0.1:5433/vera_dev?sslmode=disable' \
  go run ./cmd/vera-router-maintain -check
```

The DSN is read from `VERA_ROUTER_PG_DSN`; when it is unset the development
entry point uses the SQLite bootstrap store. It is never hard-coded in product
code.

## Managed-call start and lookup

`internal/admission` serves two managed-call v1 operations over
`/vera/managed/v1`, following the frozen wire contract's request shapes, closed
enum/error sets and complete response envelope:

- `POST /calls` admits one logical call and returns `201` with a new receipt, or
  `200` with the original receipt when the same identity is re-delivered with the
  same content. `p1` is reported as `committed`; `dispatch`, `content` and `cost`
  stay `not_started`, because admission neither sends a request nor incurs cost.
- `POST /calls/lookup` returns the committed receipt (`result=found`) or a
  four-axis `unknown` for a miss. A miss is never reported as proof that the call
  was not admitted.

Consistency without the deferred HMAC fingerprint: the same logical call
identity (namespace, generation, call_id) with different content is refused with
`409 binding_conflict` and the committed row is never overwritten. The content
digest covers the protocol, the three binding references, the deadline and the
decoded request bytes, is stored only as the internal `content_sha256` column,
and never appears on the wire. It is an unkeyed digest: it proves "same content"
and nothing about who sent the request, so it must not be read as a keyed
fingerprint.

`observe`, `ack`, generation control, subject/scope authorization,
existence trimming, cost facts and provider dispatch are not implemented. The
wire codes for those paths are not emitted.

## Managed model chain (development-only)

`internal/modelchain` adds the minimal real model chain on the managed-call
surface: after a call has been admitted, the Router sends the admitted original
request bytes to DeepSeek Chat Completions, projects the provider stream as
VERA-owned SSE events, and offers a minimal Stop. It claims nothing beyond that
slice: no production subject/ownership, keyed fingerprint, generation control,
observe cursor/ack, durable terminal facts, budget or cost settlement.

Two operations are registered next to the managed-call surface. They are **not**
part of the frozen managed-call v1 wire and there is deliberately no
`/chat/completions` route:

- `POST /vera/managed/v1/calls/dispatch` re-submits the same start envelope
  (version, call, protocol, `request_b64`, binding, deadline) that was used for
  admission. The Router:
  1. strictly decodes the envelope and looks up the committed P1 row;
  2. rejects an unadmitted call or any content that does not match the admitted
     digest, with zero upstream sends;
  3. allows exactly one dispatch per call: a concurrent or repeat dispatch is
     rejected and creates no second attempt;
  4. rejects the affected action when the credential, model or fixed local price
     configuration is incomplete, with zero upstream sends;
  5. validates the admitted bytes as a dispatchable Chat Completions request for
     the fixed local model (streaming, stream usage and explicit thinking
     `disabled` are required) and then sends **those exact bytes, verbatim** to
     the provider. The Router does not re-marshal the request.
  The response is `text/event-stream` of VERA-owned events:
  `call.started`, `content.delta` and `tool_call.delta`, then exactly one
  terminal event `call.completed`, `call.failed` or `call.interrupted`. A
  `tool_call.delta` carries one raw provider tool-call fragment (index,
  `tool_call_id`, name and argument fragment) exactly as projected: the Router
  never assembles fragments into a call, validates the arguments or executes a
  tool, and deciding whether a complete proposal exists belongs to the caller.
  The provider's raw SSE frames, error envelopes and credentials are never
  forwarded. A completed event reports the provider's real usage (when present)
  and a clearly labelled local `local_price_estimate` (`settled:false`); the
  `cost` knowledge axis stays `pending` or `unknown`, never `confirmed`.
- `POST /vera/managed/v1/calls/stop` cancels an in-flight upstream request for
  one call. It returns `202 stop_requested` when the cancel was accepted (it does
  not claim the provider stopped), `200 already_finished` with the recorded
  terminal knowledge when the call already finished, and `200 unknown` otherwise.
  A completed call is never rewritten as stopped, and no cost is settled.

Fixed local configuration is read from the process environment per dispatch; a
missing item rejects the affected action before any provider request is sent and
the error names only the variable, never its value:

| Variable | Required | Meaning |
|---|---|---|
| `VERA_ROUTER_DEEPSEEK_API_KEY` | yes | provider credential (never logged or echoed) |
| `VERA_ROUTER_DEEPSEEK_MODEL` | yes | the single fixed local model; the admitted request model must match it |
| `VERA_ROUTER_DEEPSEEK_BASE_URL` | no | provider root; defaults to `https://api.deepseek.com` |
| `VERA_ROUTER_PRICE_INPUT_MICRO_USD_PER_MTOKEN` | yes | fixed local input price, integer micro-USD per 1M tokens, > 0 |
| `VERA_ROUTER_PRICE_OUTPUT_MICRO_USD_PER_MTOKEN` | yes | fixed local output price, integer micro-USD per 1M tokens, > 0 |

Dispatch state (single-flight slots and terminal outcomes used by Stop) is
process-local. After a restart, Stop honestly reports an unknown call instead of
inventing terminal facts; P1 admission itself remains durable in PostgreSQL.

Repeatable tests use an injected fake provider that covers the normal stream,
truncation, provider failure, Stop cancellation and the zero-send configuration
gate. A real DeepSeek call additionally needs a credential injected into the
process environment; the empty configuration is rejected, so no test in this
repository contacts a provider on its own. To exercise a real call manually,
start the development entry point with the five variables set and post the same
start envelope to `/calls` and then `/calls/dispatch`; the streamed
`call.completed` event is the evidence. Do not commit credentials or the captured
request.

## Development entry point

`cmd/vera-router-dev` is the only HTTP wiring in this repository and it is
development-only:

- It refuses to listen unless `--dev-unauthenticated` is passed and the listen
  address is a loopback IP, and it defaults to `127.0.0.1:8080`.
- Every request is authenticated as the fixed `dev:local` principal by a verifier
  injected only at this entry point. The `internal/admission` default
  construction remains fail-closed and rejects every request with `401`.
- Every response carries `X-VERA-Dev-Safety: development-only, unauthenticated,
  unisolated`.
- Startup calls `Check` only. Migrating stays an explicit maintenance action.
  Without `VERA_ROUTER_PG_DSN` the entry point serves from the SQLite bootstrap
  store instead (see above).
- The managed model chain is wired here with the fixed local configuration read
  from the environment. Without a complete configuration the entry point still
  serves admission and lookup; dispatch rejects before any provider send.

```sh
VERA_ROUTER_PG_DSN='postgres://user@127.0.0.1:PORT/vera_router_it?sslmode=disable' \
  go run ./cmd/vera-router-dev --dev-unauthenticated
```

## Synthetic Chat stub

`internal/devstub` builds a deterministic, clearly labelled synthetic Chat
Completions response from `internal/deepseek` types, and the development entry
point serves it on `POST /dev/synthetic/chat` with
`X-VERA-Synthetic: stub` and a `stub-synthetic` model identifier.

The stub proves only that the request/response codec and the development wiring
fit together. It is not a provider call, its token usage is absent because no
provider usage exists, and it must not be used to claim that a provider is
available or that the managed interface is complete. It is outside the managed
wire and does not change it.

## Chat Completions codec

`internal/deepseek` encodes and decodes DeepSeek Chat Completions requests,
responses, and Server-Sent Events streams. It is an internal codec only: it
does no HTTP I/O, reads no credentials, and exposes no path that could send a
request to a provider.

- `EncodeRequest` emits only the fields declared on the request type, so
  fields outside the verified whitelist are never sent.
- `DecodeResponse` decodes a non-streaming response. Unknown JSON fields are
  ignored for forward compatibility; unknown completion-semantic enum values
  (such as an unrecognized finish reason) are rejected, never reported as
  success.
- `DecodeRequest` strictly decodes a request (unknown fields and trailing data
  are rejected) so the dispatch path can validate the caller's original bytes
  without re-encoding them.
- `DecodeStream` assembles an SSE stream into one response. Tool-call argument
  fragments are concatenated by index without being parsed or executed, so a
  partial fragment never becomes a completed call. Choice and tool-call indexes
  are bounded: an out-of-range index fails the stream as `ErrMalformed` instead
  of driving collection growth. A finished stream with no
  usage (`usage=null`), a stream truncated before `[DONE]`, a stream that
  reaches `[DONE]` without a finish reason, and an explicit provider error are
  reported as four distinguishable outcomes. `DecodeStreamWithCallbacks` adds
  per-fragment content and tool-call callbacks used to project the managed
  stream (`DecodeStreamWithDelta` remains the content-only wrapper); the full
  response is authoritative only when the status is `StreamCompleted`. The
  managed chain's provider seam (`internal/modelchain.Sender`) takes both
  callbacks and forwards each projected `tool_call.delta` without assembling or
  executing the call.

Usage reports prompt/completion/total tokens plus the documented prompt-cache
`cached_tokens` detail. Prompt cache hit/miss usage fields are not yet modeled
by this package.

The base URL, model identifier, and provider-specific request fields appear in
one adaptation point (`internal/deepseek/provider.go`) and nowhere else.

## Package layout

- `cmd/vera-router-dev/`: development-only managed-call entry point; loopback
  and explicit opt-in only, readiness check without migration.
- `cmd/vera-router-maintain/`: explicit schema maintenance and readiness check.
- `internal/admission/`: managed-call v1 start (P1 admission) and lookup.
- `internal/deepseek/`: Chat Completions request/response/SSE codec.
- `internal/modelchain/`: development-only minimal real model chain: fixed
  local configuration gate, original-bytes dispatch, SSE content and tool-call
  fragment projection and minimal Stop. Process-local dispatch state; no
  durable terminal facts; the Router never assembles or executes a projected
  tool call.
- `internal/devstub/`: deterministic synthetic Chat Completions response for
  codec wiring only.
- `internal/pgstore/`: PostgreSQL pool ownership, format conversion,
  compatibility matrix, migration, and startup check; also the PostgreSQL
  implementation of the admission store seam.
- `internal/sqlitestore/`: single-user SQLite bootstrap backend for the admission
  store seam. Bootstrap-only, non-production and never an acceptance anchor.

No extra framework, endpoint, domain model, or cross-repository dependency is
implied by this layout.

## License

Code: Apache-2.0 (see LICENSE). Original repository documentation: [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
