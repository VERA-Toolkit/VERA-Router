// SPDX-License-Identifier: Apache-2.0

package sqlitestore_test

import (
	"path/filepath"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/admissiontest"
	"github.com/VERA-Toolkit/VERA-Router/internal/sqlitestore"
)

// TestAdmissionStoreContractSQLite runs the shared dialect contract against the
// single-user SQLite bootstrap backend. It needs no external service, so it
// always runs.
func TestAdmissionStoreContractSQLite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "router.db")
	admissiontest.Run(t, func(t *testing.T) admission.Store {
		t.Helper()
		st, err := sqlitestore.Open(path)
		if err != nil {
			t.Fatalf("sqlitestore.Open: %v", err)
		}
		t.Cleanup(func() {
			if err := st.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
		})
		return st
	})
}
