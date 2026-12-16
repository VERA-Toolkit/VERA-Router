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

func intPointer(t *testing.T, p *int, want int) {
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
	if u == nil || u.PromptTokens != 100 || u.CompletionTokens != 20 || u.TotalTokens != 120 {
		t.Fatalf("usage totals = %+v", u)
	}
	if u.PromptTokensDetails == nil {
		t.Fatal("prompt_tokens_details object is nil; want present")
	}
	intPointer(t, u.PromptTokensDetails.CachedTokens, 0)
	if u.CompletionTokensDetails == nil {
		t.Fatal("completion_tokens_details object is nil; want present")
	}
	intPointer(t, u.CompletionTokensDetails.ReasoningTokens, 0)
	intPointer(t, u.PromptCacheHitTokens, 0)
	intPointer(t, u.PromptCacheMissTokens, 100)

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
	if u.CompletionTokens != 20 || u.TotalTokens != 120 {
		t.Fatalf("totals changed by breakdown: completion=%d total=%d; want 20/120", u.CompletionTokens, u.TotalTokens)
	}
	intPointer(t, u.CompletionTokensDetails.ReasoningTokens, 7)
	intPointer(t, u.PromptTokensDetails.CachedTokens, 40)
	intPointer(t, u.PromptCacheHitTokens, 40)
	intPointer(t, u.PromptCacheMissTokens, 60)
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
	if u == nil || u.PromptTokens != 100 || u.CompletionTokens != 20 || u.TotalTokens != 120 {
		t.Fatalf("usage = %+v", u)
	}
	if u.CompletionTokensDetails == nil {
		t.Fatal("stream usage lost completion_tokens_details")
	}
	intPointer(t, u.CompletionTokensDetails.ReasoningTokens, 0)
	if u.PromptTokensDetails == nil {
		t.Fatal("stream usage lost prompt_tokens_details")
	}
	intPointer(t, u.PromptTokensDetails.CachedTokens, 0)
	intPointer(t, u.PromptCacheHitTokens, 0)
	intPointer(t, u.PromptCacheMissTokens, 100)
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
