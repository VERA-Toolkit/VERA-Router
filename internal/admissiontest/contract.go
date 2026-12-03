// SPDX-License-Identifier: Apache-2.0

// Package admissiontest is the shared, dialect-parameterized contract test for
// managed-call admission stores. The PostgreSQL and the single-user SQLite
// backends run the same suite, so dialect drift (identity conflict handling,
// time precision, binary digest storage, transaction isolation) fails a test
// instead of surfacing in production.
//
// It is test-support code: no production package imports it.
package admissiontest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
)

// OpenFunc returns a handle on the same underlying storage for one subtest.
// It may be called more than once to observe cross-handle visibility.
type OpenFunc func(t *testing.T) admission.Store

// Run executes the whole dialect contract against open.
func Run(t *testing.T, open OpenFunc) {
	t.Helper()

	t.Run("admit a call and read it back by the original identity", func(t *testing.T) {
		st := open(t)
		ctx := context.Background()
		in := newAdmitInput(t)

		inserted, existing, err := st.Admit(ctx, in)
		if err != nil {
			t.Fatalf("Admit: %v", err)
		}
		if !inserted || existing != nil {
			t.Fatalf("Admit = (inserted=%v, existing=%v); want (true, nil)", inserted, existing)
		}

		row, err := st.Lookup(ctx, in.Call)
		if err != nil {
			t.Fatalf("Lookup: %v", err)
		}
		if row == nil {
			t.Fatal("Lookup = nil; want the committed row")
		}
		if row.Protocol != in.Protocol {
			t.Fatalf("protocol = %q; want %q", row.Protocol, in.Protocol)
		}
		if !bytes.Equal(row.ContentSHA256, in.ContentSHA256[:]) {
			t.Fatalf("content digest = %x; want %x (binary values must round-trip exactly)", row.ContentSHA256, in.ContentSHA256)
		}
		if row.ReceiptID != in.ReceiptID {
			t.Fatalf("receipt = %q; want %q", row.ReceiptID, in.ReceiptID)
		}
		// Nanosecond input must be normalized to the microsecond precision of
		// the durable timestamp type in both dialects.
		if want := in.AdmittedAt.Truncate(time.Microsecond); !row.AdmittedAt.Equal(want) {
			t.Fatalf("admitted_at = %v; want %v", row.AdmittedAt, want)
		}
	})

	t.Run("a duplicate identity returns the committed row without overwriting it", func(t *testing.T) {
		st := open(t)
		ctx := context.Background()
		first := newAdmitInput(t)
		if inserted, _, err := st.Admit(ctx, first); err != nil || !inserted {
			t.Fatalf("first Admit = (%v,%v); want a new row", inserted, err)
		}

		second := first
		second.ReceiptID = newUUID(t)
		second.Protocol = "another-protocol"
		second.AdmittedAt = first.AdmittedAt.Add(time.Minute)
		inserted, existing, err := st.Admit(ctx, second)
		if err != nil {
			t.Fatalf("second Admit: %v", err)
		}
		if inserted || existing == nil {
			t.Fatalf("second Admit = (inserted=%v, existing=%v); want (false, committed row)", inserted, existing)
		}
		if existing.ReceiptID != first.ReceiptID || existing.Protocol != first.Protocol {
			t.Fatalf("returned row = %+v; want the original receipt %q and protocol %q",
				existing, first.ReceiptID, first.Protocol)
		}
		row, err := st.Lookup(ctx, first.Call)
		if err != nil || row == nil {
			t.Fatalf("Lookup after duplicate = (%v,%v); want the original row", row, err)
		}
		if row.ReceiptID != first.ReceiptID {
			t.Fatalf("stored receipt = %q; want %q (a conflict must never overwrite)", row.ReceiptID, first.ReceiptID)
		}
	})

	t.Run("concurrent admission of one identity inserts exactly once", func(t *testing.T) {
		st := open(t)
		ctx := context.Background()
		base := newAdmitInput(t)

		const workers = 8
		var wg sync.WaitGroup
		inserted := make([]bool, workers)
		existing := make([]*admission.StoredCall, workers)
		errs := make([]error, workers)
		inputs := make([]admission.AdmitInput, workers)
		for i := 0; i < workers; i++ {
			inputs[i] = base
			inputs[i].ReceiptID = newUUID(t)
		}
		start := make(chan struct{})
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				inserted[i], existing[i], errs[i] = st.Admit(ctx, inputs[i])
			}(i)
		}
		close(start)
		wg.Wait()

		var winners int
		var winnerReceipt string
		for i := 0; i < workers; i++ {
			if errs[i] != nil {
				t.Fatalf("worker %d: %v", i, errs[i])
			}
			if inserted[i] {
				winners++
				winnerReceipt = inputs[i].ReceiptID
			}
		}
		if winners != 1 {
			t.Fatalf("inserted admissions = %d; want exactly 1", winners)
		}
		for i := 0; i < workers; i++ {
			if inserted[i] {
				continue
			}
			if existing[i] == nil {
				t.Fatalf("worker %d: inserted=false with a nil existing row", i)
			}
			if existing[i].ReceiptID != winnerReceipt {
				t.Fatalf("worker %d returned receipt %q; want the single winner %q", i, existing[i].ReceiptID, winnerReceipt)
			}
		}
		if row, err := st.Lookup(ctx, base.Call); err != nil || row == nil {
			t.Fatalf("Lookup after the race = (%v,%v); want the committed row", row, err)
		} else if row.ReceiptID != winnerReceipt {
			t.Fatalf("stored receipt = %q; want the winner %q", row.ReceiptID, winnerReceipt)
		}
	})

	t.Run("a duplicate receipt id is refused and writes nothing", func(t *testing.T) {
		st := open(t)
		ctx := context.Background()
		first := newAdmitInput(t)
		if _, _, err := st.Admit(ctx, first); err != nil {
			t.Fatalf("first Admit: %v", err)
		}

		second := newAdmitInput(t)
		second.ReceiptID = first.ReceiptID
		if _, _, err := st.Admit(ctx, second); err == nil {
			t.Fatal("Admit with a duplicate receipt id succeeded; the unique constraint must refuse it")
		}
		if row, err := st.Lookup(ctx, second.Call); err != nil || row != nil {
			t.Fatalf("Lookup of the refused call = (%v,%v); want a miss", row, err)
		}
	})

	t.Run("a miss is not a failure", func(t *testing.T) {
		st := open(t)
		row, err := st.Lookup(context.Background(), newCall(t))
		if err != nil {
			t.Fatalf("Lookup of an unknown call = %v; want nil", err)
		}
		if row != nil {
			t.Fatalf("Lookup of an unknown call = %+v; want nil", row)
		}
	})

	t.Run("a committed admission is visible through a second handle", func(t *testing.T) {
		writer := open(t)
		reader := open(t)
		ctx := context.Background()
		in := newAdmitInput(t)
		if _, _, err := writer.Admit(ctx, in); err != nil {
			t.Fatalf("Admit through the writer: %v", err)
		}
		row, err := reader.Lookup(ctx, in.Call)
		if err != nil {
			t.Fatalf("Lookup through a second handle: %v", err)
		}
		if row == nil || row.ReceiptID != in.ReceiptID {
			t.Fatalf("second handle read %+v; want the committed receipt %q", row, in.ReceiptID)
		}
	})
}

// newAdmitInput returns a unique admission with a deliberately hostile digest
// (all byte values) and nanosecond precision time.
func newAdmitInput(t *testing.T) admission.AdmitInput {
	t.Helper()
	var digest [32]byte
	for i := range digest {
		digest[i] = byte(i * 7)
	}
	return admission.AdmitInput{
		Call:          newCall(t),
		Protocol:      "openai-chat-completions",
		ContentSHA256: digest,
		ReceiptID:     newUUID(t),
		AdmittedAt:    time.Date(2026, 12, 3, 9, 0, 0, 123456789, time.UTC),
	}
}

func newCall(t *testing.T) admission.Call {
	t.Helper()
	return admission.Call{
		Namespace:  "contract-" + newUUID(t),
		Generation: newUUID(t),
		CallID:     newUUID(t),
	}
}

func newUUID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("random uuid: %v", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}
