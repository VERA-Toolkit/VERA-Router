// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"strings"
	"testing"
)

func responseWithUsage(usage string) string {
	return `{"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
		`"usage":` + usage + `}`
}

func marshalUsage(t *testing.T, usage *Usage) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(usage)
	if err != nil {
		t.Fatalf("marshal usage: %v", err)
	}
	var shape map[string]json.RawMessage
	if err := json.Unmarshal(data, &shape); err != nil {
		t.Fatalf("unmarshal usage shape: %v", err)
	}
	return shape
}

func int64Pointer(t *testing.T, p *int64, want int64) {
	t.Helper()
	if p == nil {
		t.Fatalf("pointer is nil; want reported %d", want)
	}
	if *p != want {
		t.Fatalf("pointer = %d; want %d", *p, want)
	}
}

func TestUsageDecodesPresenceAndExplicitZero(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120,
		"prompt_tokens_details": {"cached_tokens": 0},
		"completion_tokens_details": {"reasoning_tokens": 0},
		"prompt_cache_hit_tokens": 0, "prompt_cache_miss_tokens": 100
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	u := resp.Usage
	if u == nil {
		t.Fatal("usage object is nil; want present")
	}
	int64Pointer(t, u.PromptTokens, 100)
	int64Pointer(t, u.CompletionTokens, 20)
	int64Pointer(t, u.TotalTokens, 120)
	if u.PromptTokensDetails == nil {
		t.Fatal("prompt_tokens_details object is nil; want present")
	}
	int64Pointer(t, u.PromptTokensDetails.CachedTokens, 0)
	if u.CompletionTokensDetails == nil {
		t.Fatal("completion_tokens_details object is nil; want present")
	}
	int64Pointer(t, u.CompletionTokensDetails.ReasoningTokens, 0)
	int64Pointer(t, u.PromptCacheHitTokens, 0)
	int64Pointer(t, u.PromptCacheMissTokens, 100)

	shape := marshalUsage(t, u)
	for _, key := range []string{"prompt_tokens_details", "completion_tokens_details", "prompt_cache_hit_tokens", "prompt_cache_miss_tokens"} {
		if _, ok := shape[key]; !ok {
			t.Fatalf("marshaled usage omitted %q for reported zero: %s", key, shape)
		}
	}
	if !strings.Contains(string(shape["completion_tokens_details"]), `"reasoning_tokens":0`) ||
		!strings.Contains(string(shape["prompt_tokens_details"]), `"cached_tokens":0`) {
		t.Fatalf("explicit zero details were lost: %s / %s", shape["completion_tokens_details"], shape["prompt_tokens_details"])
	}
}

func TestUsageReasoningTokensAreBreakdownNotAdded(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120,
		"prompt_tokens_details": {"cached_tokens": 40},
		"completion_tokens_details": {"reasoning_tokens": 7},
		"prompt_cache_hit_tokens": 40, "prompt_cache_miss_tokens": 60
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	u := resp.Usage
	int64Pointer(t, u.CompletionTokens, 20)
	int64Pointer(t, u.TotalTokens, 120)
	int64Pointer(t, u.CompletionTokensDetails.ReasoningTokens, 7)
	int64Pointer(t, u.PromptTokensDetails.CachedTokens, 40)
	int64Pointer(t, u.PromptCacheHitTokens, 40)
	int64Pointer(t, u.PromptCacheMissTokens, 60)
}

func TestUsageMissingDetailsRemainUnknown(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	u := resp.Usage
	if u == nil {
		t.Fatal("usage object is nil; want the reported totals")
	}
	if u.PromptTokensDetails != nil || u.CompletionTokensDetails != nil ||
		u.PromptCacheHitTokens != nil || u.PromptCacheMissTokens != nil {
		t.Fatalf("missing details decoded as present: %+v", u)
	}
	data, err := json.Marshal(u)
	if err != nil {
		t.Fatalf("marshal usage: %v", err)
	}
	for _, key := range []string{"prompt_tokens_details", "completion_tokens_details", "reasoning_tokens", "prompt_cache_hit_tokens", "prompt_cache_miss_tokens"} {
		if strings.Contains(string(data), key) {
			t.Fatalf("missing %q was fabricated in %s", key, data)
		}
	}
}

func TestUsageEmptyObjectIsAllUnknown(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{}`)))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	u := resp.Usage
	if u == nil {
		t.Fatal("usage:{} decoded as nil; the reported empty object is still present")
	}
	if u.PromptTokens != nil || u.CompletionTokens != nil || u.TotalTokens != nil {
		t.Fatalf("usage:{} fabricated token totals: %+v", u)
	}
	if u.PromptTokensDetails != nil || u.CompletionTokensDetails != nil ||
		u.PromptCacheHitTokens != nil || u.PromptCacheMissTokens != nil {
		t.Fatalf("usage:{} fabricated breakdown fields: %+v", u)
	}
	data, err := json.Marshal(u)
	if err != nil {
		t.Fatalf("marshal usage: %v", err)
	}
	if string(data) != `{}` {
		t.Fatalf("usage:{} marshaled as %s; want {} (no zero-filled totals)", data)
	}
}

func TestUsageMissingTotalTokensKeepsReportedFields(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 10, "completion_tokens": 5
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	u := resp.Usage
	if u == nil {
		t.Fatal("usage object is nil; want present")
	}
	int64Pointer(t, u.PromptTokens, 10)
	int64Pointer(t, u.CompletionTokens, 5)
	if u.TotalTokens != nil {
		t.Fatalf("total_tokens = %d; want nil (missing, not zero)", *u.TotalTokens)
	}
	shape := marshalUsage(t, u)
	if _, ok := shape["total_tokens"]; ok {
		t.Fatalf("missing total_tokens was emitted: %s", shape["total_tokens"])
	}
	if string(shape["prompt_tokens"]) != "10" || string(shape["completion_tokens"]) != "5" {
		t.Fatalf("reported prompt/completion tokens changed: %s / %s", shape["prompt_tokens"], shape["completion_tokens"])
	}
}

func TestUsageExplicitZeroTotalsPreserved(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	u := resp.Usage
	if u == nil {
		t.Fatal("usage object is nil; want present")
	}
	int64Pointer(t, u.PromptTokens, 0)
	int64Pointer(t, u.CompletionTokens, 0)
	int64Pointer(t, u.TotalTokens, 0)
	shape := marshalUsage(t, u)
	for _, key := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		raw, ok := shape[key]
		if !ok || string(raw) != "0" {
			t.Fatalf("explicit zero %s = %s (present %v); want 0", key, raw, ok)
		}
	}
}

func TestUsageEmptyDetailsObjectKeepsFieldAbsence(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
		"prompt_tokens_details": {}, "completion_tokens_details": {}
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	u := resp.Usage
	if u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != nil {
		t.Fatalf("prompt details = %+v; want present object with absent cached_tokens", u.PromptTokensDetails)
	}
	if u.CompletionTokensDetails == nil || u.CompletionTokensDetails.ReasoningTokens != nil {
		t.Fatalf("completion details = %+v; want present object with absent reasoning_tokens", u.CompletionTokensDetails)
	}
}

func TestStreamUsageCarriesBreakdownPresence(t *testing.T) {
	body := sse(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0},"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":100}}`,
		"[DONE]",
	)
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	u := res.Response.Usage
	if u == nil {
		t.Fatal("stream usage is nil; want present")
	}
	int64Pointer(t, u.PromptTokens, 100)
	int64Pointer(t, u.CompletionTokens, 20)
	int64Pointer(t, u.TotalTokens, 120)
	if u.CompletionTokensDetails == nil {
		t.Fatal("stream usage lost completion_tokens_details")
	}
	int64Pointer(t, u.CompletionTokensDetails.ReasoningTokens, 0)
	if u.PromptTokensDetails == nil {
		t.Fatal("stream usage lost prompt_tokens_details")
	}
	int64Pointer(t, u.PromptTokensDetails.CachedTokens, 0)
	int64Pointer(t, u.PromptCacheHitTokens, 0)
	int64Pointer(t, u.PromptCacheMissTokens, 100)
}

func TestUsageVendorCompletionDetailsTolerated(t *testing.T) {
	cases := []struct {
		name       string
		details    string
		wantSafety *int64
	}{
		{name: "explicit zero", details: `{"reasoning_tokens":0,"safety_tokens":0}`, wantSafety: int64Value(0)},
		{name: "positive", details: `{"reasoning_tokens":4,"safety_tokens":7}`, wantSafety: int64Value(7)},
		{name: "unknown vendor key", details: `{"reasoning_tokens":4,"safety_tokens":0,"future_detail_tokens":9}`, wantSafety: int64Value(0)},
		{name: "unknown key without safety", details: `{"future_detail_tokens":3}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := DecodeResponse([]byte(responseWithUsage(`{
				"prompt_tokens": 100, "completion_tokens": 20, "total_tokens": 120,
				"completion_tokens_details": ` + tc.details + `
			}`)))
			if err != nil {
				t.Fatalf("DecodeResponse = %v; vendor usage detail fields must not fail decoding", err)
			}
			if len(resp.Diagnostics) != 0 {
				t.Fatalf("diagnostics = %+v; vendor usage detail fields must not be unsupported response fields", resp.Diagnostics)
			}
			u := resp.Usage
			int64Pointer(t, u.PromptTokens, 100)
			int64Pointer(t, u.CompletionTokens, 20)
			int64Pointer(t, u.TotalTokens, 120)
			if u.CompletionTokensDetails == nil {
				t.Fatal("completion_tokens_details was dropped")
			}
			if u.CompletionTokensDetails.SafetyTokens == nil {
				if tc.wantSafety != nil {
					t.Fatalf("safety_tokens = nil; want %d", *tc.wantSafety)
				}
			} else if tc.wantSafety == nil || *u.CompletionTokensDetails.SafetyTokens != *tc.wantSafety {
				t.Fatalf("safety_tokens = %d; want %v", *u.CompletionTokensDetails.SafetyTokens, tc.wantSafety)
			}
			shape := marshalUsage(t, u)
			if tc.wantSafety == nil && strings.Contains(string(shape["completion_tokens_details"]), `"safety_tokens"`) {
				t.Fatalf("absent safety_tokens was fabricated: %s", shape["completion_tokens_details"])
			}
		})
	}
}

func TestUsagePromptDetailsTolerateUnknownVendorKeys(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 10, "prompt_tokens_details": {"cached_tokens": 3, "future_cache_detail": 2}
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse = %v", err)
	}
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; prompt detail vendor keys must be tolerated", resp.Diagnostics)
	}
	int64Pointer(t, resp.Usage.PromptTokensDetails.CachedTokens, 3)
}

func TestUsageUnknownTopLevelKeyStillDiagnosed(t *testing.T) {
	resp, err := DecodeResponse([]byte(responseWithUsage(`{
		"prompt_tokens": 10,
		"completion_tokens_details": {"safety_tokens": 0, "future_detail_tokens": 1},
		"server_tool_use": {"tool_search": 1}
	}`)))
	if err != nil {
		t.Fatalf("DecodeResponse = %v", err)
	}
	if len(resp.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v; want only the top-level unknown usage key", resp.Diagnostics)
	}
	diagnosticAt(t, resp.Diagnostics, "$.usage.server_tool_use")
}

func int64Value(v int64) *int64 { return &v }

func TestStreamUsageEmptyObjectStaysEmpty(t *testing.T) {
	body := sse(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`,
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[],"usage":{}}`,
		"[DONE]",
	)
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	u := res.Response.Usage
	if u == nil {
		t.Fatal("stream usage:{} decoded as nil; want present empty object")
	}
	if u.PromptTokens != nil || u.CompletionTokens != nil || u.TotalTokens != nil {
		t.Fatalf("stream usage:{} fabricated token totals: %+v", u)
	}
}

func TestStreamWithoutUsageLeavesUsageNil(t *testing.T) {
	body := sse(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`,
		"[DONE]",
	)
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	if res.Response.Usage != nil {
		t.Fatalf("usage = %+v; want nil when the provider did not report usage", res.Response.Usage)
	}
}
