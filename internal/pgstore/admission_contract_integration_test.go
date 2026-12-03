// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/admissiontest"
)

// TestAdmissionStoreContractPostgres runs the same dialect contract as the
// SQLite backend against real PostgreSQL. It is skipped with an explicit reason
// when VERA_TEST_PG_DSN is unset; a green run without that variable proves
// nothing about PostgreSQL behavior.
func TestAdmissionStoreContractPostgres(t *testing.T) {
	dsn := testDSN(t)
	migrateForTest(t, dsn)

	admissiontest.Run(t, func(t *testing.T) admission.Store {
		t.Helper()
		return NewAdmissionStore(connectPool(t, dsn))
	})
}
