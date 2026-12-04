# Repository Agent Guide

- Go 1.27.4; use gofmt and the standard Go toolchain.
- Run `bash scripts/check.sh` at this repository root. It checks formatting, vet, test and build independently of a local Go workspace.
- Implemented scope: the development-only managed-call entry point (`cmd/vera-router-dev`), the managed-call start/lookup slice behind an admission store seam with a PostgreSQL implementation (`internal/pgstore`) and a single-user SQLite bootstrap backend (`internal/sqlitestore`), explicit PostgreSQL schema maintenance/check, the Chat Completions codec, a synthetic stub, and a development-only minimal real model chain (fixed local configuration gate, original-bytes dispatch, SSE content projection, minimal Stop). The SQLite backend is bootstrap-only, non-production and never an acceptance anchor; PostgreSQL remains the authority. There is no product authorization, subject/scope, cost settlement, budget or durable dispatch/terminal facts; provider dispatch exists only in the development-only managed model chain and is fail-closed without complete fixed local configuration. Do not report `[no test files]` as business acceptance.
- Use feature branches; do not commit directly to main. Commits, pushes, remote changes and implementation scope need the active task's authorization.
- Never commit credentials, local machine settings, downloaded dependencies or build caches.
- Keep README and code comments focused on this module. Do not copy private architecture documents or development history into a public release.
- Add dependencies, shared abstractions and runtime side effects only for actual approved implementation requirements, not anticipated frameworks.
