# Changelog

## Unreleased

- MCP gateway hardening: HTTP anonymous loopback plaintext is limited to `http` loopback endpoints only (`https` always requires a bearer credential ref); stdio children set `WaitDelay` and close their pipes on cancellation/timeout; `Discover` shares the same 8-operation concurrency limit as `Call`; pre-send oversized request encoding maps to `refused/invalid_request`; `--mcp=off|on` dev flag (default off); direct VERA-Core dependency cleaned up.

- Add the `mcp` gateway module (disabled by default via `mcp.Config.Enabled`):
  pinned protocol revision `2026-07-28` over stdio child processes and
  Streamable HTTP/TLS, `server/discover` + paged `tools/list` + `tools/call`,
  bounded message/limit defaults, caller-side approved-origin routing
  constraints, router-side credential injection (empty inherited stdio env +
  declared credential mappings; static HTTP bearer + TLS), strict refusal and
  `unknown` outcome mapping with no automatic retry, and the neutral
  `contracts.MCPGateway` contract from VERA-Core. Existing router surfaces are
  unchanged when the module is disabled.
- Classify provider transport failures separately from provider-reported
  errors: `deepseek.ErrStreamRead` (SSE response-body read failure, underlying
  reader cause preserved for `errors.Is`) and `ErrProviderTransport` (pre-header
  request-build/dial/TLS/connection failure, underlying cause also preserved)
  now map to `call.failed`/`error.code=provider_transport_error` (bounded
  `providerMessage`, cost still unknown). `provider_error` stays for non-200
  HTTP statuses (including 400, 429 and 5xx), non-SSE response content types
  and provider error envelopes (`deepseek.ErrProvider`). Wrapped
  `context.Canceled` keeps the interrupted `request_canceled` classification
  and wrapped `context.DeadlineExceeded` still reaches `deadline_exceeded`,
  taking precedence over the transport class; overlong SSE lines, malformed
  SSE/JSON, unsupported values, incomplete/truncated payloads and out-of-range
  indexes remain `decode_error`. `stream_truncated`/`stream_incomplete`
  semantics are unchanged. `provider_transport_error` is a new value of the
  existing closed `call.failed.error.code` field: no new JSON or storage
  fields and no message-based classification; consumers that do not recognize
  the value treat it as an unknown provider failure (fail-closed). Covered by
  deterministic and loopback-httptest tests only; no live provider
  reproduction is claimed.
- Support explicit thinking/effort in the Chat Completions codec: `thinking.type`
  is required (`enabled`/`disabled`), `reasoning_effort` accepts only
  `low`/`high`/`max` and is required for `enabled` and forbidden for `disabled`
  (all invalid aliases/missing values are rejected locally). Assistant history
  carries sibling `reasoning_content` with presence preserved (empty string vs
  absent); disabled requests reject any `reasoning_content` key presence.
  Provider server tool types (`deepseek_web_search`, `deepseek_read_url`) are
  rejected before any upstream send.
- Decode `reasoning_content` from non-stream and SSE responses independently of
  content/tool calls; SSE reasoning fragments accumulate to the same value as a
  non-stream response. Add finish reasons `aborted` and
  `insufficient_system_resource`; decode usage totals and breakdown as
  presence-bearing `*int64` fields (`reasoning_tokens`, cache hit/miss, cached)
  so missing is unknown and explicit zero is preserved; `reasoning_tokens` is a
  completion breakdown and is never added again. Decode `system_fingerprint`
  and non-stream `tool_calls[].index`; unknown non-null response/SSE fields
  produce bounded metadata-only diagnostics (escaped path, length, sha256; no
  raw values). SSE tool calls retain their provider index so streamed and
  non-streamed multi-call responses compare equal; request history rejects the
  response-only `tool_calls[].index` field.
- The managed model chain adds the trusted `VERA_ROUTER_DEEPSEEK_THINKING`
  capability gate (default disabled; `enabled` permits legal enabled requests
  and still admits disabled auxiliary calls) and version-negotiated projection
  via the `X-VERA-Projection-Version` header. Absent/`1` keeps the original v1
  wire byte-for-byte for existing strict decoders; `2` emits the v2 envelope
  with `reasoning.delta`, final `reasoning_content` presence,
  `requested_model`/`served_model`/`system_fingerprint`, presence-bearing usage,
  interrupted-provider-finish observed usage/model/estimate facts, and bounded
  unknown-field diagnostics. Unknown non-null fields fail closed with
  `unsupported_response_field`; `aborted`/`insufficient_system_resource` map to
  `call.interrupted`; missing prompt/completion counts produce no estimate and
  keep cost unknown. Disabled thinking never projects upstream reasoning.
  Router and Agent pins must be upgraded together for the v2 wire. Add tests
  for explicit thinking/effort rejection, disabled reasoning injection, empty
  vs absent reasoning presence, usage empty/missing/zero cases, interrupted
  facts, server-tool response fixtures and old v1 decoder compatibility.
  Interrupted calls with missing or partial usage keep cost unknown and emit
  only the presence-bearing fields actually reported.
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
