// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
	"github.com/VERA-Toolkit/VERA-Router/internal/sqlitestore"
)

func openTestStore(t *testing.T) *sqlitestore.Store {
	t.Helper()
	st, err := sqlitestore.Open(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func testChatRequestBytes(t *testing.T) []byte {
	t.Helper()
	data, err := deepseek.EncodeRequest(&deepseek.Request{
		Model:         "deepseek-flash",
		Messages:      []deepseek.Message{{Role: deepseek.RoleUser, Content: "hello"}},
		Stream:        true,
		StreamOptions: &deepseek.StreamOptions{IncludeUsage: true},
		Thinking:      deepseek.ThinkingDisabled(),
	})
	if err != nil {
		t.Fatalf("encode chat request: %v", err)
	}
	return data
}

func testAdmissionRequest(t *testing.T) admission.StartRequest {
	t.Helper()
	call := admission.Call{
		Namespace:  "dev-test",
		Generation: "3f0e4a7c-1c2b-4c3d-8e9f-000000000001",
		CallID:     "3f0e4a7c-1c2b-4c3d-8e9f-000000000002",
	}
	return admission.StartRequest{
		Call:     call,
		Protocol: "openai-chat",
		Request:  testChatRequestBytes(t),
		Binding: admission.Binding{
			ResponsibilityRef:      "dev-test-responsibility",
			ResourceArrangementRef: "dev-test-arrangement",
			AssemblyRef:            "dev-test-assembly",
		},
	}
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
		t.Fatalf("marshal envelope: %v", err)
	}
	return data
}

func newDevTestServer(t *testing.T, st admission.Store) *httptest.Server {
	t.Helper()
	mux := buildMux(admission.NewService(st), newModelChainService(st))
	return httptest.NewServer(withDevHeaders(mux))
}

func postJSON(t *testing.T, url string, body []byte) *http.Response {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	return resp
}

func TestNaiveChatCompletionsBypassIsNotServed(t *testing.T) {
	srv := newDevTestServer(t, openTestStore(t))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/chat/completions", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /chat/completions = %d; want 404", resp.StatusCode)
	}
}

func TestDispatchWithoutProviderConfigRejectsButAdmissionStillWorks(t *testing.T) {
	for _, key := range []string{
		"VERA_ROUTER_DEEPSEEK_API_KEY",
		"VERA_ROUTER_DEEPSEEK_MODEL",
		"VERA_ROUTER_PRICE_INPUT_MICRO_USD_PER_MTOKEN",
		"VERA_ROUTER_PRICE_OUTPUT_MICRO_USD_PER_MTOKEN",
	} {
		t.Setenv(key, "")
	}
	st := openTestStore(t)
	srv := newDevTestServer(t, st)
	defer srv.Close()

	req := testAdmissionRequest(t)
	envelope := startEnvelope(t, req)

	// P1 admission is unaffected by the missing model-chain configuration.
	startResp := postJSON(t, srv.URL+"/vera/managed/v1/calls", envelope)
	startBody, _ := io.ReadAll(startResp.Body)
	_ = startResp.Body.Close()
	if startResp.StatusCode != http.StatusCreated {
		t.Fatalf("start status = %d; want 201 (body %s)", startResp.StatusCode, startBody)
	}
	if got := startResp.Header.Get(devSafetyHeader); got != devSafetyValue {
		t.Fatalf("%s = %q; want %q", devSafetyHeader, got, devSafetyValue)
	}
	if !strings.Contains(string(startBody), "\"p1\":\"committed\"") {
		t.Fatalf("start body = %s; want p1 committed", startBody)
	}

	// Dispatch rejects before any provider send and names the missing variable,
	// never a configured value.
	dispatchResp := postJSON(t, srv.URL+"/vera/managed/v1/calls/dispatch", envelope)
	dispatchBody, _ := io.ReadAll(dispatchResp.Body)
	_ = dispatchResp.Body.Close()
	if dispatchResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("dispatch status = %d; want 503 (body %s)", dispatchResp.StatusCode, dispatchBody)
	}
	if !strings.Contains(string(dispatchBody), "configuration_unavailable") {
		t.Fatalf("dispatch body = %s; want configuration_unavailable", dispatchBody)
	}
	if !strings.Contains(string(dispatchBody), "VERA_ROUTER_DEEPSEEK_API_KEY") {
		t.Fatalf("dispatch body = %s; want the missing variable name", dispatchBody)
	}
	if !strings.Contains(string(dispatchBody), "\"dispatch\":\"unknown\"") {
		t.Fatalf("dispatch body = %s; want dispatch knowledge unknown", dispatchBody)
	}

	// The admission and lookup operations still answer normally.
	lookupBody := map[string]any{
		"version": 1,
		"call": map[string]any{
			"namespace":  req.Call.Namespace,
			"generation": req.Call.Generation,
			"call_id":    req.Call.CallID,
		},
		"view": "summary",
	}
	lookupJSON, _ := json.Marshal(lookupBody)
	lookupResp := postJSON(t, srv.URL+"/vera/managed/v1/calls/lookup", lookupJSON)
	lookupBytes, _ := io.ReadAll(lookupResp.Body)
	_ = lookupResp.Body.Close()
	if lookupResp.StatusCode != http.StatusOK || !strings.Contains(string(lookupBytes), "\"result\":\"found\"") {
		t.Fatalf("lookup = (%d,%s); want 200 found", lookupResp.StatusCode, lookupBytes)
	}
}

func TestBuildMuxKeepsSyntheticRoute(t *testing.T) {
	mux := buildMux(admission.NewService(openTestStore(t)), newModelChainService(openTestStore(t)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, syntheticPath, strings.NewReader("{\"model\":\"m\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"thinking\":{\"type\":\"disabled\"}}")))
	if rec.Code != http.StatusOK {
		t.Fatalf("synthetic route = %d; want 200", rec.Code)
	}
}

var _ = context.Background
