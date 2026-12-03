// SPDX-License-Identifier: Apache-2.0

// Package sqlitestore is the single-user bootstrap backend for managed-call
// admission.
//
// It exists so that one device can run the Router with no external service: no
// PostgreSQL, no migrations, no extra process. Open creates (bootstraps) the
// schema of a single SQLite file on first use.
//
// This backend is NOT production and it is NOT an acceptance anchor. The
// authoritative persistence contract for the Router is PostgreSQL
// (the persistence contract requires Router and Agent facts in PostgreSQL); SQLite only carries
// bootstrap-period, single-user facts. Any acceptance claim must be reproduced
// on the PostgreSQL backend. The schema here is intentionally independent of the
// PostgreSQL migration chain.
package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	// The pure-Go SQLite driver: no CGO, matching the client's existing choice.
	_ "modernc.org/sqlite"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
)

// SchemaVersion is the bootstrap schema version this backend creates. It is
// reported for diagnostics only and is unrelated to the PostgreSQL schema
// version.
const SchemaVersion = 1

// DefaultFileName is the SQLite file used by the bootstrap path when no path is
// configured.
const DefaultFileName = "vera-router.db"

// StatusLine is printed by startup so the bootstrap status of this backend is
// never mistaken for the PostgreSQL authority.
const StatusLine = "bootstrap store: sqlite, single user, non-production; PostgreSQL remains the acceptance anchor"

// ErrNotConnected is returned when the backend has no open database handle.
var ErrNotConnected = errors.New("sqlitestore: not connected")

// Store implements admission.Store on a single SQLite file. It is safe for
// concurrent use: the file is opened with one connection and a busy timeout so
// writers serialize instead of failing with SQLITE_BUSY.
type Store struct {
	db   *sql.DB
	path string

	closeOnce sync.Once
	closeErr  error
}

var _ admission.Store = (*Store)(nil)

// Open opens (and, on first use, bootstraps) the SQLite file at path. An empty
// path is replaced by DefaultFileName.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultFileName
	}
	dsn := path
	if !strings.Contains(dsn, "?") {
		dsn += "?_pragma=busy_timeout(5000)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlitestore: open %q: %w", path, err)
	}
	// One connection serializes writers and keeps pragmas attached to the only
	// connection. This is appropriate for the single-user bootstrap path; it is
	// not a production pool.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := bootstrap(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, path: path}, nil
}

// Path returns the SQLite file this backend owns.
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// bootstrapSchema is the complete bootstrap schema. admitted_at is UTC
// microseconds since the epoch, matching the microsecond precision of the
// PostgreSQL timestamptz column the contract tests compare against.
var bootstrapSchema = []string{
	`CREATE TABLE IF NOT EXISTS managed_calls (
		namespace TEXT NOT NULL,
		generation TEXT NOT NULL,
		call_id TEXT NOT NULL,
		protocol TEXT NOT NULL,
		content_sha256 BLOB NOT NULL,
		receipt_id TEXT NOT NULL UNIQUE,
		admitted_at INTEGER NOT NULL,
		PRIMARY KEY (namespace, generation, call_id)
	)`,
}

func bootstrap(ctx context.Context, db *sql.DB) error {
	for _, stmt := range bootstrapSchema {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sqlitestore: bootstrap schema: %w", err)
		}
	}
	return nil
}

// Check verifies that the database is reachable and the bootstrap schema exists.
func (s *Store) Check(ctx context.Context) error {
	if s == nil || s.db == nil {
		return ErrNotConnected
	}
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("sqlitestore: ping: %w", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'managed_calls'`).Scan(&count); err != nil {
		return fmt.Errorf("sqlitestore: check schema: %w", err)
	}
	if count != 1 {
		return fmt.Errorf("sqlitestore: bootstrap schema is incomplete")
	}
	return nil
}

// SchemaVersion reports the bootstrap schema version.
func (s *Store) SchemaVersion() int { return SchemaVersion }

// Close closes the database handle. It is safe to call more than once and
// concurrently: the handle is closed exactly once and every caller observes the
// same result. The database field itself is never reassigned, so a Close racing
// with a request cannot turn a live handle into a nil one.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		if s.db != nil {
			s.closeErr = s.db.Close()
		}
	})
	return s.closeErr
}

// Admit implements admission.Store.Admit.
func (s *Store) Admit(ctx context.Context, in admission.AdmitInput) (bool, *admission.StoredCall, error) {
	if s == nil || s.db == nil {
		return false, nil, admission.ErrStorePreCommit
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, nil, admission.ErrStorePreCommit
	}

	res, err := tx.ExecContext(ctx,
		`INSERT INTO managed_calls (namespace, generation, call_id, protocol, content_sha256, receipt_id, admitted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (namespace, generation, call_id) DO NOTHING`,
		in.Call.Namespace, in.Call.Generation, in.Call.CallID, in.Protocol,
		in.ContentSHA256[:], in.ReceiptID, in.AdmittedAt.UTC().UnixMicro())
	if err != nil {
		_ = tx.Rollback()
		return false, nil, admission.ErrStorePreCommit
	}

	if n, err := res.RowsAffected(); err == nil && n == 1 {
		if err := tx.Commit(); err != nil {
			return false, nil, admission.ErrStoreCommitUnknown
		}
		return true, nil, nil
	}

	row, err := scanStoredCall(ctx, tx, in.Call)
	if err != nil {
		_ = tx.Rollback()
		return false, nil, admission.ErrStoreReadExisting
	}
	// Read-only close; its failure cannot change the already-committed row.
	_ = tx.Commit()
	return false, row, nil
}

// Lookup implements admission.Store.Lookup.
func (s *Store) Lookup(ctx context.Context, call admission.Call) (*admission.StoredCall, error) {
	if s == nil || s.db == nil {
		return nil, admission.ErrStorePreCommit
	}
	row, err := scanStoredCall(ctx, s.db, call)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func scanStoredCall(ctx context.Context, q rowQuerier, call admission.Call) (*admission.StoredCall, error) {
	var (
		row        admission.StoredCall
		admittedAt int64
	)
	if err := q.QueryRowContext(ctx, lookupSQL,
		call.Namespace, call.Generation, call.CallID).
		Scan(&row.Protocol, &row.ContentSHA256, &row.ReceiptID, &admittedAt); err != nil {
		return nil, err
	}
	row.AdmittedAt = time.UnixMicro(admittedAt).UTC()
	return &row, nil
}

const lookupSQL = `SELECT protocol, content_sha256, receipt_id, admitted_at
	FROM managed_calls WHERE namespace = ? AND generation = ? AND call_id = ?`
