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

## Package layout

- `cmd/vera-router-maintain/`: explicit schema maintenance and readiness check.
- `internal/pgstore/`: PostgreSQL pool ownership, format conversion,
  compatibility matrix, migration, and startup check.

No extra framework, endpoint, domain model, or cross-repository dependency is
implied by this layout.

## License

Code: Apache-2.0 (see LICENSE). Original repository documentation: [CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).
