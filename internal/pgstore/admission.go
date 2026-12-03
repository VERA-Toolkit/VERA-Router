// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
)

// AdmissionStore is the PostgreSQL implementation of admission.Store. It lives
// here, next to the pool, so the admission package depends only on its seam and
// never imports a database driver.
//
// The admission is one transaction: an insert that does nothing on identity
// conflict, then a read of the committed row when a conflict occurred. A failed
// commit of the insert is reported as commit-unknown, never as a determined
// failure.
type AdmissionStore struct {
	pool *Pool
}

var _ admission.Store = (*AdmissionStore)(nil)

// NewAdmissionStore returns the PostgreSQL-backed admission store. The pool must
// be connected before use.
func NewAdmissionStore(pool *Pool) *AdmissionStore {
	return &AdmissionStore{pool: pool}
}

// Admit implements admission.Store.Admit.
func (s *AdmissionStore) Admit(ctx context.Context, in admission.AdmitInput) (bool, *admission.StoredCall, error) {
	if s.pool == nil {
		return false, nil, admission.ErrStorePreCommit
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return false, nil, admission.ErrStorePreCommit
	}
	defer conn.Release()

	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, nil, admission.ErrStorePreCommit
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
		return false, nil, admission.ErrStorePreCommit
	}

	if tag.RowsAffected() == 1 {
		if err := tx.Commit(ctx); err != nil {
			return false, nil, admission.ErrStoreCommitUnknown
		}
		return true, nil, nil
	}

	row, err := scanStoredCall(ctx, tx, in.Call)
	if err != nil {
		_ = tx.Rollback(ctx)
		return false, nil, admission.ErrStoreReadExisting
	}
	// Read-only close; its failure cannot change the already-committed row.
	_ = tx.Commit(ctx)
	return false, row, nil
}

// Lookup implements admission.Store.Lookup.
func (s *AdmissionStore) Lookup(ctx context.Context, call admission.Call) (*admission.StoredCall, error) {
	if s.pool == nil {
		return nil, admission.ErrStorePreCommit
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, admission.ErrStorePreCommit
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

func scanStoredCall(ctx context.Context, q queryRower, call admission.Call) (*admission.StoredCall, error) {
	var row admission.StoredCall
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
