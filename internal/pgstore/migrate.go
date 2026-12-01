// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgconn"
)

// migrationLockID is an arbitrary fixed advisory-lock key. It only serializes
// VERA-Router schema maintenance against itself inside one database.
const migrationLockID int64 = 0x56455241524F5554 // "VERAROUT"

type migration struct {
	version    int
	format     FormatVersion
	statements []string
}

// migrations is the append-only schema history. Each migration is applied
// inside the Migrate transaction together with its schema_migrations row.
// Version 1 only establishes the Router persistence format; domain tables are
// added by later migrations, never by editing this entry.
var migrations = []migration{
	{version: 1, format: FormatV1},
	{
		// Managed-call P1 admission only. The primary key is the logical call
		// identity (namespace, generation, call_id): concurrent admission of
		// the same identity conflicts instead of producing a second row, and
		// the unique receipt_id makes each admission fact addressable exactly
		// once. The columns are exactly the frozen contract's minimal set;
		// subject/scope, keyed fingerprint and the existing persistence
		// contracts for cost, dispatch and terminal facts are NOT here and are
		// not proven by this migration.
		version: 2,
		format:  FormatV1,
		statements: []string{
			`CREATE TABLE router.managed_calls (
				namespace      text        NOT NULL,
				generation     uuid        NOT NULL,
				call_id        uuid        NOT NULL,
				protocol       text        NOT NULL,
				content_sha256 bytea       NOT NULL,
				receipt_id     uuid        NOT NULL,
				admitted_at    timestamptz NOT NULL,
				PRIMARY KEY (namespace, generation, call_id),
				CONSTRAINT managed_calls_receipt_id_key UNIQUE (receipt_id)
			)`,
		},
	},
}

// Migrate applies pending schema migrations under an advisory lock and records
// each applied version together with the format it produces. It is an explicit
// maintenance action: normal startup must call only Check, never Migrate.
//
// Migrate is append-only. It refuses a database that is newer than this binary
// and it never drops, truncates, rewrites, or "repairs" existing schema or
// data. A failed migration returns an error and rolls back to the pre-call
// state; Migrate performs no retries and has no in-memory fallback.
func (p *Pool) Migrate(ctx context.Context) error {
	if p.pool == nil {
		return ErrNotConnected
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: begin: %v", ErrConnect, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLockID); err != nil {
		return classifyMigrationError("acquire migration lock", err)
	}
	if _, err := tx.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS router"); err != nil {
		return classifyMigrationError("create schema", err)
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS router.schema_migrations (
		version integer PRIMARY KEY,
		format integer NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return classifyMigrationError("create version table", err)
	}

	var current int
	if err := tx.QueryRow(ctx, "SELECT COALESCE(MAX(version), 0) FROM router.schema_migrations").Scan(&current); err != nil {
		return classifyMigrationError("read schema version", err)
	}
	if current > SchemaVersion {
		return fmt.Errorf("%w: database at version %d, binary supports %d", ErrSchemaVersionMismatch, current, SchemaVersion)
	}

	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		for _, stmt := range m.statements {
			if _, err := tx.Exec(ctx, stmt); err != nil {
				return classifyMigrationError(fmt.Sprintf("apply migration %d", m.version), err)
			}
		}
		if _, err := tx.Exec(ctx, "INSERT INTO router.schema_migrations (version, format) VALUES ($1, $2)", m.version, int(m.format)); err != nil {
			return classifyMigrationError(fmt.Sprintf("record migration %d", m.version), err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("pgstore: commit migration: %w", err)
	}
	return nil
}

func classifyMigrationError(op string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42501" { // insufficient_privilege
		return fmt.Errorf("%w: %s: %v", ErrPermissionDenied, op, err)
	}
	return fmt.Errorf("pgstore: %s: %w", op, err)
}
