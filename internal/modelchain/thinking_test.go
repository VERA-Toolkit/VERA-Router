// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

func intPtr(v int64) *int64 { return &v }

func strPtr(s string) *string { return &s }

func enabledConfig() Config {
	cfg := testConfig()
	cfg.AllowThinking = true
	return cfg
}

func enabledRequestBytes(t *testing.T, model, effort string, mutate func(*deepseek.Request)) []byte {
	t.Helper()
	req := &deepseek.Request{
		Model:           model,
		Messages:        []deepseek.Message{{Role: deepseek.RoleUser, Content: "hello"}},
		Stream:          true,
		StreamOptions:   &deepseek.StreamOptions{IncludeUsage: true},
		Thinking:        deepseek.ThinkingEnabled(),
		ReasoningEffort: effort,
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

func rawChatRequest(thinking, effort, extra string) []byte {
	parts := []string{
		`"model":"deepseek-flash"`,
		`"messages":[{"role":"user","content":"hi"}]`,
		`"stream":true`,
		`"stream_options":{"include_usage":true}`,
	}
	if thinking != "" {
		parts = append(parts, `"thinking":`+thinking)
	}
	if effort != "" {
		parts = append(parts, `"reasoning_effort":"`+effort+`"`)
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	return []byte("{" + strings.Join(parts, ",") + "}")
}

func fullUsage() *deepseek.Usage {
	return &deepseek.Usage{
		PromptTokens:            intPtr(10),
		CompletionTokens:        intPtr(5),
		TotalTokens:             intPtr(15),
		PromptTokensDetails:     &deepseek.PromptTokensDetails{CachedTokens: intPtr(4)},
		CompletionTokensDetails: &deepseek.CompletionTokensDetails{ReasoningTokens: intPtr(3)},
		PromptCacheHitTokens:    intPtr(4),
		PromptCacheMissTokens:   intPtr(6),
	}
}

func TestEnabledThinkingDispatchProjectsReasoningSeparately(t *testing.T) {
	svc, store, sender := newServiceHarness(t, enabledConfig(), nil)
	req := testStartRequest(t, testCall(t), enabledRequestBytes(t, "deepseek-flash", deepseek.ReasoningEffortLow, nil))
	store.put(req)
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, _ deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onReasoning("First I think. ")
		_ = onReasoning("Second I plan.")
		_ = onDelta("Let me ")
		_ = onDelta("look.")
		resp := completedResponse("Let me look.", fullUsage())
		resp.SystemFingerprint = "fp_test"
		resp.Choices[0].Message.ReasoningContent = strPtr("First I think. Second I plan.")
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: resp}
	}

	d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	wantTypes := []string{
		EventCallStarted, EventReasoningDelta, EventReasoningDelta,
		EventContentDelta, EventContentDelta, EventCallCompleted,
	}
	gotTypes := eventTypes(events)
	if strings.Join(gotTypes, ",") != strings.Join(wantTypes, ",") {
		t.Fatalf("event types = %v; want %v", gotTypes, wantTypes)
	}
	if events[1].Type != EventReasoningDelta || events[1].Delta != "First I think. " ||
		events[2].Delta != "Second I plan." {
		t.Fatalf("reasoning delta events = %+v / %+v", events[1], events[2])
	}
	if events[3].Delta != "Let me " || events[4].Delta != "look." {
		t.Fatalf("content delta events = %+v / %+v", events[3], events[4])
	}
	for _, ev := range events {
		if ev.Type == EventReasoningDelta && strings.Contains(ev.Delta, "Let me") {
			t.Fatalf("content leaked into reasoning event: %+v", ev)
		}
		if ev.Type == EventContentDelta && strings.Contains(ev.Delta, "think") {
			t.Fatalf("reasoning leaked into content event: %+v", ev)
		}
	}

	terminal := lastEvent(t, events)
	if terminal.Type != EventCallCompleted || terminal.FinishReason != deepseek.FinishReasonStop {
		t.Fatalf("terminal = (%q,%q); want completed/stop", terminal.Type, terminal.FinishReason)
	}
	if terminal.ReasoningContent == nil || *terminal.ReasoningContent != "First I think. Second I plan." {
		t.Fatalf("final reasoning_content = %v", terminal.ReasoningContent)
	}
	if terminal.RequestedModel != "deepseek-flash" || terminal.ServedModel != "deepseek-flash" ||
		terminal.SystemFingerprint != "fp_test" {
		t.Fatalf("model metadata = requested %q served %q fingerprint %q",
			terminal.RequestedModel, terminal.ServedModel, terminal.SystemFingerprint)
	}
	usage := terminal.Usage
	if usage == nil {
		t.Fatal("completed event lost usage")
	}
	if usage.PromptTokens == nil || *usage.PromptTokens != 10 ||
		usage.CompletionTokens == nil || *usage.CompletionTokens != 5 ||
		usage.TotalTokens == nil || *usage.TotalTokens != 15 {
		t.Fatalf("usage totals = %+v; reasoning_tokens must not be added", usage)
	}
	if usage.CompletionTokensDetails == nil || usage.CompletionTokensDetails.ReasoningTokens == nil ||
		*usage.CompletionTokensDetails.ReasoningTokens != 3 {
		t.Fatalf("reasoning_tokens = %+v; want 3", usage.CompletionTokensDetails)
	}
	if usage.PromptTokensDetails == nil || usage.PromptTokensDetails.CachedTokens == nil ||
		*usage.PromptTokensDetails.CachedTokens != 4 {
		t.Fatalf("cached_tokens = %+v; want 4", usage.PromptTokensDetails)
	}
	if usage.PromptCacheHitTokens == nil || *usage.PromptCacheHitTokens != 4 ||
		usage.PromptCacheMissTokens == nil || *usage.PromptCacheMissTokens != 6 {
		t.Fatalf("cache hit/miss = %v/%v; want 4/6", usage.PromptCacheHitTokens, usage.PromptCacheMissTokens)
	}
	if terminal.Estimate == nil || terminal.Estimate.TotalMicroUSD != 15 {
		t.Fatalf("estimate = %+v; want 15 micro-USD (reasoning_tokens is a breakdown, not added)", terminal.Estimate)
	}

	wire, err := json.Marshal(terminal)
	if err != nil {
		t.Fatalf("marshal terminal: %v", err)
	}
	for _, want := range []string{
		`"reasoning_content":"First I think. Second I plan."`,
		`"requested_model":"deepseek-flash"`, `"served_model":"deepseek-flash"`,
		`"system_fingerprint":"fp_test"`, `"reasoning_tokens":3`, `"cached_tokens":4`,
		`"prompt_cache_hit_tokens":4`, `"prompt_cache_miss_tokens":6`,
	} {
		if !strings.Contains(string(wire), want) {
			t.Fatalf("terminal wire lacks %s: %s", want, wire)
		}
	}
	reasoningEvent, err := json.Marshal(events[1])
	if err != nil {
		t.Fatalf("marshal reasoning event: %v", err)
	}
	if !strings.Contains(string(reasoningEvent), `"type":"reasoning.delta"`) ||
		!strings.Contains(string(reasoningEvent), `"delta":"First I think. "`) {
		t.Fatalf("reasoning delta wire = %s", reasoningEvent)
	}
	if strings.Contains(string(reasoningEvent), `"reasoning_content"`) {
		t.Fatalf("reasoning.delta carried reasoning_content instead of delta: %s", reasoningEvent)
	}
}

func TestDisabledThinkingDiscardsInjectedReasoning(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, _ deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onReasoning("injected-thought") // must be discarded while disabled
		_ = onDelta("ok")
		resp := completedResponse("ok", &deepseek.Usage{PromptTokens: intPtr(10), CompletionTokens: intPtr(5), TotalTokens: intPtr(15)})
		resp.Choices[0].Message.ReasoningContent = strPtr("injected-thought")
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: resp}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	wantTypes := []string{EventCallStarted, EventContentDelta, EventCallCompleted}
	if got := eventTypes(events); strings.Join(got, ",") != strings.Join(wantTypes, ",") {
		t.Fatalf("event types = %v; want %v", got, wantTypes)
	}
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallCompleted || terminal.ReasoningContent != nil {
		t.Fatalf("terminal = %+v; disabled must not carry reasoning", terminal)
	}
	wire := marshalEvents(t, events)
	if strings.Contains(wire, "injected-thought") || strings.Contains(wire, "reasoning") {
		t.Fatalf("disabled projection leaked reasoning: %s", wire)
	}
}

func modelchainChunk(t *testing.T, delta map[string]any, finish any, usage any) string {
	t.Helper()
	choice := map[string]any{
		"index": 0, "delta": delta, "finish_reason": finish, "logprobs": nil,
	}
	chunk := map[string]any{
		"id": "chatcmpl-r", "object": deepseek.ObjectCompletionChunk,
		"created": 1, "model": "deepseek-flash", "system_fingerprint": "fp_sse",
		"choices": []any{choice},
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	data, err := json.Marshal(chunk)
	if err != nil {
		t.Fatalf("marshal chunk: %v", err)
	}
	return "data: " + string(data) + "\n\n"
}

func fullUsageJSON() map[string]any {
	return map[string]any{
		"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
		"prompt_tokens_details":     map[string]any{"cached_tokens": 4},
		"completion_tokens_details": map[string]any{"reasoning_tokens": 3},
		"prompt_cache_hit_tokens":   4, "prompt_cache_miss_tokens": 6,
	}
}

func newHTTPServiceHarness(t *testing.T, cfg Config, handler http.Handler) (*Service, *fakeStore, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cfg.BaseURL = srv.URL
	store := newFakeStore()
	svc := NewService(store, fixedConfigLoader(cfg, nil), func(Config) Sender { return NewHTTPSender(cfg) })
	return svc, store, srv
}

func sseHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}
}

func TestEnabledThinkingOverHTTPSSEProjectsReasoning(t *testing.T) {
	body := modelchainChunk(t, map[string]any{"role": "assistant", "reasoning_content": "r1 "}, nil, nil) +
		modelchainChunk(t, map[string]any{"reasoning_content": "r2"}, nil, nil) +
		modelchainChunk(t, map[string]any{"content": "c1"}, nil, nil) +
		modelchainChunk(t, map[string]any{}, deepseek.FinishReasonStop, fullUsageJSON()) +
		"data: [DONE]\n\n"
	svc, store, _ := newHTTPServiceHarness(t, enabledConfig(), sseHandler(body))
	reqBytes := enabledRequestBytes(t, "deepseek-flash", deepseek.ReasoningEffortLow, func(r *deepseek.Request) {
		r.Tools = []deepseek.Tool{{Type: deepseek.ToolTypeFunction, Function: deepseek.FunctionDef{Name: "read_file"}}}
		r.Messages = []deepseek.Message{
			{Role: deepseek.RoleUser, Content: "hello"},
			{Role: deepseek.RoleAssistant, Content: "", ReasoningContent: strPtr("prior thought"),
				ToolCalls: []deepseek.ToolCall{{ID: "call_1", Type: deepseek.ToolTypeFunction, Function: deepseek.FunctionCall{Name: "read_file", Arguments: "{}"}}}},
			{Role: deepseek.RoleTool, Content: "{}", ToolCallID: "call_1"},
		}
	})
	req := testStartRequest(t, testCall(t), reqBytes)
	store.put(req)
	d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	var reasoningDeltas, contentDeltas []string
	for _, ev := range events {
		switch ev.Type {
		case EventReasoningDelta:
			reasoningDeltas = append(reasoningDeltas, ev.Delta)
		case EventContentDelta:
			contentDeltas = append(contentDeltas, ev.Delta)
		}
	}
	if strings.Join(reasoningDeltas, "|") != "r1 |r2" {
		t.Fatalf("reasoning deltas = %q", reasoningDeltas)
	}
	if strings.Join(contentDeltas, "|") != "c1" {
		t.Fatalf("content deltas = %q", contentDeltas)
	}
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallCompleted || terminal.ReasoningContent == nil || *terminal.ReasoningContent != "r1 r2" {
		t.Fatalf("terminal = (%q, reasoning %v); want completed with accumulated reasoning", terminal.Type, terminal.ReasoningContent)
	}
	if terminal.ServedModel != "deepseek-flash" || terminal.SystemFingerprint != "fp_sse" {
		t.Fatalf("model metadata = %q/%q", terminal.ServedModel, terminal.SystemFingerprint)
	}
	if terminal.Usage == nil || terminal.Usage.CompletionTokensDetails == nil ||
		terminal.Usage.CompletionTokensDetails.ReasoningTokens == nil ||
		*terminal.Usage.CompletionTokensDetails.ReasoningTokens != 3 {
		t.Fatalf("usage reasoning_tokens = %+v; want 3", terminal.Usage)
	}
	if len(terminal.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; null logprobs must not be diagnosed", terminal.Diagnostics)
	}
	wire := marshalEvents(t, events)
	if strings.Contains(wire, `"logprobs"`) || strings.Contains(wire, "future") {
		t.Fatalf("provider-only fields leaked into the projection: %s", wire)
	}
}

func TestDisabledThinkingOverHTTPSSEDiscardsInjectedReasoning(t *testing.T) {
	body := modelchainChunk(t, map[string]any{"role": "assistant", "reasoning_content": "injected-sse-thought"}, nil, nil) +
		modelchainChunk(t, map[string]any{"content": "hi"}, nil, nil) +
		modelchainChunk(t, map[string]any{}, deepseek.FinishReasonStop, map[string]any{
			"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
		}) +
		"data: [DONE]\n\n"
	svc, store, _ := newHTTPServiceHarness(t, testConfig(), sseHandler(body))
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallCompleted || terminal.ReasoningContent != nil {
		t.Fatalf("terminal = %+v; disabled must complete without reasoning", terminal)
	}
	for _, ev := range events {
		if ev.Type == EventReasoningDelta {
			t.Fatalf("disabled projection emitted reasoning.delta: %+v", ev)
		}
	}
	wire := marshalEvents(t, events)
	if strings.Contains(wire, "injected-sse-thought") || strings.Contains(wire, "reasoning") {
		t.Fatalf("disabled SSE projection leaked upstream reasoning: %s", wire)
	}
}

func TestBeginRejectsThinkingEffortContractViolations(t *testing.T) {
	cases := []struct {
		name string
		cfg  Config
		body []byte
	}{
		{"enabled request missing effort", enabledConfig(),
			rawChatRequest(`{"type":"enabled"}`, "", "")},
		{"enabled request medium effort", enabledConfig(),
			rawChatRequest(`{"type":"enabled"}`, "medium", "")},
		{"enabled request ultra effort", enabledConfig(),
			rawChatRequest(`{"type":"enabled"}`, "ultra", "")},
		{"enabled request none effort", enabledConfig(),
			rawChatRequest(`{"type":"enabled"}`, "none", "")},
		{"enabled request minimal effort", enabledConfig(),
			rawChatRequest(`{"type":"enabled"}`, "minimal", "")},
		{"enabled request xhigh effort", enabledConfig(),
			rawChatRequest(`{"type":"enabled"}`, "xhigh", "")},
		{"disabled request with effort", testConfig(),
			rawChatRequest(`{"type":"disabled"}`, "low", "")},
		{"enabled request while Router capability gate is disabled", testConfig(),
			rawChatRequest(`{"type":"enabled"}`, "low", "")},
		{"missing thinking switch", testConfig(),
			rawChatRequest("", "", "")},
		{"reasoning_content on a user message", enabledConfig(),
			[]byte(`{"model":"deepseek-flash","messages":[{"role":"user","content":"hi","reasoning_content":"x"}],"stream":true,"stream_options":{"include_usage":true},"thinking":{"type":"enabled"},"reasoning_effort":"low"}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, sender := newServiceHarness(t, tc.cfg, nil)
			req := testStartRequest(t, testCall(t), tc.body)
			store.put(req)
			if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Begin = %v; want ErrInvalidRequest", err)
			}
			if sender.callCount() != 0 {
				t.Fatalf("provider calls = %d; want 0", sender.callCount())
			}
		})
	}
}

func TestAllowedThinkingAcceptsAllLegalEffortsAndDisabledAuxiliary(t *testing.T) {
	cfg := enabledConfig()
	for _, effort := range []string{deepseek.ReasoningEffortLow, deepseek.ReasoningEffortHigh, deepseek.ReasoningEffortMax} {
		t.Run("enabled_"+effort, func(t *testing.T) {
			svc, store, sender := newServiceHarness(t, cfg, nil)
			req := testStartRequest(t, testCall(t), enabledRequestBytes(t, "deepseek-flash", effort, nil))
			store.put(req)
			d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
			if err != nil {
				t.Fatalf("Begin = %v; want acceptance for legal effort %q", err, effort)
			}
			d.Abandon()
			if sender.callCount() != 0 {
				t.Fatalf("provider calls = %d; want 0 before Run", sender.callCount())
			}
		})
	}
	t.Run("disabled auxiliary request under allow-thinking", func(t *testing.T) {
		svc, store, sender := newServiceHarness(t, cfg, nil)
		req := testStartRequest(t, testCall(t), validRequestBytes(t))
		store.put(req)
		d, err := svc.Begin(context.Background(), req)
		if err != nil {
			t.Fatalf("Begin = %v; want disabled title/summary request accepted", err)
		}
		d.Abandon()
		if sender.callCount() != 0 {
			t.Fatalf("provider calls = %d; want 0 before Run", sender.callCount())
		}
	})
}

func TestProviderServerToolsAreRejectedBeforeUpstream(t *testing.T) {
	for _, toolType := range []string{"deepseek_web_search", "deepseek_read_url"} {
		t.Run(toolType, func(t *testing.T) {
			body := rawChatRequest(`{"type":"disabled"}`, "",
				`"tools":[{"type":"`+toolType+`"}]`)
			svc, store, sender := newServiceHarness(t, testConfig(), nil)
			req := testStartRequest(t, testCall(t), body)
			store.put(req)
			if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Begin = %v; want ErrInvalidRequest", err)
			}
			if sender.callCount() != 0 {
				t.Fatalf("provider calls = %d; want 0", sender.callCount())
			}
		})
	}
	t.Run("HTTP 422 unsupported_contract with zero upstream", func(t *testing.T) {
		body := rawChatRequest(`{"type":"disabled"}`, "",
			`"tools":[{"type":"function","function":{"name":"read_file"}},{"type":"deepseek_web_search"}]`)
		svc, store, sender := newServiceHarness(t, testConfig(), nil)
		req := testStartRequest(t, testCall(t), body)
		store.put(req)
		srv := newModelChainServer(t, svc)
		defer srv.Close()
		resp := postJSON(t, srv.URL+DispatchPath, startEnvelope(t, req))
		if resp.StatusCode != http.StatusUnprocessableEntity {
			data, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			t.Fatalf("status = %d; want 422 (body %s)", resp.StatusCode, data)
		}
		if got := errorCode(t, decodeBody(t, resp)); got != codeUnsupportedContract {
			t.Fatalf("error code = %q; want %q", got, codeUnsupportedContract)
		}
		if sender.callCount() != 0 {
			t.Fatalf("provider calls = %d; want 0", sender.callCount())
		}
	})
}

func completedWithFinish(content, finish string) *deepseek.Response {
	resp := completedResponse(content, nil)
	resp.Choices[0].FinishReason = finish
	return resp
}

func TestInterruptedFinishReasonsBecomeExplicitInterruption(t *testing.T) {
	for _, reason := range []string{deepseek.FinishReasonAborted, deepseek.FinishReasonInsufficientSystemResource} {
		t.Run(reason, func(t *testing.T) {
			svc, store, sender := newServiceHarness(t, testConfig(), nil)
			req := testStartRequest(t, testCall(t), validRequestBytes(t))
			store.put(req)
			sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
				return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedWithFinish("partial", reason)}
			}
			d, err := svc.Begin(context.Background(), req)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			events := collect(t, d)
			for _, ev := range events {
				if ev.Type == EventCallCompleted {
					t.Fatalf("finish_reason %q was projected as completed", reason)
				}
			}
			terminal := lastEvent(t, events)
			if terminal.Type != EventCallInterrupted {
				t.Fatalf("terminal type = %q; want interrupted", terminal.Type)
			}
			if terminal.Reason != reason || terminal.FinishReason != reason {
				t.Fatalf("reason/finish_reason = %q/%q; want %q", terminal.Reason, terminal.FinishReason, reason)
			}
			if terminal.Code != "" || terminal.Message != "" {
				t.Fatalf("interrupted terminal fabricated error = (%q,%q)", terminal.Code, terminal.Message)
			}
			if terminal.Knowledge.Content != knowledgeInterrupted || terminal.Knowledge.Cost != knowledgeUnknown {
				t.Fatalf("terminal knowledge = %+v; want interrupted content and unknown cost", terminal.Knowledge)
			}
			wire, err := json.Marshal(terminal)
			if err != nil {
				t.Fatalf("marshal terminal: %v", err)
			}
			if strings.Contains(string(wire), `"error"`) || strings.Contains(string(wire), "decode_error") {
				t.Fatalf("interrupted terminal carries an error: %s", wire)
			}
			if !strings.Contains(string(wire), `"reason":"`+reason+`"`) ||
				!strings.Contains(string(wire), `"finish_reason":"`+reason+`"`) {
				t.Fatalf("terminal wire lacks the explicit reason: %s", wire)
			}
			stop := svc.Stop(context.Background(), req.Call)
			if stop.Result != StopAlreadyFinished || stop.Knowledge.Content != knowledgeInterrupted {
				t.Fatalf("Stop after interruption = %+v; want already_finished/interrupted", stop)
			}
		})
	}
}

func TestFailureClassificationForFinishAndProvider400(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
	}{
		{"unknown finish reason is decode_error", deepseek.ErrUnsupported, codeDecodeError},
		{"provider 400 stays provider_error", fmt.Errorf("%w: status 400", ErrProviderStatus), codeProviderError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, sender := newServiceHarness(t, testConfig(), nil)
			req := testStartRequest(t, testCall(t), validRequestBytes(t))
			store.put(req)
			sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
				return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: tc.err}
			}
			d, err := svc.Begin(context.Background(), req)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			terminal := lastEvent(t, collect(t, d))
			if terminal.Type != EventCallFailed || terminal.Code != tc.wantCode {
				t.Fatalf("terminal = (%q,%q); want failed/%q", terminal.Type, terminal.Code, tc.wantCode)
			}
			if terminal.Knowledge.Content == knowledgeEnded || terminal.Knowledge.Cost != knowledgeUnknown {
				t.Fatalf("terminal knowledge = %+v; must not report completion or settled cost", terminal.Knowledge)
			}
			if terminal.Usage != nil {
				t.Fatalf("failed terminal carried usage: %+v", terminal.Usage)
			}
		})
	}
}

func sha256HexModelchain(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func TestUnknownResponseFieldEndsAsBoundedDiagnosticFailure(t *testing.T) {
	chunk := `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","system_fingerprint":"fp_sse","future_field":"secret-value","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`
	final := `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","system_fingerprint":"fp_sse","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	body := "data: " + chunk + "\n\ndata: " + final + "\n\ndata: [DONE]\n\n"
	svc, store, _ := newHTTPServiceHarness(t, testConfig(), sseHandler(body))
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	var sawCompleted bool
	for _, ev := range events {
		if ev.Type == EventCallCompleted {
			sawCompleted = true
		}
	}
	if sawCompleted {
		t.Fatal("a response with an unknown semantic field was projected as completed")
	}
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallFailed || terminal.Code != codeUnsupportedResponseField {
		t.Fatalf("terminal = (%q,%q); want failed/%q", terminal.Type, terminal.Code, codeUnsupportedResponseField)
	}
	if terminal.Knowledge.Content == knowledgeEnded {
		t.Fatalf("terminal knowledge = %+v; unknown fields must not report ended content", terminal.Knowledge)
	}
	if len(terminal.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v; want one", terminal.Diagnostics)
	}
	diag := terminal.Diagnostics[0]
	if diag.Path != "$.future_field" || diag.Length != len(`"secret-value"`) ||
		diag.SHA256 != sha256HexModelchain(`"secret-value"`) {
		t.Fatalf("diagnostic = %+v; want path/length/digest metadata", diag)
	}
	wireBytes, err := json.Marshal(terminal)
	if err != nil {
		t.Fatalf("marshal terminal: %v", err)
	}
	wire := string(wireBytes)
	if !strings.Contains(wire, `"diagnostics":[{"path":"$.future_field"`) {
		t.Fatalf("terminal wire lacks diagnostics: %s", wire)
	}
	if strings.Contains(wire, "secret-value") {
		t.Fatalf("terminal wire echoed the raw unknown value: %s", wire)
	}
	if !strings.Contains(wire, `"message":"provider response contains fields this Router does not model"`) {
		t.Fatalf("terminal wire lacks the bounded generic message: %s", wire)
	}
}

func TestDiagnosticsAreAttachedOnNonCompletedTerminal(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	diags := []deepseek.FieldDiagnostic{{Path: "$.future_field", Length: 3, SHA256: strings.Repeat("a", 64)}}
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return &deepseek.StreamResult{
			Status: deepseek.StreamTruncated, Err: deepseek.ErrTruncated,
			Response: &deepseek.Response{Diagnostics: diags},
		}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	terminal := lastEvent(t, collect(t, d))
	if terminal.Type != EventCallInterrupted || terminal.Code != codeStreamTruncated {
		t.Fatalf("terminal = (%q,%q); want interrupted/stream_truncated", terminal.Type, terminal.Code)
	}
	if len(terminal.Diagnostics) != 1 || terminal.Diagnostics[0] != diags[0] {
		t.Fatalf("diagnostics = %+v; want them attached to the existing terminal class", terminal.Diagnostics)
	}
}

func TestCompletedWithoutUsageDoesNotZeroFill(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedResponse("ok", nil)}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	terminal := lastEvent(t, collect(t, d))
	if terminal.Type != EventCallCompleted {
		t.Fatalf("terminal = %q; want completed", terminal.Type)
	}
	if terminal.Usage != nil || terminal.Estimate != nil {
		t.Fatalf("missing usage was fabricated: usage=%+v estimate=%+v", terminal.Usage, terminal.Estimate)
	}
	if terminal.Knowledge.Cost != knowledgeUnknown {
		t.Fatalf("cost knowledge = %q; want unknown when usage is missing", terminal.Knowledge.Cost)
	}
	data, err := json.Marshal(terminal)
	if err != nil {
		t.Fatalf("marshal terminal: %v", err)
	}
	if strings.Contains(string(data), `"usage"`) || strings.Contains(string(data), "reasoning_tokens") {
		t.Fatalf("missing usage was zero-filled in wire: %s", data)
	}
}

func TestModelIdentityRequestedAndServedAreRecordedTruthfully(t *testing.T) {
	cfg := testConfig()
	cfg.Model = "deepseek-chat" // legacy configured model remains a compatible input
	svc, store, sender := newServiceHarness(t, cfg, nil)
	req := testStartRequest(t, testCall(t), requestBytes(t, func(r *deepseek.Request) { r.Model = "deepseek-chat" }))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		resp := completedResponse("ok", nil)
		resp.Model = "deepseek-flash"
		resp.SystemFingerprint = "fp_served"
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: resp}
	}
	d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	terminal := lastEvent(t, collect(t, d))
	if terminal.Type != EventCallCompleted {
		t.Fatalf("terminal = %q; want completed", terminal.Type)
	}
	if terminal.RequestedModel != "deepseek-chat" || terminal.ServedModel != "deepseek-flash" ||
		terminal.SystemFingerprint != "fp_served" {
		t.Fatalf("model identity = requested %q served %q fingerprint %q",
			terminal.RequestedModel, terminal.ServedModel, terminal.SystemFingerprint)
	}
	data, err := json.Marshal(terminal)
	if err != nil {
		t.Fatalf("marshal terminal: %v", err)
	}
	for _, want := range []string{
		`"requested_model":"deepseek-chat"`, `"served_model":"deepseek-flash"`, `"system_fingerprint":"fp_served"`,
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("terminal wire lacks %s: %s", want, data)
		}
	}
}
