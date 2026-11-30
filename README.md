# VERA-Router

Outbound request routing library.

## Status

The first implemented area is the explicit PostgreSQL schema maintenance and
startup compatibility check under `internal/pgstore`. No service, runtime,
authorization, provider call, or HTTP surface is implemented yet.

## Driver choice

PostgreSQL access uses `github.com/jackc/pgx/v5` v5.13.0 rather than `lib/pq`:
pgx is a pure-Go, actively maintained native PostgreSQL driver with a
connection pool (`pgxpool`) and typed `*pgconn.PgError` SQLSTATE codes, which
this package relies on to distinguish permission-denied from missing-schema
refusals; `lib/pq` is in maintenance mode and defers to pgx for new work.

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
`router.schema_migrations`. Version 1 establishes the Router persistence
format only; domain tables land with the P1 work package and must be added as
later migrations.

The explicit maintenance entry point is:

```sh
VERA_ROUTER_PG_DSN='postgres://user@127.0.0.1:5433/vera_dev?sslmode=disable' \
  go run ./cmd/vera-router-maintain -migrate
VERA_ROUTER_PG_DSN='postgres://user@127.0.0.1:5433/vera_dev?sslmode=disable' \
  go run ./cmd/vera-router-maintain -check
```

The DSN is read from `VERA_ROUTER_PG_DSN`; it is never hard-coded in product
code.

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
- `DecodeStream` assembles an SSE stream into one response. Tool-call argument
  fragments are concatenated by index without being parsed or executed, so a
  partial fragment never becomes a completed call. A finished stream with no
  usage (`usage=null`), a stream truncated before `[DONE]`, a stream that
  reaches `[DONE]` without a finish reason, and an explicit provider error are
  reported as four distinguishable outcomes.

Usage reports prompt/completion/total tokens plus the documented prompt-cache
`cached_tokens` detail. Prompt cache hit/miss usage fields are not yet modeled
by this package.

The base URL, model identifier, and provider-specific request fields appear in
one adaptation point (`internal/deepseek/provider.go`) and nowhere else.

## Package layout

- `cmd/vera-router-maintain/`: explicit schema maintenance and readiness check.
- `internal/deepseek/`: Chat Completions request/response/SSE codec.
- `internal/pgstore/`: PostgreSQL pool ownership, format conversion,
  compatibility matrix, migration, and startup check.

No extra framework, endpoint, domain model, or cross-repository dependency is
implied by this layout.

## License

Code: Apache-2.0 (see LICENSE). Original repository documentation: [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
