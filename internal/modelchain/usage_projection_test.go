// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

func completedEventWithUsage(t *testing.T, usage *deepseek.Usage) Event {
	t.Helper()
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedResponse("ok", usage)}
	}
	d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallCompleted {
		t.Fatalf("terminal = %q; want completed", terminal.Type)
	}
	return terminal
}

func eventWireMap(t *testing.T, ev Event) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(data, &shape); err != nil {
		t.Fatalf("unmarshal event wire: %v", err)
	}
	return shape
}

func usageWireMap(t *testing.T, ev Event) map[string]json.RawMessage {
	t.Helper()
	shape := eventWireMap(t, ev)
	raw, ok := shape["usage"]
	if !ok {
		t.Fatal("completed event has no usage object")
	}
	var usage map[string]json.RawMessage
	if err := json.Unmarshal(raw, &usage); err != nil {
		t.Fatalf("unmarshal usage: %v", err)
	}
	return usage
}

func TestUsageEmptyObjectStaysUnknownNotZero(t *testing.T) {
	terminal := completedEventWithUsage(t, &deepseek.Usage{})
	if terminal.Usage == nil {
		t.Fatal("usage:{} was dropped; want the reported empty object")
	}
	if terminal.Usage.PromptTokens != nil || terminal.Usage.CompletionTokens != nil || terminal.Usage.TotalTokens != nil ||
		terminal.Usage.PromptTokensDetails != nil || terminal.Usage.CompletionTokensDetails != nil ||
		terminal.Usage.PromptCacheHitTokens != nil || terminal.Usage.PromptCacheMissTokens != nil {
		t.Fatalf("usage:{} fabricated fields: %+v", terminal.Usage)
	}
	if terminal.Estimate != nil {
		t.Fatalf("estimate = %+v; want nil when prompt/completion are missing", terminal.Estimate)
	}
	if terminal.Knowledge.Cost != knowledgeUnknown {
		t.Fatalf("cost knowledge = %q; want unknown", terminal.Knowledge.Cost)
	}
	shape := eventWireMap(t, terminal)
	if string(shape["usage"]) != "{}" {
		t.Fatalf("usage wire = %s; want {}", shape["usage"])
	}
	if _, ok := shape["local_price_estimate"]; ok {
		t.Fatalf("usage:{} produced a local price estimate: %s", shape["local_price_estimate"])
	}
}

func TestUsageMissingTotalTokensStillEstimatesReportedCounts(t *testing.T) {
	terminal := completedEventWithUsage(t, &deepseek.Usage{
		PromptTokens:     intPtr(10),
		CompletionTokens: intPtr(5),
	})
	if terminal.Estimate == nil || terminal.Estimate.TotalMicroUSD != 15 {
		t.Fatalf("estimate = %+v; want 15 micro-USD from prompt/completion", terminal.Estimate)
	}
	if terminal.Knowledge.Cost != knowledgePending {
		t.Fatalf("cost knowledge = %q; want pending", terminal.Knowledge.Cost)
	}
	usage := usageWireMap(t, terminal)
	if string(usage["prompt_tokens"]) != "10" || string(usage["completion_tokens"]) != "5" {
		t.Fatalf("reported tokens changed: %v", usage)
	}
	if _, ok := usage["total_tokens"]; ok {
		t.Fatalf("missing total_tokens was emitted: %s", usage["total_tokens"])
	}
}

func TestUsageExplicitZeroTotalsArePreserved(t *testing.T) {
	terminal := completedEventWithUsage(t, &deepseek.Usage{
		PromptTokens:     intPtr(0),
		CompletionTokens: intPtr(0),
		TotalTokens:      intPtr(0),
	})
	if terminal.Estimate == nil || terminal.Estimate.TotalMicroUSD != 0 {
		t.Fatalf("estimate = %+v; explicit zeros should yield a zero estimate, not unknown", terminal.Estimate)
	}
	if terminal.Knowledge.Cost != knowledgePending {
		t.Fatalf("cost knowledge = %q; explicit reported zero is still a reported basis (pending)", terminal.Knowledge.Cost)
	}
	usage := usageWireMap(t, terminal)
	for _, key := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if string(usage[key]) != "0" {
			t.Fatalf("explicit zero %s = %s; want 0", key, usage[key])
		}
	}
}

func TestUsageMissingBillableCountsStayUnknown(t *testing.T) {
	cases := []struct {
		name  string
		usage *deepseek.Usage
	}{
		{"only total", &deepseek.Usage{TotalTokens: intPtr(15)}},
		{"only prompt", &deepseek.Usage{PromptTokens: intPtr(10)}},
		{"only completion", &deepseek.Usage{CompletionTokens: intPtr(5)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			terminal := completedEventWithUsage(t, tc.usage)
			if terminal.Estimate != nil {
				t.Fatalf("estimate = %+v; want nil without prompt/completion", terminal.Estimate)
			}
			if terminal.Knowledge.Cost != knowledgeUnknown {
				t.Fatalf("cost knowledge = %q; want unknown", terminal.Knowledge.Cost)
			}
			shape := eventWireMap(t, terminal)
			if _, ok := shape["local_price_estimate"]; ok {
				t.Fatalf("partial usage produced an estimate: %s", shape["local_price_estimate"])
			}
		})
	}
}

func TestStreamEmptyUsageObjectStaysUnknown(t *testing.T) {
	body := modelchainChunk(t, map[string]any{"role": "assistant", "content": "hi"}, nil, nil) +
		modelchainChunk(t, map[string]any{}, deepseek.FinishReasonStop, map[string]any{}) +
		"data: [DONE]\n\n"
	svc, store, _ := newHTTPServiceHarness(t, testConfig(), sseHandler(body))
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	terminal := lastEvent(t, collect(t, d))
	if terminal.Type != EventCallCompleted {
		t.Fatalf("terminal = %q; want completed", terminal.Type)
	}
	if terminal.Usage == nil || terminal.Usage.PromptTokens != nil ||
		terminal.Usage.CompletionTokens != nil || terminal.Usage.TotalTokens != nil {
		t.Fatalf("stream usage:{} = %+v; want present empty usage with nil totals", terminal.Usage)
	}
	if terminal.Estimate != nil || terminal.Knowledge.Cost != knowledgeUnknown {
		t.Fatalf("estimate/cost = %+v/%q; want nil/unknown", terminal.Estimate, terminal.Knowledge.Cost)
	}
	shape := eventWireMap(t, terminal)
	if string(shape["usage"]) != "{}" {
		t.Fatalf("stream usage wire = %s; want {}", shape["usage"])
	}
}

func TestInterruptedProviderFinishCarriesReportedFacts(t *testing.T) {
	for _, reason := range []string{deepseek.FinishReasonAborted, deepseek.FinishReasonInsufficientSystemResource} {
		t.Run(reason, func(t *testing.T) {
			svc, store, sender := newServiceHarness(t, enabledConfig(), nil)
			req := testStartRequest(t, testCall(t), enabledRequestBytes(t, "deepseek-flash", deepseek.ReasoningEffortLow, nil))
			store.put(req)
			sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, _ deepseek.ToolCallFunc) *deepseek.StreamResult {
				_ = onReasoning("partial thought")
				_ = onDelta("partial ")
				resp := completedWithFinish("partial ", reason)
				resp.Model = "deepseek-flash"
				resp.SystemFingerprint = "fp_aborted"
				resp.Usage = fullUsage()
				resp.Choices[0].Message.ReasoningContent = strPtr("partial thought")
				return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: resp}
			}
			d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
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
			if terminal.Type != EventCallInterrupted || terminal.Reason != reason || terminal.FinishReason != reason {
				t.Fatalf("terminal = (%q,%q,%q); want interrupted/%q/%q", terminal.Type, terminal.Reason, terminal.FinishReason, reason, reason)
			}
			if terminal.Usage == nil {
				t.Fatal("interrupted terminal dropped reported usage")
			}
			if terminal.Usage.PromptTokens == nil || *terminal.Usage.PromptTokens != 10 ||
				terminal.Usage.CompletionTokens == nil || *terminal.Usage.CompletionTokens != 5 ||
				terminal.Usage.TotalTokens == nil || *terminal.Usage.TotalTokens != 15 {
				t.Fatalf("interrupted usage totals = %+v", terminal.Usage)
			}
			if terminal.Usage.CompletionTokensDetails == nil ||
				terminal.Usage.CompletionTokensDetails.ReasoningTokens == nil ||
				*terminal.Usage.CompletionTokensDetails.ReasoningTokens != 3 {
				t.Fatalf("interrupted reasoning_tokens = %+v", terminal.Usage.CompletionTokensDetails)
			}
			if terminal.Estimate == nil || terminal.Estimate.TotalMicroUSD != 15 {
				t.Fatalf("interrupted estimate = %+v; want 15 micro-USD", terminal.Estimate)
			}
			if terminal.Knowledge.Content != knowledgeInterrupted || terminal.Knowledge.Cost != knowledgePending {
				t.Fatalf("interrupted knowledge = %+v; want interrupted/pending", terminal.Knowledge)
			}
			if terminal.RequestedModel != "deepseek-flash" || terminal.ServedModel != "deepseek-flash" ||
				terminal.SystemFingerprint != "fp_aborted" {
				t.Fatalf("interrupted model identity = %q/%q/%q",
					terminal.RequestedModel, terminal.ServedModel, terminal.SystemFingerprint)
			}
			if terminal.ReasoningContent != nil {
				t.Fatalf("interrupted terminal leaked partial reasoning_content: %v", *terminal.ReasoningContent)
			}
			data, err := json.Marshal(terminal)
			if err != nil {
				t.Fatalf("marshal terminal: %v", err)
			}
			wire := string(data)
			for _, want := range []string{
				`"version":2`, `"type":"call.interrupted"`, `"reason":"` + reason + `"`,
				`"finish_reason":"` + reason + `"`, `"prompt_tokens":10`, `"reasoning_tokens":3`,
				`"requested_model":"deepseek-flash"`, `"served_model":"deepseek-flash"`,
				`"system_fingerprint":"fp_aborted"`, `"local_price_estimate":`, `"cost":"pending"`,
			} {
				if !strings.Contains(wire, want) {
					t.Fatalf("interrupted wire lacks %s: %s", want, wire)
				}
			}
			if strings.Contains(wire, `"reasoning_content"`) || strings.Contains(wire, "partial thought") {
				t.Fatalf("interrupted wire leaked partial reasoning: %s", wire)
			}
			stop := svc.Stop(context.Background(), req.Call)
			if stop.Result != StopAlreadyFinished || stop.Knowledge.Content != knowledgeInterrupted ||
				stop.Knowledge.Cost != knowledgePending {
				t.Fatalf("Stop after interrupted = %+v; want already_finished/interrupted/pending", stop)
			}
		})
	}
}

func TestInterruptedFinishMissingOrPartialUsageStaysUnknown(t *testing.T) {
	cases := []struct {
		name      string
		usage     *deepseek.Usage
		wantUsage bool
		wantRaw   string
	}{
		{"missing usage", nil, false, ""},
		{"empty usage object", &deepseek.Usage{}, true, `{}`},
		{"partial usage only total", &deepseek.Usage{TotalTokens: intPtr(15)}, true, `{"total_tokens":15}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, sender := newServiceHarness(t, enabledConfig(), nil)
			req := testStartRequest(t, testCall(t), enabledRequestBytes(t, "deepseek-flash", deepseek.ReasoningEffortLow, nil))
			store.put(req)
			sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
				resp := completedWithFinish("partial", deepseek.FinishReasonAborted)
				resp.Model = "deepseek-flash"
				resp.SystemFingerprint = "fp_partial"
				resp.Usage = tc.usage
				return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: resp}
			}
			d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			terminal := lastEvent(t, collect(t, d))
			if terminal.Type != EventCallInterrupted || terminal.Reason != deepseek.FinishReasonAborted {
				t.Fatalf("terminal = (%q,%q); want interrupted/%q", terminal.Type, terminal.Reason, deepseek.FinishReasonAborted)
			}
			if terminal.Knowledge.Content != knowledgeInterrupted {
				t.Fatalf("knowledge content = %q; want interrupted", terminal.Knowledge.Content)
			}
			if terminal.Knowledge.Cost != knowledgeUnknown {
				t.Fatalf("knowledge cost = %q; want unknown without prompt/completion basis", terminal.Knowledge.Cost)
			}
			if terminal.Estimate != nil {
				t.Fatalf("estimate = %+v; want nil", terminal.Estimate)
			}
			if (terminal.Usage != nil) != tc.wantUsage {
				t.Fatalf("usage = %+v; want present=%v", terminal.Usage, tc.wantUsage)
			}
			shape := eventWireMap(t, terminal)
			if _, ok := shape["local_price_estimate"]; ok {
				t.Fatalf("partial/missing usage produced an estimate: %s", shape["local_price_estimate"])
			}
			raw, hasUsage := shape["usage"]
			if hasUsage != tc.wantUsage {
				t.Fatalf("usage wire present = %v; want %v", hasUsage, tc.wantUsage)
			}
			if tc.wantUsage && string(raw) != tc.wantRaw {
				t.Fatalf("usage wire = %s; want %s (missing stays omitted, never zero)", raw, tc.wantRaw)
			}
			if !strings.Contains(string(shape["knowledge"]), `"cost":"unknown"`) {
				t.Fatalf("knowledge wire = %s; want cost unknown", shape["knowledge"])
			}
			if terminal.ServedModel != "deepseek-flash" || terminal.SystemFingerprint != "fp_partial" {
				t.Fatalf("observed model identity lost on interrupted: served=%q fp=%q", terminal.ServedModel, terminal.SystemFingerprint)
			}
		})
	}
}

func TestV2ReasoningContentPresenceEmptyVsAbsent(t *testing.T) {
	cases := []struct {
		name      string
		delta     map[string]any
		wantNil   bool
		wantValue string
	}{
		{"provider empty string is present", map[string]any{"role": "assistant", "reasoning_content": "", "content": "hi"}, false, ""},
		{"provider omitted key is absent", map[string]any{"role": "assistant", "content": "hi"}, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := modelchainChunk(t, tc.delta, nil, nil) +
				modelchainChunk(t, map[string]any{}, deepseek.FinishReasonStop, nil) +
				"data: [DONE]\n\n"
			svc, store, _ := newHTTPServiceHarness(t, enabledConfig(), sseHandler(body))
			req := testStartRequest(t, testCall(t), enabledRequestBytes(t, "deepseek-flash", deepseek.ReasoningEffortLow, nil))
			store.put(req)
			d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			events := collect(t, d)
			terminal := lastEvent(t, events)
			if terminal.Type != EventCallCompleted {
				t.Fatalf("terminal = %q; want completed", terminal.Type)
			}
			wire := marshalEvents(t, events)
			if tc.wantNil {
				if terminal.ReasoningContent != nil {
					t.Fatalf("absent reasoning_content = %v; want nil", *terminal.ReasoningContent)
				}
				if strings.Contains(wire, `"reasoning_content"`) {
					t.Fatalf("absent reasoning_content was fabricated on the wire: %s", wire)
				}
				return
			}
			if terminal.ReasoningContent == nil || *terminal.ReasoningContent != tc.wantValue {
				t.Fatalf("empty present reasoning_content = %v; want non-nil pointer to empty string", terminal.ReasoningContent)
			}
			if !strings.Contains(wire, `"reasoning_content":""`) {
				t.Fatalf("present empty reasoning_content was lost on the wire: %s", wire)
			}
		})
	}
}

func TestUsageVendorCompletionDetailsSettlesCompletedStream(t *testing.T) {
	cases := []struct {
		name       string
		details    map[string]any
		wantSafety *int64
	}{
		{name: "safety zero", details: map[string]any{"reasoning_tokens": 0, "safety_tokens": 0}, wantSafety: int64Value(0)},
		{name: "safety positive", details: map[string]any{"reasoning_tokens": 4, "safety_tokens": 6}, wantSafety: int64Value(6)},
		{name: "unknown vendor detail", details: map[string]any{"reasoning_tokens": 4, "safety_tokens": 0, "future_detail_tokens": 9}, wantSafety: int64Value(0)},
		{name: "unknown detail only", details: map[string]any{"future_detail_tokens": 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := modelchainChunk(t, map[string]any{"role": "assistant", "content": "ok"}, nil, nil)
			final := modelchainChunk(t, map[string]any{}, deepseek.FinishReasonStop, map[string]any{
				"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
				"completion_tokens_details": tc.details,
			})
			svc, store, _ := newHTTPServiceHarness(t, testConfig(), sseHandler(content+final+"data: [DONE]\n\n"))
			req := testStartRequest(t, testCall(t), validRequestBytes(t))
			store.put(req)
			d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			events := collect(t, d)
			terminal := lastEvent(t, events)
			if terminal.Type != EventCallCompleted {
				t.Fatalf("terminal = (%q,%q,%+v); want completed", terminal.Type, terminal.Code, terminal.Diagnostics)
			}
			if len(terminal.Diagnostics) != 0 {
				t.Fatalf("diagnostics = %+v; vendor usage details must not be unsupported", terminal.Diagnostics)
			}
			if terminal.Usage == nil || terminal.Usage.CompletionTokensDetails == nil {
				t.Fatal("completed stream lost usage completion_tokens_details")
			}
			if tc.wantSafety == nil {
				if terminal.Usage.CompletionTokensDetails.SafetyTokens != nil {
					t.Fatalf("safety_tokens = %d; want absent", *terminal.Usage.CompletionTokensDetails.SafetyTokens)
				}
			} else if terminal.Usage.CompletionTokensDetails.SafetyTokens == nil ||
				*terminal.Usage.CompletionTokensDetails.SafetyTokens != *tc.wantSafety {
				t.Fatalf("safety_tokens = %v; want %d", terminal.Usage.CompletionTokensDetails.SafetyTokens, *tc.wantSafety)
			}
			if terminal.Usage.CompletionTokens == nil || *terminal.Usage.CompletionTokens != 5 {
				t.Fatalf("completion_tokens = %v; want 5", terminal.Usage.CompletionTokens)
			}
			if terminal.Usage.TotalTokens == nil || *terminal.Usage.TotalTokens != 15 {
				t.Fatalf("total_tokens = %v; want 15", terminal.Usage.TotalTokens)
			}
			if terminal.Estimate == nil || terminal.Estimate.TotalMicroUSD != 15 {
				t.Fatalf("estimate = %+v; want settled 15 micro-USD", terminal.Estimate)
			}
			wire := marshalEvents(t, events)
			if strings.Contains(wire, "future_detail_tokens") {
				t.Fatalf("unknown vendor usage detail leaked onto the wire: %s", wire)
			}
		})
	}
}

func int64Value(v int64) *int64 { return &v }

func TestServerToolStreamFieldsFailClosedWithDiagnostics(t *testing.T) {
	chunk := modelchainChunk(t, map[string]any{
		"role":    "assistant",
		"content": "answer",
		"annotations": []any{map[string]any{
			"type": "url_citation", "url_citation": map[string]any{"url": "https://example.test/x"},
		}},
		"server_tool_calls": []any{map[string]any{
			"index": 0, "kind": "deep_search", "reasoning_content": "hidden-step",
		}},
	}, nil, nil)
	final := modelchainChunk(t, map[string]any{}, deepseek.FinishReasonStop, map[string]any{
		"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
		"server_tool_use": map[string]any{"tool_search": 1, "tool_fetch": 1, "tool_image_search": 0},
	})
	body := chunk + final + "data: [DONE]\n\n"
	svc, store, _ := newHTTPServiceHarness(t, testConfig(), sseHandler(body))
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	d, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	for _, ev := range events {
		if ev.Type == EventCallCompleted {
			t.Fatal("a response with provider server-tool fields was projected as completed")
		}
	}
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallFailed || terminal.Code != codeUnsupportedResponseField {
		t.Fatalf("terminal = (%q,%q); want failed/%q", terminal.Type, terminal.Code, codeUnsupportedResponseField)
	}
	wantPaths := []string{
		"$.choices[0].delta.annotations",
		"$.choices[0].delta.server_tool_calls",
		"$.usage.server_tool_use",
	}
	if len(terminal.Diagnostics) != len(wantPaths) {
		t.Fatalf("diagnostics = %+v; want paths %v", terminal.Diagnostics, wantPaths)
	}
	for i, want := range wantPaths {
		if terminal.Diagnostics[i].Path != want || terminal.Diagnostics[i].Length <= 0 ||
			len(terminal.Diagnostics[i].SHA256) != 64 {
			t.Fatalf("diagnostic[%d] = %+v; want path %q with length/digest", i, terminal.Diagnostics[i], want)
		}
	}
	data, err := json.Marshal(terminal)
	if err != nil {
		t.Fatalf("marshal terminal: %v", err)
	}
	wire := string(data)
	if !strings.Contains(wire, `"diagnostics":[{`) {
		t.Fatalf("terminal wire lacks structured diagnostics: %s", wire)
	}
	for _, raw := range []string{"url_citation", "example.test", "deep_search", "hidden-step", "tool_search", "tool_image_search"} {
		if strings.Contains(wire, raw) {
			t.Fatalf("terminal wire leaked server-tool payload %q: %s", raw, wire)
		}
	}
}
