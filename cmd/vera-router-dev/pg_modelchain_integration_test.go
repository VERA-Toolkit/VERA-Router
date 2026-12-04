// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
	"github.com/VERA-Toolkit/VERA-Router/internal/modelchain"
	"github.com/VERA-Toolkit/VERA-Router/internal/pgstore"
)

const pgDSNEnv = "VERA_TEST_PG_DSN"

func randomCall(t *testing.T) admission.Call {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatalf("random: %v", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	gen := h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
	var c [16]byte
	if _, err := rand.Read(c[:]); err != nil {
		t.Fatalf("random: %v", err)
	}
	c[6] = (c[6] & 0x0f) | 0x40
	c[8] = (c[8] & 0x3f) | 0x80
	ch := hex.EncodeToString(c[:])
	cid := ch[0:8] + "-" + ch[8:12] + "-" + ch[12:16] + "-" + ch[16:20] + "-" + ch[20:32]
	return admission.Call{Namespace: "e2e-" + gen, Generation: gen, CallID: cid}
}

func e2eRequest(t *testing.T) admission.StartRequest {
	t.Helper()
	return admission.StartRequest{
		Call:     randomCall(t),
		Protocol: "openai-chat",
		Request:  testChatRequestBytes(t),
		Binding: admission.Binding{
			ResponsibilityRef:      "e2e-responsibility",
			ResourceArrangementRef: "e2e-arrangement",
			AssemblyRef:            "e2e-assembly",
		},
	}
}

func fakeChunk(content string) string {
	return fmt.Sprintf("data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", content)
}

func fakeStreamBody(t *testing.T, content string) string {
	t.Helper()
	final := "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\ndata: [DONE]\n\n"
	return fakeChunk(content) + final
}

// TestManagedModelChainOnRealPostgresWithFakeProvider proves the whole minimal
// chain over real PostgreSQL and the real provider sender while the provider is
// a deterministic local stream: P1 start/replay/conflict, one real HTTP sender
// call with the exact admitted bytes, SSE content projection, a replay refused
// without a second upstream call, and Stop canceling an in-flight upstream.
func TestManagedModelChainOnRealPostgresWithFakeProvider(t *testing.T) {
	dsn := os.Getenv(pgDSNEnv)
	if dsn == "" {
		t.Skipf("SKIP (PostgreSQL model-chain e2e): %s is not set; real PostgreSQL behavior is NOT verified by this run", pgDSNEnv)
	}
	ctx := context.Background()
	pool, err := pgstore.NewPool(dsn)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Connect(ctx); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if err := pool.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := pool.Check(ctx); err != nil {
		t.Fatalf("Check: %v", err)
	}
	store := pgstore.NewAdmissionStore(pool)

	var (
		mu            sync.Mutex
		providerCalls int32
		providerBytes [][]byte
	)
	secondStarted := make(chan struct{})
	var secondOnce sync.Once
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := atomic.AddInt32(&providerCalls, 1)
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		providerBytes = append(providerBytes, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if call == 1 {
			_, _ = io.WriteString(w, fakeStreamBody(t, "Hello"))
			return
		}
		_, _ = io.WriteString(w, fakeChunk("first"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		secondOnce.Do(func() { close(secondStarted) })
		<-r.Context().Done()
	}))
	defer provider.Close()

	t.Setenv(modelchain.EnvAPIKey, "sk-test-e2e-not-a-real-credential")
	t.Setenv(modelchain.EnvModel, "deepseek-flash")
	t.Setenv(modelchain.EnvBaseURL, provider.URL)
	t.Setenv(modelchain.EnvPriceInput, "500000")
	t.Setenv(modelchain.EnvPriceOutput, "2000000")

	admissionSvc := admission.NewService(store)
	chainSvc := newModelChainService(store)
	srv := httptest.NewServer(withDevHeaders(buildMux(admissionSvc, chainSvc)))
	defer srv.Close()

	call := e2eRequest(t)
	envelope := startEnvelope(t, call)

	startResp := postJSON(t, srv.URL+"/vera/managed/v1/calls", envelope)
	startBody, _ := io.ReadAll(startResp.Body)
	_ = startResp.Body.Close()
	if startResp.StatusCode != http.StatusCreated {
		t.Fatalf("start status = %d; want 201 (body %s)", startResp.StatusCode, startBody)
	}
	replayResp := postJSON(t, srv.URL+"/vera/managed/v1/calls", envelope)
	replayBody, _ := io.ReadAll(replayResp.Body)
	_ = replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusOK || !strings.Contains(string(replayBody), "\"admission\":\"existing\"") {
		t.Fatalf("replay = (%d,%s); want 200 with the original receipt", replayResp.StatusCode, replayBody)
	}

	// Changed content is a conflict before any provider send.
	changed := call
	changedBytes, err := deepseek.EncodeRequest(&deepseek.Request{
		Model:         "deepseek-flash",
		Messages:      []deepseek.Message{{Role: deepseek.RoleUser, Content: "changed"}},
		Stream:        true,
		StreamOptions: &deepseek.StreamOptions{IncludeUsage: true},
		Thinking:      deepseek.ThinkingDisabled(),
	})
	if err != nil {
		t.Fatalf("encode changed request: %v", err)
	}
	changed.Request = changedBytes
	conflictResp := postJSON(t, srv.URL+"/vera/managed/v1/calls/dispatch", startEnvelope(t, changed))
	if conflictResp.StatusCode != http.StatusConflict {
		body, _ := io.ReadAll(conflictResp.Body)
		_ = conflictResp.Body.Close()
		t.Fatalf("changed-content dispatch = %d; want 409 (body %s)", conflictResp.StatusCode, body)
	}
	_, _ = io.Copy(io.Discard, conflictResp.Body)
	_ = conflictResp.Body.Close()
	if got := atomic.LoadInt32(&providerCalls); got != 0 {
		t.Fatalf("provider calls after a conflict = %d; want 0", got)
	}

	// First managed dispatch: the real sender contacts the fake provider once
	// with exactly the admitted bytes and the SSE projection completes.
	dispatchResp := postJSON(t, srv.URL+"/vera/managed/v1/calls/dispatch", envelope)
	if dispatchResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(dispatchResp.Body)
		_ = dispatchResp.Body.Close()
		t.Fatalf("dispatch status = %d; want 200 (body %s)", dispatchResp.StatusCode, body)
	}
	wire, _ := io.ReadAll(dispatchResp.Body)
	_ = dispatchResp.Body.Close()
	wireText := string(wire)
	if !strings.Contains(wireText, "event: content.delta") || !strings.Contains(wireText, "event: call.completed") {
		t.Fatalf("dispatch projection = %s; want content.delta and call.completed", wireText)
	}
	if !strings.Contains(wireText, "\"settled\":false") {
		t.Fatalf("dispatch projection = %s; want an unsettled local estimate", wireText)
	}
	if got := atomic.LoadInt32(&providerCalls); got != 1 {
		t.Fatalf("provider calls = %d; want 1", got)
	}
	mu.Lock()
	firstSent := providerBytes[0]
	mu.Unlock()
	if string(firstSent) != string(call.Request) {
		t.Fatalf("provider bytes = %q; want the admitted original bytes %q", firstSent, call.Request)
	}

	// Replay of the same call is refused with no second provider call.
	replayDispatch := postJSON(t, srv.URL+"/vera/managed/v1/calls/dispatch", envelope)
	replayDispatchBody, _ := io.ReadAll(replayDispatch.Body)
	_ = replayDispatch.Body.Close()
	if replayDispatch.StatusCode != http.StatusConflict || !strings.Contains(string(replayDispatchBody), "dispatch_conflict") {
		t.Fatalf("replayed dispatch = (%d,%s); want 409 dispatch_conflict", replayDispatch.StatusCode, replayDispatchBody)
	}
	if got := atomic.LoadInt32(&providerCalls); got != 1 {
		t.Fatalf("provider calls after replay = %d; want 1", got)
	}

	// Second call: Stop cancels the in-flight upstream on the same real store.
	second := e2eRequest(t)
	secondEnvelope := startEnvelope(t, second)
	secondStart := postJSON(t, srv.URL+"/vera/managed/v1/calls", secondEnvelope)
	_, _ = io.Copy(io.Discard, secondStart.Body)
	_ = secondStart.Body.Close()
	if secondStart.StatusCode != http.StatusCreated {
		t.Fatalf("second start status = %d; want 201", secondStart.StatusCode)
	}

	type dispatchResult struct {
		resp *http.Response
		err  error
	}
	respCh := make(chan dispatchResult, 1)
	go func() {
		resp, err := http.Post(srv.URL+"/vera/managed/v1/calls/dispatch", "application/json", strings.NewReader(string(secondEnvelope)))
		respCh <- dispatchResult{resp: resp, err: err}
	}()
	select {
	case <-secondStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the second provider call never started")
	}
	var secondResp *http.Response
	select {
	case got := <-respCh:
		if got.err != nil {
			t.Fatalf("second dispatch request: %v", got.err)
		}
		secondResp = got.resp
	case <-time.After(10 * time.Second):
		t.Fatal("the second dispatch response never started")
	}

	stopBody := map[string]any{
		"version": 1,
		"call": map[string]any{
			"namespace":  second.Call.Namespace,
			"generation": second.Call.Generation,
			"call_id":    second.Call.CallID,
		},
	}
	stopJSONBytes, _ := jsonMarshal(stopBody)
	stopResp := postJSON(t, srv.URL+"/vera/managed/v1/calls/stop", stopJSONBytes)
	stopShape, _ := io.ReadAll(stopResp.Body)
	_ = stopResp.Body.Close()
	if stopResp.StatusCode != http.StatusAccepted || !strings.Contains(string(stopShape), "\"result\":\"stop_requested\"") {
		t.Fatalf("stop = (%d,%s); want 202 stop_requested", stopResp.StatusCode, stopShape)
	}
	secondWire, _ := io.ReadAll(secondResp.Body)
	_ = secondResp.Body.Close()
	if !strings.Contains(string(secondWire), "event: call.interrupted") {
		t.Fatalf("stopped stream = %s; want the interrupted terminal event", secondWire)
	}
	if strings.Contains(string(secondWire), "event: call.completed") {
		t.Fatalf("stopped stream = %s; a stop must not be projected as completed", secondWire)
	}
}

func jsonMarshal(v any) ([]byte, error) {
	return json.Marshal(v)
}
