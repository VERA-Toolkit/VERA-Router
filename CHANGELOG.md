# Changelog

## Unreleased

- Add `internal/pgstore`: explicit PostgreSQL schema maintenance (`Migrate`) and
  a DDL-free startup compatibility check (`Check`) with a format conversion and
  compatibility matrix.
- Add `cmd/vera-router-maintain` as the explicit maintenance entry point.
