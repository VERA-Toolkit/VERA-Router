// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"errors"
	"time"
)

// StoredCall is a committed admission row read from the store.
type StoredCall struct {
	Protocol      string
	ContentSHA256 []byte
	ReceiptID     string
	AdmittedAt    time.Time
}

// Store is the persistence seam. Admit is a write (insert or detect a committed
// conflicting row); Lookup is a read. Offline tests inject an in-package fake;
// production wiring selects a concrete backend from internal/pgstore or
// internal/sqlitestore. This package depends only on this interface and never
// imports a database driver.
type Store interface {
	Admit(ctx context.Context, in AdmitInput) (inserted bool, existing *StoredCall, err error)
	Lookup(ctx context.Context, call Call) (*StoredCall, error)
}

// AdmitInput carries everything a fresh admission row needs. ContentSHA256 is
// the internal content digest; nothing else about the request is persisted.
type AdmitInput struct {
	Call          Call
	Protocol      string
	ContentSHA256 [32]byte
	ReceiptID     string
	AdmittedAt    time.Time
}

// Store-level outcomes the service classifies into wire results. These are not
// wire error codes. They are exported so an out-of-package backend can report
// the same classes.
var (
	ErrStorePreCommit     = errors.New("admission: store pre-commit failure")
	ErrStoreCommitUnknown = errors.New("admission: store commit outcome unknown")
	ErrStoreReadExisting  = errors.New("admission: store read-existing failure")
)
