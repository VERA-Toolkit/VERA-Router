// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

func allowIdentity(context.Context, *http.Request) (admission.Identity, error) {
	return admission.Identity{Principal: "dev:test"}, nil
}

func newModelChainServer(t *testing.T, svc *Service) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	Register(mux, svc, allowIdentity)
	return httptest.NewServer(mux)
}

func startEnvelope(t *testing.T, req admission.StartRequest) []byte {
	t.Helper()
	body := map[string]any{
		"version": 1,
		"call": map[string]any{
			"namespace":  req.Call.Namespace,
			"generation": req.Call.Generation,
			"call_id":    req.Call.CallID,
		},
		"protocol":    req.Protocol,
		"request_b64": base64.StdEncoding.EncodeToString(req.Request),
		"binding": map[string]any{
			"responsibility_ref":       req.Binding.ResponsibilityRef,
			"resource_arrangement_ref": req.Binding.ResourceArrangementRef,
			"assembly_ref":             req.Binding.AssemblyRef,
		},
		"deadline": nil,
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal start envelope: %v", err)
	}
	return data
}

func stopEnvelope(t *testing.T, call admission.Call) []byte {
	t.Helper()
	body := map[string]any{
		"version": 1,
		"call": map[string]any{
			"namespace":  call.Namespace,
			"generation": call.Generation,
			"call_id":    call.CallID,
		},
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal stop envelope: %v", err)
	}
	return data
}

func postJSON(t *testing.T, url string, body []byte) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

func decodeBody(t *testing.T, resp *http.Response) map[string]any {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var shape map[string]any
	if err := json.Unmarshal(data, &shape); err != nil {
		t.Fatalf("decode body %q: %v", data, err)
	}
	return shape
}

func errorCode(t *testing.T, shape map[string]any) string {
	t.Helper()
	errShape, ok := shape["error"].(map[string]any)
	if !ok {
		t.Fatalf("body %v has no error object", shape)
	}
	code, _ := errShape["code"].(string)
	return code
}

func TestDispatchRejectsMissingConfigurationWithZeroUpstream(t *testing.T) {
	svc, store, sender := newServiceHarness(t, Config{}, &ConfigError{Missing: []string{EnvAPIKey}})
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	srv := newModelChainServer(t, svc)
	defer srv.Close()

	resp := postJSON(t, srv.URL+DispatchPath, startEnvelope(t, req))
	if resp.StatusCode != http.StatusServiceUnavailable {
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 503 (body %s)", resp.StatusCode, body)
	}
	shape := decodeBody(t, resp)
	if got := errorCode(t, shape); got != codeConfigurationAvailable {
		t.Fatalf("error code = %q; want %q", got, codeConfigurationAvailable)
	}
	wire, _ := json.Marshal(shape)
	if !strings.Contains(string(wire), EnvAPIKey) {
		t.Fatalf("rejection does not name the missing variable: %s", wire)
	}
	if strings.Contains(string(wire), testSecret) {
		t.Fatal("the rejection contains a configured value")
	}
	if sender.callCount() != 0 {
		t.Fatalf("provider calls = %d; want 0", sender.callCount())
	}
}

func TestDispatchStreamsSSEAndCompletedEvent(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("Hel")
		_ = onDelta("lo")
		return &deepseek.StreamResult{
			Status:   deepseek.StreamCompleted,
			Response: completedResponse("Hello", &deepseek.Usage{PromptTokens: intPtr(10), CompletionTokens: intPtr(5), TotalTokens: intPtr(15)}),
		}
	}
	srv := newModelChainServer(t, svc)
	defer srv.Close()

	resp := postJSON(t, srv.URL+DispatchPath, startEnvelope(t, req))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d; want 200 (body %s)", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q; want text/event-stream", ct)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read SSE body: %v", err)
	}
	wire := string(body)
	if !strings.Contains(wire, "event: content.delta") || !strings.Contains(wire, "event: call.completed") {
		t.Fatalf("SSE body missing projected events:\n%s", wire)
	}
	if strings.Contains(wire, testSecret) {
		t.Fatal("the SSE projection contains a configured value")
	}
	if strings.Contains(wire, "event: tool_call.delta") {
		t.Fatalf("a text-only dispatch projected a tool call event:\n%s", wire)
	}
	if !strings.Contains(wire, "\"settled\":false") {
		t.Fatalf("completed event does not mark the local estimate unsettled:\n%s", wire)
	}
	if sender.callCount() != 1 {
		t.Fatalf("provider calls = %d; want 1", sender.callCount())
	}
}

// TestDispatchProjectsToolCallFragmentsOverSSE covers AC1 over the HTTP SSE
// projection: the frozen tool_call payload names index/tool_call_id/name/
// arguments and never carries an execution result.
func TestDispatchProjectsToolCallFragmentsOverSSE(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(_ context.Context, _ []byte, _ deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onToolCall(deepseek.ToolCallDelta{Index: 0, ID: "call_a", Type: deepseek.ToolTypeFunction, Name: "read_file"})
		_ = onToolCall(deepseek.ToolCallDelta{Index: 0, Arguments: `{"path":"a`})
		_ = onToolCall(deepseek.ToolCallDelta{Index: 0, Arguments: `.txt"}`})
		return &deepseek.StreamResult{
			Status: deepseek.StreamCompleted,
			Response: completedToolCallResponse("",
				deepseek.ToolCall{ID: "call_a", Type: deepseek.ToolTypeFunction, Function: deepseek.FunctionCall{Name: "read_file", Arguments: `{"path":"a.txt"}`}},
			),
		}
	}
	srv := newModelChainServer(t, svc)
	defer srv.Close()

	resp := postJSON(t, srv.URL+DispatchPath, startEnvelope(t, req))
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read SSE body: %v", err)
	}
	wire := string(body)
	if !strings.Contains(wire, "event: tool_call.delta") {
		t.Fatalf("SSE body missing the tool-call projection:\n%s", wire)
	}
	if !strings.Contains(wire, `"tool_call":{"index":0,"tool_call_id":"call_a","name":"read_file"}`) {
		t.Fatalf("tool_call payload does not carry the frozen fragment fields:\n%s", wire)
	}
	if !strings.Contains(wire, "event: call.completed") {
		t.Fatalf("SSE body missing the terminal event:\n%s", wire)
	}
	if strings.Contains(wire, "executed") || strings.Contains(wire, "tool_result") {
		t.Fatalf("the projection fabricated an execution result:\n%s", wire)
	}
}

func TestDispatchRejectsUnadmittedConflictAndSecondDispatch(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	srv := newModelChainServer(t, svc)
	defer srv.Close()

	// Unadmitted call: rejected with no upstream send.
	unadmitted := testStartRequest(t, testCall(t), validRequestBytes(t))
	resp := postJSON(t, srv.URL+DispatchPath, startEnvelope(t, unadmitted))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("unadmitted status = %d; want 409", resp.StatusCode)
	}
	if got := errorCode(t, decodeBody(t, resp)); got != codeNotAdmitted {
		t.Fatalf("unadmitted code = %q; want %q", got, codeNotAdmitted)
	}

	// Content changed after admission: conflict, zero upstream.
	admitted := testStartRequest(t, testCall(t), requestBytes(t, func(r *deepseek.Request) { r.Messages[0].Content = "original" }))
	store.put(admitted)
	changed := testStartRequest(t, admitted.Call, requestBytes(t, func(r *deepseek.Request) { r.Messages[0].Content = "changed" }))
	resp = postJSON(t, srv.URL+DispatchPath, startEnvelope(t, changed))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("conflict status = %d; want 409", resp.StatusCode)
	}
	if got := errorCode(t, decodeBody(t, resp)); got != "binding_conflict" {
		t.Fatalf("conflict code = %q; want binding_conflict", got)
	}
	if sender.callCount() != 0 {
		t.Fatalf("provider calls = %d; want 0 sends before any successful dispatch", sender.callCount())
	}

	// First dispatch succeeds; replay is rejected without a second upstream call.
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("ok")
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedResponse("ok", nil)}
	}
	resp = postJSON(t, srv.URL+DispatchPath, startEnvelope(t, admitted))
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if sender.callCount() != 1 {
		t.Fatalf("provider calls = %d; want 1", sender.callCount())
	}
	resp = postJSON(t, srv.URL+DispatchPath, startEnvelope(t, admitted))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("replay status = %d; want 409", resp.StatusCode)
	}
	if got := errorCode(t, decodeBody(t, resp)); got != codeDispatchConflict {
		t.Fatalf("replay code = %q; want %q", got, codeDispatchConflict)
	}
	if sender.callCount() != 1 {
		t.Fatalf("provider calls = %d; want 1 (no second attempt)", sender.callCount())
	}
}

func TestStopOverHTTPCancelsInFlightAndDoesNotFakeCompletion(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)

	started := make(chan struct{})
	canceled := make(chan struct{})
	sender.action = func(ctx context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("first")
		close(started)
		<-ctx.Done()
		close(canceled)
		return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: ctx.Err()}
	}
	srv := newModelChainServer(t, svc)
	defer srv.Close()

	type dispatchResult struct {
		resp *http.Response
		err  error
	}
	respCh := make(chan dispatchResult, 1)
	go func() {
		resp, err := http.Post(srv.URL+DispatchPath, "application/json", strings.NewReader(string(startEnvelope(t, req))))
		respCh <- dispatchResult{resp: resp, err: err}
	}()
	<-started
	var dispatched *http.Response
	select {
	case got := <-respCh:
		if got.err != nil {
			t.Fatalf("dispatch request: %v", got.err)
		}
		dispatched = got.resp
	case <-time.After(5 * time.Second):
		t.Fatal("the dispatch response never started")
	}

	stopResp := postJSON(t, srv.URL+StopPath, stopEnvelope(t, req.Call))
	if stopResp.StatusCode != http.StatusAccepted {
		t.Fatalf("stop status = %d; want 202", stopResp.StatusCode)
	}
	stopShape := decodeBody(t, stopResp)
	if got, _ := stopShape["result"].(string); got != StopRequested {
		t.Fatalf("stop result = %q; want %q", got, StopRequested)
	}

	<-canceled
	body, err := io.ReadAll(dispatched.Body)
	_ = dispatched.Body.Close()
	if err != nil {
		t.Fatalf("read interrupted SSE body: %v", err)
	}
	wire := string(body)
	if !strings.Contains(wire, "event: call.interrupted") {
		t.Fatalf("interrupted stream missing terminal event:\n%s", wire)
	}
	if strings.Contains(wire, "event: call.completed") {
		t.Fatalf("a stopped stream was projected as completed:\n%s", wire)
	}

	secondStop := postJSON(t, srv.URL+StopPath, stopEnvelope(t, req.Call))
	if secondStop.StatusCode != http.StatusOK {
		t.Fatalf("second stop status = %d; want 200", secondStop.StatusCode)
	}
	secondShape := decodeBody(t, secondStop)
	if got, _ := secondShape["result"].(string); got != StopAlreadyFinished {
		t.Fatalf("second stop result = %q; want %q", got, StopAlreadyFinished)
	}
}

func TestNoChatCompletionsBypassIsRegistered(t *testing.T) {
	mux := http.NewServeMux()
	Register(mux, NewService(newFakeStore(), fixedConfigLoader(testConfig(), nil), func(Config) Sender { return &fakeSender{} }), allowIdentity)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader("{}")))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /chat/completions = %d; want 404 (no generic bypass)", rec.Code)
	}
}

func TestDispatchRequiresJSONContentType(t *testing.T) {
	svc, _, _ := newServiceHarness(t, testConfig(), nil)
	srv := newModelChainServer(t, svc)
	defer srv.Close()
	resp, err := http.Post(srv.URL+DispatchPath, "text/plain", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d; want 400", resp.StatusCode)
	}
}
