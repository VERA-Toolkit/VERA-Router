// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Check verifies, without performing any DDL, that the pool can reach the
// database and that the Router persistence version and format are exactly what
// this binary requires. It is the only persistence action normal startup is
// allowed to perform: a missing, newer, older, or incompatible schema is an
// error, never a reason to create or alter objects.
func (p *Pool) Check(ctx context.Context) error {
	if p.pool == nil {
		return ErrNotConnected
	}
	if err := p.pool.Ping(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrConnect, err)
	}

	var version, format int
	err := p.pool.QueryRow(ctx,
		"SELECT version, format FROM router.schema_migrations ORDER BY version DESC LIMIT 1").
		Scan(&version, &format)
	if err != nil {
		return classifyCheckError(err)
	}
	if version != SchemaVersion {
		return fmt.Errorf("%w: database at version %d, binary requires %d", ErrSchemaVersionMismatch, version, SchemaVersion)
	}

	dbFormat, err := ConvertFormatVersion(format)
	if err != nil {
		return err
	}
	if !IsCompatible(CurrentFormat, dbFormat) {
		return fmt.Errorf("%w: database format %d, binary requires format %d", ErrFormatMismatch, dbFormat, CurrentFormat)
	}
	return nil
}

func classifyCheckError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: no schema version row", ErrNotMigrated)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42501": // insufficient_privilege
			return fmt.Errorf("%w: %v", ErrPermissionDenied, err)
		case "42P01", "3F000": // undefined_table, invalid_schema_name
			return fmt.Errorf("%w: %v", ErrNotMigrated, err)
		}
	}
	return fmt.Errorf("pgstore: check schema version: %w", err)
}
