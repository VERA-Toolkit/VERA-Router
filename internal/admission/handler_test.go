// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The two identities below are canonical lowercase UUID v4 values; the wire
// rejects anything else.
const (
	testGeneration = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	testCallID     = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	testNamespace  = "test-namespace"
)

// fakeStore is an in-package persistence double. It models the same decisions as
// the PostgreSQL store (insert once per identity, report the committed row on
// conflict) so the wire behaviour can be tested without a database.
type fakeStore struct {
	mu   sync.Mutex
	rows map[string]*StoredCall

	lookupErr        error
	admitErr         error
	commitUnknown    bool
	readExistingFail bool
	raceWith         *StoredCall

	lookupCalls int
	admitCalls  int
}

func newFakeStore() *fakeStore {
	return &fakeStore{rows: map[string]*StoredCall{}}
}

func storeKey(c Call) string {
	return c.Namespace + "|" + c.Generation + "|" + c.CallID
}

func (s *fakeStore) Admit(_ context.Context, in AdmitInput) (bool, *StoredCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admitCalls++

	switch {
	case s.admitErr != nil:
		return false, nil, s.admitErr
	case s.commitUnknown:
		return false, nil, ErrStoreCommitUnknown
	case s.readExistingFail:
		return false, nil, ErrStoreReadExisting
	case s.raceWith != nil:
		race := *s.raceWith
		s.rows[storeKey(in.Call)] = &race
		s.raceWith = nil
		return false, &race, nil
	}
	if existing, ok := s.rows[storeKey(in.Call)]; ok {
		clone := *existing
		return false, &clone, nil
	}
	s.rows[storeKey(in.Call)] = &StoredCall{
		Protocol:      in.Protocol,
		ContentSHA256: append([]byte(nil), in.ContentSHA256[:]...),
		ReceiptID:     in.ReceiptID,
		AdmittedAt:    in.AdmittedAt,
	}
	return true, nil, nil
}

func (s *fakeStore) Lookup(_ context.Context, call Call) (*StoredCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lookupCalls++
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	row, ok := s.rows[storeKey(call)]
	if !ok {
		return nil, nil
	}
	clone := *row
	return &clone, nil
}

func (s *fakeStore) snapshot() map[string]StoredCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]StoredCall, len(s.rows))
	for k, v := range s.rows {
		out[k] = *v
	}
	return out
}

// ---- request helpers ----

type startOptions struct {
	namespace  string
	generation string
	callID     string
	protocol   string
	content    string
	binding    [3]string
	deadline   string // raw JSON; empty means null
	version    int
	extra      string // extra raw JSON members appended to the object
}

func defaultStartOptions() startOptions {
	return startOptions{
		namespace:  testNamespace,
		generation: testGeneration,
		callID:     testCallID,
		protocol:   protocolOpenAIChat,
		content:    `{"model":"test-model","messages":[{"role":"user","content":"hello"}]}`,
		binding:    [3]string{"responsibility-1", "arrangement-1", "assembly-1"},
		version:    1,
	}
}

func (o startOptions) body(t *testing.T) string {
	t.Helper()
	deadline := o.deadline
	if deadline == "" {
		deadline = "null"
	}
	var b strings.Builder
	b.WriteString(`{`)
	b.WriteString(`"version":` + jsonInt(t, o.version) + `,`)
	b.WriteString(`"call":{"namespace":` + jsonString(t, o.namespace) +
		`,"generation":` + jsonString(t, o.generation) +
		`,"call_id":` + jsonString(t, o.callID) + `},`)
	b.WriteString(`"protocol":` + jsonString(t, o.protocol) + `,`)
	b.WriteString(`"request_b64":` + jsonString(t, base64.StdEncoding.EncodeToString([]byte(o.content))) + `,`)
	b.WriteString(`"binding":{"responsibility_ref":` + jsonString(t, o.binding[0]) +
		`,"resource_arrangement_ref":` + jsonString(t, o.binding[1]) +
		`,"assembly_ref":` + jsonString(t, o.binding[2]) + `},`)
	b.WriteString(`"deadline":` + deadline)
	if o.extra != "" {
		b.WriteString(`,` + o.extra)
	}
	b.WriteString(`}`)
	return b.String()
}

func jsonString(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("marshal string: %v", err)
	}
	return string(b)
}

func jsonInt(t *testing.T, n int) string {
	t.Helper()
	b, err := json.Marshal(n)
	if err != nil {
		t.Fatalf("marshal int: %v", err)
	}
	return string(b)
}

func lookupBody(t *testing.T, version int) string {
	t.Helper()
	return `{"version":` + jsonInt(t, version) +
		`,"call":{"namespace":` + jsonString(t, testNamespace) +
		`,"generation":` + jsonString(t, testGeneration) +
		`,"call_id":` + jsonString(t, testCallID) + `},"view":"summary"}`
}

// ---- response helpers ----

type envelope struct {
	Version      int             `json:"version"`
	Call         *callJSON       `json:"call"`
	Result       string          `json:"result"`
	Knowledge    knowledgeJSON   `json:"knowledge"`
	Receipt      *receiptJSON    `json:"receipt"`
	Availability string          `json:"availability"`
	Ack          json.RawMessage `json:"ack"`
	Error        *errorJSON      `json:"error"`
}

func do(t *testing.T, h http.Handler, path, body string) (*httptest.ResponseRecorder, envelope) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("%s: response is not a JSON object (%v): %s", path, err, rec.Body.String())
	}
	for _, field := range []string{"version", "call", "result", "knowledge", "receipt", "availability", "ack", "error"} {
		if _, ok := raw[field]; !ok {
			t.Fatalf("%s: response envelope is missing %q: %s", path, field, rec.Body.String())
		}
	}
	var env envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s: decode response: %v", path, err)
	}
	return rec, env
}

func newTestHandler() (http.Handler, *fakeStore) {
	st := newFakeStore()
	svc := NewService(st)
	return NewHandler(svc, func(context.Context, *http.Request) (Identity, error) {
		return Identity{Principal: "test-principal"}, nil
	}), st
}

// ---- start ----

func TestStartAdmitsNewCall(t *testing.T) {
	h, st := newTestHandler()
	rec, env := do(t, h, startPath, defaultStartOptions().body(t))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201 (body %s)", rec.Code, rec.Body.String())
	}
	if env.Result != resultAccepted {
		t.Fatalf("result = %q; want %q", env.Result, resultAccepted)
	}
	if env.Knowledge.P1 != knowledgeCommitted {
		t.Fatalf("knowledge.p1 = %q; want committed", env.Knowledge.P1)
	}
	if env.Knowledge.Dispatch != knowledgeNotStarted || env.Knowledge.Content != knowledgeNotStarted || env.Knowledge.Cost != knowledgeNotStarted {
		t.Fatalf("knowledge = %+v; want dispatch/content/cost not_started (admission is not execution)", env.Knowledge)
	}
	if env.Receipt == nil {
		t.Fatal("receipt is null; a new admission must return one")
	}
	if env.Receipt.Admission != string(AdmissionNew) {
		t.Fatalf("receipt.admission = %q; want new", env.Receipt.Admission)
	}
	if !validUUIDv4(env.Receipt.ReceiptID) {
		t.Fatalf("receipt_id = %q; want a canonical UUID v4", env.Receipt.ReceiptID)
	}
	if _, err := time.Parse(deadlineLayout, env.Receipt.AdmittedAt); err != nil {
		t.Fatalf("admitted_at = %q; want UTC RFC3339 milliseconds: %v", env.Receipt.AdmittedAt, err)
	}
	if env.Availability != availabilityAvailable {
		t.Fatalf("availability = %q; want available", env.Availability)
	}
	if string(env.Ack) != "null" {
		t.Fatalf("ack = %s; want null", env.Ack)
	}
	if env.Error != nil {
		t.Fatalf("error = %+v; want null", env.Error)
	}
	if rows := st.snapshot(); len(rows) != 1 {
		t.Fatalf("committed rows = %d; want exactly 1", len(rows))
	}
}

func TestStartRedeliveryReturnsTheOriginalReceipt(t *testing.T) {
	h, st := newTestHandler()
	body := defaultStartOptions().body(t)

	first, firstEnv := do(t, h, startPath, body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d; want 201", first.Code)
	}
	second, secondEnv := do(t, h, startPath, body)

	if second.Code != http.StatusOK {
		t.Fatalf("second status = %d; want 200 (body %s)", second.Code, second.Body.String())
	}
	if secondEnv.Receipt == nil || firstEnv.Receipt == nil {
		t.Fatal("receipt missing on a re-delivery")
	}
	if secondEnv.Receipt.ReceiptID != firstEnv.Receipt.ReceiptID {
		t.Fatalf("re-delivery receipt_id = %q; want the original %q", secondEnv.Receipt.ReceiptID, firstEnv.Receipt.ReceiptID)
	}
	if secondEnv.Receipt.AdmittedAt != firstEnv.Receipt.AdmittedAt {
		t.Fatalf("re-delivery admitted_at = %q; want the original %q", secondEnv.Receipt.AdmittedAt, firstEnv.Receipt.AdmittedAt)
	}
	if secondEnv.Receipt.Admission != string(AdmissionExisting) {
		t.Fatalf("re-delivery admission = %q; want existing", secondEnv.Receipt.Admission)
	}
	if secondEnv.Knowledge.P1 != knowledgeCommitted {
		t.Fatalf("re-delivery knowledge.p1 = %q; want committed", secondEnv.Knowledge.P1)
	}
	if rows := st.snapshot(); len(rows) != 1 {
		t.Fatalf("committed rows = %d; want exactly 1", len(rows))
	}
	if st.admitCalls != 1 {
		t.Fatalf("store admits = %d; a re-delivery must not write again", st.admitCalls)
	}
}

func TestStartSameIdentityDifferentContentConflicts(t *testing.T) {
	h, st := newTestHandler()
	first, firstEnv := do(t, h, startPath, defaultStartOptions().body(t))
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d; want 201", first.Code)
	}

	changed := defaultStartOptions()
	changed.content = `{"model":"test-model","messages":[{"role":"user","content":"different"}]}`
	rec, env := do(t, h, startPath, changed.body(t))

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d; want 409 (body %s)", rec.Code, rec.Body.String())
	}
	if env.Result != resultError || env.Error == nil || env.Error.Code != codeBindingConflict {
		t.Fatalf("response = %+v; want error.binding_conflict", env)
	}
	if env.Receipt != nil {
		t.Fatal("conflict returned a receipt; the committed fact must not be replaced")
	}
	if env.Knowledge.P1 != knowledgeCommitted {
		t.Fatalf("knowledge.p1 = %q; want committed (the conflict was decided by reading a committed P1)", env.Knowledge.P1)
	}
	if env.Knowledge.Dispatch != knowledgeUnknown || env.Knowledge.Content != knowledgeUnknown || env.Knowledge.Cost != knowledgeUnknown {
		t.Fatalf("knowledge = %+v; want dispatch/content/cost unknown", env.Knowledge)
	}

	// The original row is untouched: a lookup still reports the original receipt.
	if rows := st.snapshot(); len(rows) != 1 {
		t.Fatalf("committed rows = %d; want exactly 1", len(rows))
	}
	_, lookupEnv := do(t, h, lookupPath, lookupBody(t, 1))
	if lookupEnv.Receipt == nil || lookupEnv.Receipt.ReceiptID != firstEnv.Receipt.ReceiptID {
		t.Fatalf("lookup receipt = %+v; want the original %q", lookupEnv.Receipt, firstEnv.Receipt.ReceiptID)
	}
}

// TestConflictEnvelopeKeepsCommittedP1Knowledge pins the §3 rule that an error
// response keeps the commit knowledge the code actually has: a conflict is
// decided by reading the committed P1 for this identity, so p1=committed, while
// no receipt of the other binding is disclosed.
func TestConflictEnvelopeKeepsCommittedP1Knowledge(t *testing.T) {
	h, _ := newTestHandler()
	if rec, _ := do(t, h, startPath, defaultStartOptions().body(t)); rec.Code != http.StatusCreated {
		t.Fatalf("first status = %d; want 201", rec.Code)
	}

	changed := defaultStartOptions()
	changed.content = `{"model":"test-model","messages":[{"role":"user","content":"different"}]}`
	body := changed.body(t)

	for attempt := 0; attempt < 2; attempt++ {
		rec, env := do(t, h, startPath, body)

		if rec.Code != http.StatusConflict {
			t.Fatalf("attempt %d status = %d; want 409 (body %s)", attempt, rec.Code, rec.Body.String())
		}
		if env.Version != 1 {
			t.Fatalf("version = %d; want 1", env.Version)
		}
		if env.Result != resultError {
			t.Fatalf("result = %q; want %q", env.Result, resultError)
		}
		if env.Call == nil {
			t.Fatal("call is null; a conflict must echo the requested identity")
		}
		if env.Call.Namespace != testNamespace || env.Call.Generation != testGeneration || env.Call.CallID != testCallID {
			t.Fatalf("call = %+v; want the requested identity", *env.Call)
		}
		wantKnowledge := knowledgeJSON{
			P1:       knowledgeCommitted,
			Dispatch: knowledgeUnknown,
			Content:  knowledgeUnknown,
			Cost:     knowledgeUnknown,
		}
		if env.Knowledge != wantKnowledge {
			t.Fatalf("attempt %d knowledge = %+v; want p1=committed with the other axes unknown", attempt, env.Knowledge)
		}
		if env.Receipt != nil {
			t.Fatal("receipt is not null; a conflict must not disclose the other binding's receipt")
		}
		if string(env.Ack) != "null" {
			t.Fatalf("ack = %s; want null", env.Ack)
		}
		if env.Error == nil || env.Error.Code != codeBindingConflict || env.Error.Message == "" {
			t.Fatalf("error = %+v; want code %q with a non-empty message", env.Error, codeBindingConflict)
		}
		if env.Availability != availabilityUnknown {
			t.Fatalf("availability = %q; want unknown", env.Availability)
		}
		if strings.Contains(rec.Body.String(), "receipt_id") {
			t.Fatalf("conflict body leaks a receipt: %s", rec.Body.String())
		}
	}
}

func TestStartSameIdentityDifferentBindingConflicts(t *testing.T) {
	h, _ := newTestHandler()
	if rec, _ := do(t, h, startPath, defaultStartOptions().body(t)); rec.Code != http.StatusCreated {
		t.Fatalf("first status = %d; want 201", rec.Code)
	}

	for _, mutate := range []func(*startOptions){
		func(o *startOptions) { o.binding[0] = "responsibility-2" },
		func(o *startOptions) { o.binding[1] = "arrangement-2" },
		func(o *startOptions) { o.binding[2] = "assembly-2" },
		func(o *startOptions) { o.deadline = `"2026-12-01T00:00:00.000Z"` },
	} {
		opts := defaultStartOptions()
		mutate(&opts)
		rec, env := do(t, h, startPath, opts.body(t))
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d; want 409 for a changed binding/deadline (body %s)", rec.Code, rec.Body.String())
		}
		if env.Error == nil || env.Error.Code != codeBindingConflict {
			t.Fatalf("error = %+v; want binding_conflict", env.Error)
		}
	}
}

// TestStartConcurrentInsertLosesToCommittedRow covers the race path where the
// insert conflicts after the pre-read: the committed row decides the result.
func TestStartConcurrentInsertLosesToCommittedRow(t *testing.T) {
	st := newFakeStore()
	// Seed the row a concurrent admission would have committed, with a
	// different receipt and a different content digest.
	st.raceWith = &StoredCall{
		Protocol:      protocolOpenAIChat,
		ContentSHA256: []byte("not-the-same-content-digest-32b!!"),
		ReceiptID:     "33333333-3333-4333-8333-333333333333",
		AdmittedAt:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	svc := NewService(st)
	h := NewHandler(svc, func(context.Context, *http.Request) (Identity, error) {
		return Identity{Principal: "test-principal"}, nil
	})

	rec, env := do(t, h, startPath, defaultStartOptions().body(t))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d; want 409 (the committed row has different content)", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeBindingConflict {
		t.Fatalf("error = %+v; want binding_conflict", env.Error)
	}
}

func TestStartReportsIndeterminateCommit(t *testing.T) {
	st := newFakeStore()
	st.commitUnknown = true
	h := NewHandler(NewService(st), func(context.Context, *http.Request) (Identity, error) {
		return Identity{Principal: "test-principal"}, nil
	})

	rec, env := do(t, h, startPath, defaultStartOptions().body(t))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeRecordingUnavailable {
		t.Fatalf("error = %+v; want recording_unavailable", env.Error)
	}
	if env.Knowledge.P1 != knowledgeUnknown {
		t.Fatalf("knowledge.p1 = %q; want unknown for an indeterminate commit", env.Knowledge.P1)
	}
	if env.Call == nil {
		t.Fatal("call is null; an indeterminate commit must echo the original identity")
	}
}

func TestStartReportsUnreadableStoreWithoutNotCommittedClaim(t *testing.T) {
	st := newFakeStore()
	st.lookupErr = context.DeadlineExceeded
	h := NewHandler(NewService(st), func(context.Context, *http.Request) (Identity, error) {
		return Identity{Principal: "test-principal"}, nil
	})

	rec, env := do(t, h, startPath, defaultStartOptions().body(t))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeRecordingUnavailable {
		t.Fatalf("error = %+v; want recording_unavailable", env.Error)
	}
	if env.Knowledge.P1 != knowledgeUnknown {
		t.Fatalf("knowledge.p1 = %q; want unknown (an unreadable store is not a determined failure)", env.Knowledge.P1)
	}
}

func TestStartRejectsUnsupportedProtocol(t *testing.T) {
	h, _ := newTestHandler()
	opts := defaultStartOptions()
	opts.protocol = protocolOpenAIResponses
	rec, env := do(t, h, startPath, opts.body(t))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("openai-responses status = %d; want 422", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeUnsupportedProtocol {
		t.Fatalf("error = %+v; want unsupported_protocol", env.Error)
	}

	opts = defaultStartOptions()
	opts.protocol = "made-up"
	rec, env = do(t, h, startPath, opts.body(t))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown protocol status = %d; want 422", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeUnsupportedProtocol {
		t.Fatalf("error = %+v; want unsupported_protocol", env.Error)
	}
}

func TestStartRejectsUnsupportedVersion(t *testing.T) {
	h, _ := newTestHandler()
	opts := defaultStartOptions()
	opts.version = 2
	rec, env := do(t, h, startPath, opts.body(t))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d; want 422", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeUnsupportedContract {
		t.Fatalf("error = %+v; want unsupported_contract", env.Error)
	}
}

func TestStartRejectsUnknownField(t *testing.T) {
	h, _ := newTestHandler()
	opts := defaultStartOptions()
	opts.extra = `"subject":"self-claimed"`
	rec, env := do(t, h, startPath, opts.body(t))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeInvalidEnvelope {
		t.Fatalf("error = %+v; want invalid_envelope", env.Error)
	}
}

func TestStartRejectsDuplicateKey(t *testing.T) {
	h, _ := newTestHandler()
	opts := defaultStartOptions()
	body := strings.Replace(opts.body(t), `{"version":1,`, `{"version":1,"version":1,`, 1)
	rec, env := do(t, h, startPath, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeInvalidEnvelope {
		t.Fatalf("error = %+v; want invalid_envelope", env.Error)
	}
}

func TestStartRequiresJSONContentType(t *testing.T) {
	h, _ := newTestHandler()
	req := httptest.NewRequest(http.MethodPost, startPath, strings.NewReader(defaultStartOptions().body(t)))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", rec.Code)
	}
}

func TestStartRejectsNonCanonicalUUID(t *testing.T) {
	h, st := newTestHandler()
	opts := defaultStartOptions()
	opts.callID = strings.ToUpper(testCallID)
	rec, env := do(t, h, startPath, opts.body(t))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeInvalidEnvelope {
		t.Fatalf("error = %+v; want invalid_envelope", env.Error)
	}
	if len(st.snapshot()) != 0 {
		t.Fatal("a rejected envelope reached the store")
	}
}

// ---- lookup ----

func TestLookupHitReturnsTheOriginalReceipt(t *testing.T) {
	h, _ := newTestHandler()
	_, admitEnv := do(t, h, startPath, defaultStartOptions().body(t))
	if admitEnv.Receipt == nil {
		t.Fatal("admission returned no receipt")
	}

	rec, env := do(t, h, lookupPath, lookupBody(t, 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if env.Result != resultFound {
		t.Fatalf("result = %q; want found", env.Result)
	}
	if env.Knowledge.P1 != knowledgeCommitted {
		t.Fatalf("knowledge.p1 = %q; want committed", env.Knowledge.P1)
	}
	if env.Receipt == nil || env.Receipt.ReceiptID != admitEnv.Receipt.ReceiptID {
		t.Fatalf("receipt = %+v; want the original %q", env.Receipt, admitEnv.Receipt.ReceiptID)
	}
	if env.Receipt.AdmittedAt != admitEnv.Receipt.AdmittedAt {
		t.Fatalf("admitted_at = %q; want the original %q", env.Receipt.AdmittedAt, admitEnv.Receipt.AdmittedAt)
	}
	if env.Availability != availabilityAvailable {
		t.Fatalf("availability = %q; want available", env.Availability)
	}
}

func TestLookupMissIsUnknownNotNotCommitted(t *testing.T) {
	h, _ := newTestHandler()
	rec, env := do(t, h, lookupPath, lookupBody(t, 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d; want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if env.Result != resultUnknown {
		t.Fatalf("result = %q; want unknown", env.Result)
	}
	want := knowledgeJSON{
		P1:       knowledgeUnknown,
		Dispatch: knowledgeUnknown,
		Content:  knowledgeUnknown,
		Cost:     knowledgeUnknown,
	}
	if env.Knowledge != want {
		t.Fatalf("knowledge = %+v; want all four axes unknown", env.Knowledge)
	}
	if env.Receipt != nil {
		t.Fatal("a miss returned a receipt")
	}
	if env.Availability != availabilityUnknown {
		t.Fatalf("availability = %q; want unknown", env.Availability)
	}
	if env.Error != nil {
		t.Fatal("a miss is not an error response")
	}
}

func TestLookupRejectsUnsupportedVersion(t *testing.T) {
	h, _ := newTestHandler()
	rec, env := do(t, h, lookupPath, lookupBody(t, 2))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d; want 422", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeUnsupportedContract {
		t.Fatalf("error = %+v; want unsupported_contract", env.Error)
	}
}

func TestLookupRejectsUnsupportedView(t *testing.T) {
	h, _ := newTestHandler()
	body := strings.Replace(lookupBody(t, 1), `"summary"`, `"full"`, 1)
	rec, env := do(t, h, lookupPath, body)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d; want 422", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeUnsupportedContract {
		t.Fatalf("error = %+v; want unsupported_contract", env.Error)
	}
}

func TestLookupReportsUnreadableStore(t *testing.T) {
	st := newFakeStore()
	st.lookupErr = context.DeadlineExceeded
	h := NewHandler(NewService(st), func(context.Context, *http.Request) (Identity, error) {
		return Identity{Principal: "test-principal"}, nil
	})

	rec, env := do(t, h, lookupPath, lookupBody(t, 1))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; want 503", rec.Code)
	}
	if env.Error == nil || env.Error.Code != codeRecordingUnavailable {
		t.Fatalf("error = %+v; want recording_unavailable", env.Error)
	}
	if env.Call == nil {
		t.Fatal("call is null; an unreadable store must echo the original identity")
	}
	want := knowledgeJSON{
		P1:       knowledgeUnknown,
		Dispatch: knowledgeUnknown,
		Content:  knowledgeUnknown,
		Cost:     knowledgeUnknown,
	}
	if env.Knowledge != want {
		t.Fatalf("knowledge = %+v; want all four axes unknown (never a false not_committed)", env.Knowledge)
	}
}

// ---- default construction stays fail-closed ----

func TestDefaultHandlerRejectsEveryRequest(t *testing.T) {
	h, st := func() (http.Handler, *fakeStore) {
		st := newFakeStore()
		return NewHandler(NewService(st), nil), st
	}()

	for _, tc := range []struct{ path, body string }{
		{startPath, defaultStartOptions().body(t)},
		{lookupPath, lookupBody(t, 1)},
	} {
		rec, env := do(t, h, tc.path, tc.body)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d; want 401 with the default resolver", tc.path, rec.Code)
		}
		if env.Error == nil || env.Error.Code != codeUnauthenticated {
			t.Fatalf("%s error = %+v; want unauthenticated", tc.path, env.Error)
		}
		if env.Call != nil {
			t.Fatalf("%s echoed the call; an authentication failure must not disclose object existence", tc.path)
		}
	}
	if st.lookupCalls != 0 || st.admitCalls != 0 {
		t.Fatalf("store touched before authentication: lookups=%d admits=%d", st.lookupCalls, st.admitCalls)
	}
}

func TestContextIdentityIsFailClosed(t *testing.T) {
	if _, err := ContextIdentity(context.Background(), httptest.NewRequest(http.MethodPost, startPath, nil)); err != ErrUnauthenticated {
		t.Fatalf("ContextIdentity on an empty context = %v; want ErrUnauthenticated", err)
	}
	ctx := WithIdentity(context.Background(), Identity{Principal: "test-principal"})
	id, err := ContextIdentity(ctx, httptest.NewRequest(http.MethodPost, startPath, nil))
	if err != nil {
		t.Fatalf("ContextIdentity with a verified identity = %v; want nil", err)
	}
	if id.Principal != "test-principal" {
		t.Fatalf("principal = %q; want test-principal", id.Principal)
	}
	if _, err := ContextIdentity(WithIdentity(context.Background(), Identity{}), httptest.NewRequest(http.MethodPost, startPath, nil)); err != ErrUnauthenticated {
		t.Fatalf("ContextIdentity with an empty identity = %v; want ErrUnauthenticated", err)
	}
}
