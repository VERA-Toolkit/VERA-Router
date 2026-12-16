// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sync"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// testSecret is a fake credential used to prove that no configured value leaks
// into an event, a rejection or an error string.
const testSecret = "sk-test-secret-value-must-not-leak"

func testConfig() Config {
	return Config{
		BaseURL:                       "https://api.deepseek.com",
		Model:                         "deepseek-flash",
		APIKey:                        testSecret,
		PriceInputMicroUSDPerMillion:  500_000,
		PriceOutputMicroUSDPerMillion: 2_000_000,
	}
}

func fixedConfigLoader(cfg Config, err error) func() (Config, error) {
	return func() (Config, error) { return cfg, err }
}

// requestBytes builds a dispatchable original request. The base request
// satisfies every dispatch precondition; mutate may change one field to build a
// rejection case.
func requestBytes(t *testing.T, mutate func(*deepseek.Request)) []byte {
	t.Helper()
	req := &deepseek.Request{
		Model:         "deepseek-flash",
		Messages:      []deepseek.Message{{Role: deepseek.RoleUser, Content: "hello"}},
		Stream:        true,
		StreamOptions: &deepseek.StreamOptions{IncludeUsage: true},
		Thinking:      deepseek.ThinkingDisabled(),
	}
	if mutate != nil {
		mutate(req)
	}
	data, err := deepseek.EncodeRequest(req)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	return data
}

func validRequestBytes(t *testing.T) []byte {
	t.Helper()
	return requestBytes(t, nil)
}

func testCall(t *testing.T) admission.Call {
	t.Helper()
	return admission.Call{Namespace: "test-ns-" + randomUUID(t), Generation: randomUUID(t), CallID: randomUUID(t)}
}

func randomUUID(t *testing.T) string {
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

func testStartRequest(t *testing.T, call admission.Call, request []byte) admission.StartRequest {
	t.Helper()
	return admission.StartRequest{
		Call:     call,
		Protocol: "openai-chat",
		Request:  request,
		Binding: admission.Binding{
			ResponsibilityRef:      "test-responsibility",
			ResourceArrangementRef: "test-arrangement",
			AssemblyRef:            "test-assembly",
		},
	}
}

func storeKey(c admission.Call) string {
	return c.Namespace + "/" + c.Generation + "/" + c.CallID
}

type fakeStore struct {
	mu      sync.Mutex
	rows    map[string]*admission.StoredCall
	err     error
	lookups int
}

func newFakeStore() *fakeStore {
	return &fakeStore{rows: make(map[string]*admission.StoredCall)}
}

func (s *fakeStore) Lookup(_ context.Context, call admission.Call) (*admission.StoredCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lookups++
	if s.err != nil {
		return nil, s.err
	}
	return s.rows[storeKey(call)], nil
}

// put commits the admission row the service will read. It mirrors the internal
// digest the admission package stores.
func (s *fakeStore) put(req admission.StartRequest) {
	digest := admission.ContentDigest(req)
	row := &admission.StoredCall{
		Protocol:      req.Protocol,
		ContentSHA256: append([]byte(nil), digest[:]...),
		ReceiptID:     randomUUIDPanic(),
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[storeKey(req.Call)] = row
}

func randomUUIDPanic() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

type fakeSender struct {
	mu       sync.Mutex
	calls    int
	requests [][]byte
	action   func(ctx context.Context, request []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult
}

func (f *fakeSender) Stream(ctx context.Context, request []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
	f.mu.Lock()
	f.calls++
	f.requests = append(f.requests, append([]byte(nil), request...))
	action := f.action
	f.mu.Unlock()
	if action != nil {
		return action(ctx, request, onDelta, onReasoning, onToolCall)
	}
	if err := onDelta("ok"); err != nil {
		return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: err}
	}
	return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedResponse("ok", nil)}
}

func (f *fakeSender) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func completedResponse(content string, usage *deepseek.Usage) *deepseek.Response {
	return &deepseek.Response{
		ID:      "chatcmpl-test",
		Object:  deepseek.ObjectCompletion,
		Created: 1,
		Model:   "deepseek-flash",
		Choices: []deepseek.Choice{{
			Index:        0,
			Message:      deepseek.Message{Role: deepseek.RoleAssistant, Content: content},
			FinishReason: deepseek.FinishReasonStop,
		}},
		Usage: usage,
	}
}

// completedToolCallResponse is the provider's completed response shape for a
// tool-call turn: one choice, finish_reason=tool_calls and complete calls.
func completedToolCallResponse(content string, calls ...deepseek.ToolCall) *deepseek.Response {
	return &deepseek.Response{
		ID:      "chatcmpl-test",
		Object:  deepseek.ObjectCompletion,
		Created: 1,
		Model:   "deepseek-flash",
		Choices: []deepseek.Choice{{
			Index:        0,
			Message:      deepseek.Message{Role: deepseek.RoleAssistant, Content: content, ToolCalls: calls},
			FinishReason: deepseek.FinishReasonToolCalls,
		}},
	}
}

func newServiceHarness(t *testing.T, cfg Config, loadErr error) (*Service, *fakeStore, *fakeSender) {
	t.Helper()
	store := newFakeStore()
	sender := &fakeSender{}
	svc := NewService(store, fixedConfigLoader(cfg, loadErr), func(Config) Sender { return sender })
	return svc, store, sender
}

func collect(t *testing.T, d *Dispatch) []Event {
	t.Helper()
	var events []Event
	d.Run(func(e Event) error {
		events = append(events, e)
		return nil
	})
	return events
}

func eventTypes(events []Event) []string {
	types := make([]string, len(events))
	for i := range events {
		types[i] = events[i].Type
	}
	return types
}

func lastEvent(t *testing.T, events []Event) Event {
	t.Helper()
	if len(events) == 0 {
		t.Fatal("no events were emitted")
	}
	return events[len(events)-1]
}

func marshalEvents(t *testing.T, events []Event) string {
	t.Helper()
	var out string
	for i := range events {
		data, err := json.Marshal(events[i])
		if err != nil {
			t.Fatalf("marshal event %d: %v", i, err)
		}
		out += string(data)
	}
	return out
}
