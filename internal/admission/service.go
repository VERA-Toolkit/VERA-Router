// SPDX-License-Identifier: Apache-2.0

// Package admission implements the managed-call v1 start (P1 admission) and
// lookup (query by original identity) operations.
//
// Admission is not initiation, permission, delivery, provider execution or a
// cost fact: a receipt records that the Router durably admitted the logical
// call once. Nothing in this package contacts a provider, so a P1 receipt is
// not evidence that a provider ran or that any charge exists.
//
// What this slice deliberately does not do: it computes no keyed HMAC request
// fingerprint, stores no subject/scope column, and makes no subject or
// existence-trimming decision. Consistency is enforced by an unkeyed content
// digest, which proves "same content" and nothing about who sent it.
package admission

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// Admission distinguishes a freshly recorded P1 from the return of the original
// receipt for a re-delivered identical call.
type Admission string

const (
	AdmissionNew      Admission = "new"
	AdmissionExisting Admission = "existing"
)

// AdmitResult is the outcome of a successful Admit.
type AdmitResult struct {
	Admission Admission
	Receipt   Receipt
}

// LookupResult is the outcome of a successful Lookup. Found=false is the only
// miss representation this slice produces.
type LookupResult struct {
	Found   bool
	Receipt Receipt
}

// Error identities. Callers classify with errors.Is.
var (
	// ErrRecording reports a determined pre-commit persistence failure: nothing
	// was recorded. It is reported as p1=not_committed.
	ErrRecording = errors.New("admission: recording failed")

	// ErrReadUnavailable reports that the store could not be read, so the call's
	// state cannot be determined. It is reported as p1=unknown.
	ErrReadUnavailable = errors.New("admission: store read unavailable")

	// ErrReceiptUnavailable reports that a committed row exists but its receipt
	// could not be read. It is reported as p1=unknown (neither a committed claim
	// nor a not-committed claim).
	ErrReceiptUnavailable = errors.New("admission: receipt unavailable")

	// ErrBindingConflict reports the same logical call identity with a different
	// content digest. It is reported as 409 binding_conflict and the stored row
	// is never overwritten.
	ErrBindingConflict = errors.New("admission: binding conflict")
)

// Indeterminate reports that the commit outcome of a new admission is unknown.
// Call carries the original identity, Phase names the transaction point, and
// Cause holds the underlying error for server-side diagnostics only.
type Indeterminate struct {
	Call  Call
	Phase string
	Cause error
}

func (e *Indeterminate) Error() string {
	return fmt.Sprintf("admission: indeterminate at %s for %s/%s/%s: %v",
		e.Phase, e.Call.Namespace, e.Call.Generation, e.Call.CallID, e.Cause)
}

// Service records and reads managed-call P1 admissions. st is the persistence
// seam (an in-memory fake in offline tests, a pgStore in production). A nil
// store keeps both operations fail-closed instead of trusting an absent source.
type Service struct {
	store Store
}

// NewService returns a Service over the given persistence seam. nil is allowed
// and makes both operations report an unreadable store rather than pretend the
// call is absent.
func NewService(st Store) *Service {
	return &Service{store: st}
}

// Admit records a P1 admission for req.Call.
//
// The order is fixed: read the existing binding for the identity first, then
// decide. An existing row with the same content returns the original receipt
// with admission=existing and writes nothing; an existing row with different
// content is a conflict and writes nothing. Only a call with no existing row is
// inserted, under the identity primary key, so concurrent admission of the same
// identity collapses to exactly one committed row.
func (s *Service) Admit(ctx context.Context, req StartRequest) (AdmitResult, error) {
	if s.store == nil {
		return AdmitResult{}, ErrReadUnavailable
	}

	digest := contentSHA256(req)

	existing, err := s.store.lookup(ctx, req.Call)
	if err != nil {
		return AdmitResult{}, fmt.Errorf("%w: lookup existing: %v", ErrReadUnavailable, err)
	}
	if existing != nil {
		return classifyExisting(existing, digest)
	}

	receiptID, err := newUUIDv4()
	if err != nil {
		return AdmitResult{}, fmt.Errorf("%w: receipt id: %v", ErrRecording, err)
	}
	admittedAt := time.Now().UTC().Truncate(time.Millisecond)

	inserted, raced, err := s.store.admit(ctx, admitInput{
		Call:          req.Call,
		Protocol:      req.Protocol,
		ContentSHA256: digest,
		ReceiptID:     receiptID,
		AdmittedAt:    admittedAt,
	})
	switch {
	case err == nil && inserted:
		return AdmitResult{
			Admission: AdmissionNew,
			Receipt:   Receipt{ReceiptID: receiptID, AdmittedAt: admittedAt},
		}, nil
	case err == nil:
		// A concurrent insert won between our lookup and admit; classify it
		// against the committed row instead of reporting a second admission.
		return classifyExisting(raced, digest)
	case errors.Is(err, errStoreCommitUnknown):
		return AdmitResult{}, &Indeterminate{Call: req.Call, Phase: "commit", Cause: err}
	case errors.Is(err, errStoreReadExisting):
		return AdmitResult{}, fmt.Errorf("%w: read existing receipt: %v", ErrReceiptUnavailable, err)
	default:
		return AdmitResult{}, fmt.Errorf("%w: admit: %v", ErrRecording, err)
	}
}

// Lookup returns the admission record for req.Call, or Found=false when no row
// is committed. A miss is reported as unknown knowledge, never as proof that
// the call was not admitted.
func (s *Service) Lookup(ctx context.Context, req LookupRequest) (LookupResult, error) {
	if s.store == nil {
		return LookupResult{}, ErrReadUnavailable
	}
	row, err := s.store.lookup(ctx, req.Call)
	if err != nil {
		return LookupResult{}, fmt.Errorf("%w: lookup: %v", ErrReadUnavailable, err)
	}
	if row == nil {
		return LookupResult{Found: false}, nil
	}
	return LookupResult{
		Found:   true,
		Receipt: Receipt{ReceiptID: row.ReceiptID, AdmittedAt: row.AdmittedAt},
	}, nil
}

// classifyExisting decides the result of a re-delivery against a committed row.
// A differing content digest is a conflict; the committed row is reported
// unchanged and is never overwritten.
func classifyExisting(row *storedCall, digest [32]byte) (AdmitResult, error) {
	if row == nil {
		return AdmitResult{}, ErrReceiptUnavailable
	}
	if !bytes.Equal(row.ContentSHA256, digest[:]) {
		return AdmitResult{}, ErrBindingConflict
	}
	return AdmitResult{
		Admission: AdmissionExisting,
		Receipt:   Receipt{ReceiptID: row.ReceiptID, AdmittedAt: row.AdmittedAt},
	}, nil
}

// contentDomain is the domain separation label for the internal content digest.
//
// It is deliberately not the managed-call v1 HMAC fingerprint domain
// (VERA-MANAGED-CALL-V1): this digest is unkeyed, so a stored content_sha256
// proves only that two requests carry the same protocol, binding references,
// deadline and request bytes. It must never be read as a keyed fingerprint or
// as evidence about the caller's identity.
const contentDomain = "VERA-MANAGED-CALL-V1-CONTENT-SHA256"

// contentSHA256 returns the internal content digest of a start request.
//
// The input encoding is a length-prefixed sequence in a fixed order (protocol,
// the three binding references, deadline, request bytes), so no two different
// requests can produce the same input by moving bytes between fields. The
// digest is persisted for conflict detection only; it never appears on the
// wire and it does not replace the deferred keyed fingerprint.
func contentSHA256(req StartRequest) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(contentDomain))
	writePart := func(s string) {
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], uint64(len(s)))
		_, _ = h.Write(buf[:])
		_, _ = h.Write([]byte(s))
	}
	writePart(req.Protocol)
	writePart(req.Binding.ResponsibilityRef)
	writePart(req.Binding.ResourceArrangementRef)
	writePart(req.Binding.AssemblyRef)
	if req.Deadline != nil {
		writePart(req.Deadline.UTC().Format(deadlineLayout))
	} else {
		writePart("")
	}
	writePart(string(req.Request))
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}
