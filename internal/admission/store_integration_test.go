// SPDX-License-Identifier: Apache-2.0

package admission_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/pgstore"
)

// The integration tests need an explicit PostgreSQL DSN, exactly like the
// pgstore integration tests. They run in package serial (`-p 1`): the shared
// database schema is not created or altered by any other test process, and
// schema-changing pgstore tests must not run concurrently with this package.
const pgDSNEnv = "VERA_TEST_PG_DSN"

func testPGPool(t *testing.T) *pgstore.Pool {
	t.Helper()
	dsn := os.Getenv(pgDSNEnv)
	if dsn == "" {
		t.Skipf("SKIP (PostgreSQL admission integration): %s is not set; real PostgreSQL behavior is NOT verified by this run", pgDSNEnv)
	}
	p, err := pgstore.NewPool(dsn)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(p.Close)
	ctx := context.Background()
	if err := p.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := p.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := p.Check(ctx); err != nil {
		t.Fatalf("Check after Migrate: %v", err)
	}
	return p
}

const protocolOpenAIChat = "openai-chat"

// testUUID returns a random RFC 4122 version-4 UUID as canonical text.
func testUUID(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("random uuid: %v", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// testCall returns a call identity unique to this test run.
func testCall(t *testing.T) admission.Call {
	t.Helper()
	generation := testUUID(t)
	callID := testUUID(t)
	return admission.Call{Namespace: "it-managed-" + generation, Generation: generation, CallID: callID}
}

// deleteCalls removes only rows this package created; it never drops schema,
// namespaces shared with other tests, or anything outside router.managed_calls.
func deleteCalls(t *testing.T, pool *pgstore.Pool, namespace string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "DELETE FROM router.managed_calls WHERE namespace = $1", namespace); err != nil {
		t.Fatalf("delete test rows: %v", err)
	}
}

func countRows(t *testing.T, pool *pgstore.Pool, call admission.Call) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer conn.Release()
	var n int
	if err := conn.QueryRow(ctx,
		"SELECT COUNT(*) FROM router.managed_calls WHERE namespace = $1 AND generation = $2::uuid AND call_id = $3::uuid",
		call.Namespace, call.Generation, call.CallID).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

func startRequestFor(call admission.Call, content string) admission.StartRequest {
	return admission.StartRequest{
		Call:     call,
		Protocol: protocolOpenAIChat,
		Request:  []byte(content),
		Binding: admission.Binding{
			ResponsibilityRef:      "test-responsibility",
			ResourceArrangementRef: "test-arrangement",
			AssemblyRef:            "test-assembly",
		},
	}
}

// TestMigrateCreatesTheFrozenManagedCallsShape checks the v2 migration against
// the frozen persistence contract: exactly the minimal column set, the logical
// call identity as primary key, and a unique receipt_id. Any extra column (in
// particular subject/scope/keyed-digest columns) fails this test.
func TestMigrateCreatesTheFrozenManagedCallsShape(t *testing.T) {
	pool := testPGPool(t)
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	defer conn.Release()

	type column struct {
		name       string
		dataType   string
		isNullable string
	}
	rows, err := conn.Query(ctx, `
		SELECT column_name, data_type, is_nullable
		FROM information_schema.columns
		WHERE table_schema = 'router' AND table_name = 'managed_calls'
		ORDER BY ordinal_position`)
	if err != nil {
		t.Fatalf("query columns: %v", err)
	}
	var got []column
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.dataType, &c.isNullable); err != nil {
			t.Fatalf("scan column: %v", err)
		}
		got = append(got, c)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read columns: %v", err)
	}
	want := []column{
		{"namespace", "text", "NO"},
		{"generation", "uuid", "NO"},
		{"call_id", "uuid", "NO"},
		{"protocol", "text", "NO"},
		{"content_sha256", "bytea", "NO"},
		{"receipt_id", "uuid", "NO"},
		{"admitted_at", "timestamp with time zone", "NO"},
	}
	if len(got) != len(want) {
		t.Fatalf("columns = %v; want exactly %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("column %d = %v; want %v", i, got[i], want[i])
		}
	}

	pkCols, err := conn.Query(ctx, `
		SELECT a.attname
		FROM pg_index i
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
		WHERE i.indrelid = 'router.managed_calls'::regclass AND i.indisprimary`)
	if err != nil {
		t.Fatalf("query primary key: %v", err)
	}
	var pk []string
	for pkCols.Next() {
		var name string
		if err := pkCols.Scan(&name); err != nil {
			t.Fatalf("scan primary key: %v", err)
		}
		pk = append(pk, name)
	}
	if err := pkCols.Err(); err != nil {
		t.Fatalf("read primary key: %v", err)
	}
	if len(pk) != 3 || pk[0] != "namespace" || pk[1] != "generation" || pk[2] != "call_id" {
		t.Fatalf("primary key = %v; want (namespace, generation, call_id)", pk)
	}

	var uniqueCount int
	if err := conn.QueryRow(ctx, `
		SELECT COUNT(*) FROM pg_constraint
		WHERE conrelid = 'router.managed_calls'::regclass AND contype = 'u'`).Scan(&uniqueCount); err != nil {
		t.Fatalf("count unique constraints: %v", err)
	}
	if uniqueCount != 1 {
		t.Fatalf("unique constraints = %d; want exactly 1 (receipt_id)", uniqueCount)
	}
	var uniqueDef string
	if err := conn.QueryRow(ctx, `
		SELECT pg_get_constraintdef(oid) FROM pg_constraint
		WHERE conrelid = 'router.managed_calls'::regclass AND contype = 'u'`).Scan(&uniqueDef); err != nil {
		t.Fatalf("read unique constraint: %v", err)
	}
	if uniqueDef != "UNIQUE (receipt_id)" {
		t.Fatalf("unique constraint = %q; want UNIQUE (receipt_id)", uniqueDef)
	}
}

func TestPGAdmitIsIdempotentAndContentBound(t *testing.T) {
	pool := testPGPool(t)
	call := testCall(t)
	t.Cleanup(func() { deleteCalls(t, pool, call.Namespace) })

	svc := admission.NewService(pgstore.NewAdmissionStore(pool))
	ctx := context.Background()
	req := startRequestFor(call, `{"model":"m","messages":[{"role":"user","content":"a"}]}`)

	first, err := svc.Admit(ctx, req)
	if err != nil {
		t.Fatalf("first Admit: %v", err)
	}
	if first.Admission != admission.AdmissionNew {
		t.Fatalf("first admission = %q; want new", first.Admission)
	}

	second, err := svc.Admit(ctx, req)
	if err != nil {
		t.Fatalf("second Admit: %v", err)
	}
	if second.Admission != admission.AdmissionExisting {
		t.Fatalf("second admission = %q; want existing", second.Admission)
	}
	if second.Receipt.ReceiptID != first.Receipt.ReceiptID {
		t.Fatalf("second receipt = %q; want the original %q", second.Receipt.ReceiptID, first.Receipt.ReceiptID)
	}
	if !second.Receipt.AdmittedAt.Equal(first.Receipt.AdmittedAt) {
		t.Fatalf("second admitted_at = %v; want the original %v", second.Receipt.AdmittedAt, first.Receipt.AdmittedAt)
	}
	if n := countRows(t, pool, call); n != 1 {
		t.Fatalf("rows = %d; want exactly 1", n)
	}

	// Same identity, different content: explicit conflict, stored fact intact.
	changed := startRequestFor(call, `{"model":"m","messages":[{"role":"user","content":"b"}]}`)
	if _, err := svc.Admit(ctx, changed); !errors.Is(err, admission.ErrBindingConflict) {
		t.Fatalf("Admit with changed content = %v; want admission.ErrBindingConflict", err)
	}
	lookup, err := svc.Lookup(ctx, admission.LookupRequest{Call: call, View: "summary"})
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if !lookup.Found {
		t.Fatal("Lookup = not found; the committed admission must survive a conflict")
	}
	if lookup.Receipt.ReceiptID != first.Receipt.ReceiptID {
		t.Fatalf("lookup receipt = %q; want the original %q", lookup.Receipt.ReceiptID, first.Receipt.ReceiptID)
	}
	if n := countRows(t, pool, call); n != 1 {
		t.Fatalf("rows = %d; want exactly 1 after a conflict", n)
	}
}

func TestPGConcurrentAdmitSameIdentityYieldsOneRow(t *testing.T) {
	pool := testPGPool(t)
	call := testCall(t)
	t.Cleanup(func() { deleteCalls(t, pool, call.Namespace) })

	svc := admission.NewService(pgstore.NewAdmissionStore(pool))
	ctx := context.Background()
	req := startRequestFor(call, `{"model":"m","messages":[{"role":"user","content":"concurrent"}]}`)

	const workers = 8
	var wg sync.WaitGroup
	results := make([]admission.AdmitResult, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = svc.Admit(ctx, req)
		}(i)
	}
	close(start)
	wg.Wait()

	var newCount int
	var receiptID string
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		if results[i].Admission == admission.AdmissionNew {
			newCount++
		}
		if receiptID == "" {
			receiptID = results[i].Receipt.ReceiptID
			continue
		}
		if results[i].Receipt.ReceiptID != receiptID {
			t.Fatalf("worker %d returned receipt %q; want the single receipt %q", i, results[i].Receipt.ReceiptID, receiptID)
		}
	}
	if newCount != 1 {
		t.Fatalf("new admissions = %d; want exactly 1", newCount)
	}
	if n := countRows(t, pool, call); n != 1 {
		t.Fatalf("rows = %d; want exactly 1", n)
	}
}

func TestPGAdmissionSurvivesPoolReconnect(t *testing.T) {
	pool := testPGPool(t)
	call := testCall(t)
	t.Cleanup(func() { deleteCalls(t, pool, call.Namespace) })

	svc := admission.NewService(pgstore.NewAdmissionStore(pool))
	ctx := context.Background()
	admitted, err := svc.Admit(ctx, startRequestFor(call, `{"model":"m"}`))
	if err != nil {
		t.Fatalf("Admit: %v", err)
	}

	// A separate pool observes the committed row: the receipt is durable, not
	// process memory.
	other := testPGPool(t)
	lookup, err := admission.NewService(pgstore.NewAdmissionStore(other)).Lookup(ctx, admission.LookupRequest{Call: call, View: "summary"})
	if err != nil {
		t.Fatalf("Lookup through a second pool: %v", err)
	}
	if !lookup.Found {
		t.Fatal("Lookup through a second pool = not found; want the committed admission")
	}
	if lookup.Receipt.ReceiptID != admitted.Receipt.ReceiptID {
		t.Fatalf("receipt = %q; want %q", lookup.Receipt.ReceiptID, admitted.Receipt.ReceiptID)
	}
}

func TestPGLookupMissIsNotAFailure(t *testing.T) {
	pool := testPGPool(t)
	call := testCall(t)
	t.Cleanup(func() { deleteCalls(t, pool, call.Namespace) })

	lookup, err := admission.NewService(pgstore.NewAdmissionStore(pool)).Lookup(context.Background(), admission.LookupRequest{Call: call, View: "summary"})
	if err != nil {
		t.Fatalf("Lookup = %v; want nil for a miss", err)
	}
	if lookup.Found {
		t.Fatal("Lookup = found; want a miss")
	}
}
