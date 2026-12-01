// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/VERA-Toolkit/VERA-Router/internal/pgstore"
)

// storedCall is a committed admission row read from the store.
type storedCall struct {
	Protocol      string
	ContentSHA256 []byte
	ReceiptID     string
	AdmittedAt    time.Time
}

// Store is the persistence seam. admit is a write (insert or detect a committed
// conflicting row); lookup is a read. Tests inject an in-package fake to
// observe reads and writes; production uses NewPGStore.
type Store interface {
	admit(ctx context.Context, in admitInput) (inserted bool, existing *storedCall, err error)
	lookup(ctx context.Context, call Call) (*storedCall, error)
}

// admitInput carries everything a fresh admission row needs. ContentSHA256 is
// the internal content digest; nothing else about the request is persisted.
type admitInput struct {
	Call          Call
	Protocol      string
	ContentSHA256 [32]byte
	ReceiptID     string
	AdmittedAt    time.Time
}

// Store-level outcomes the service classifies into wire results. These are not
// wire error codes.
var (
	errStorePreCommit     = errors.New("admission: store pre-commit failure")
	errStoreCommitUnknown = errors.New("admission: store commit outcome unknown")
	errStoreReadExisting  = errors.New("admission: store read-existing failure")
)

// NewPGStore returns the PostgreSQL-backed store for the production wiring.
// Tests use an in-package fake instead.
func NewPGStore(pool *pgstore.Pool) Store {
	return &pgStore{pool: pool}
}

// pgStore is the PostgreSQL-backed store. The admission is one transaction: an
// insert that does nothing on identity conflict, then a read of the committed
// row when a conflict occurred. A failed commit of the insert is reported as
// commit-unknown, never as a determined failure.
type pgStore struct {
	pool *pgstore.Pool
}

func (s *pgStore) admit(ctx context.Context, in admitInput) (bool, *storedCall, error) {
	if s.pool == nil {
		return false, nil, errStorePreCommit
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, nil, errStorePreCommit
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, nil, errStorePreCommit
	}

	tag, err := tx.Exec(ctx, `
		INSERT INTO router.managed_calls
			(namespace, generation, call_id, protocol, content_sha256, receipt_id, admitted_at)
		VALUES ($1, $2::uuid, $3::uuid, $4, $5, $6::uuid, $7)
		ON CONFLICT (namespace, generation, call_id) DO NOTHING`,
		in.Call.Namespace, in.Call.Generation, in.Call.CallID, in.Protocol,
		in.ContentSHA256[:], in.ReceiptID, in.AdmittedAt)
	if err != nil {
		_ = tx.Rollback(ctx)
		return false, nil, errStorePreCommit
	}

	if tag.RowsAffected() == 1 {
		if err := tx.Commit(ctx); err != nil {
			return false, nil, errStoreCommitUnknown
		}
		return true, nil, nil
	}

	row, err := scanStoredCall(ctx, tx, in.Call)
	if err != nil {
		_ = tx.Rollback(ctx)
		return false, nil, errStoreReadExisting
	}
	// Read-only close; its failure cannot change the already-committed row.
	_ = tx.Commit(ctx)
	return false, row, nil
}

func (s *pgStore) lookup(ctx context.Context, call Call) (*storedCall, error) {
	if s.pool == nil {
		return nil, errStorePreCommit
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, errStorePreCommit
	}
	defer conn.Release()

	row, err := scanStoredCall(ctx, conn, call)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row, nil
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func scanStoredCall(ctx context.Context, q queryRower, call Call) (*storedCall, error) {
	var row storedCall
	err := q.QueryRow(ctx, `
		SELECT protocol, content_sha256, receipt_id, admitted_at
		FROM router.managed_calls
		WHERE namespace = $1 AND generation = $2::uuid AND call_id = $3::uuid`,
		call.Namespace, call.Generation, call.CallID).
		Scan(&row.Protocol, &row.ContentSHA256, &row.ReceiptID, &row.AdmittedAt)
	if err != nil {
		return nil, err
	}
	return &row, nil
}
