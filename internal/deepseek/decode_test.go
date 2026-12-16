// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"errors"
	"testing"
)

// Fixtures are self-built minimal samples; no keys, tokens, or accounts.
const nonStreamToolCalls = `{
  "id": "chatcmpl-123",
  "object": "chat.completion",
  "created": 1700000000,
  "model": "deepseek-flash",
  "choices": [{
    "index": 0,
    "message": {
      "role": "assistant",
      "content": "",
      "tool_calls": [{
        "id": "call_1",
        "type": "function",
        "function": {"name": "read_file", "arguments": "{\"path\":\"a.txt\"}"}
      }]
    },
    "finish_reason": "tool_calls"
  }],
  "usage": {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
}`

func TestDecodeResponseToolCalls(t *testing.T) {
	resp, err := DecodeResponse([]byte(nonStreamToolCalls))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if resp.ID != "chatcmpl-123" || resp.Object != ObjectCompletion {
		t.Fatalf("id/object = %q/%q", resp.ID, resp.Object)
	}
	if len(resp.Choices) != 1 {
		t.Fatalf("choices = %d", len(resp.Choices))
	}
	c := resp.Choices[0]
	if c.FinishReason != FinishReasonToolCalls {
		t.Fatalf("finish_reason = %q", c.FinishReason)
	}
	if len(c.Message.ToolCalls) != 1 {
		t.Fatalf("tool_calls = %d", len(c.Message.ToolCalls))
	}
	tc := c.Message.ToolCalls[0]
	if tc.ID != "call_1" || tc.Function.Name != "read_file" || tc.Function.Arguments != `{"path":"a.txt"}` {
		t.Fatalf("tool call = %+v", tc)
	}
	if resp.Usage == nil || resp.Usage.TotalTokens == nil || *resp.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestDecodeResponseUsageNull(t *testing.T) {
	resp, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"usage":null
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if resp.Usage != nil {
		t.Fatalf("usage = %+v, want nil", resp.Usage)
	}
}

func TestDecodeResponseError(t *testing.T) {
	_, err := DecodeResponse([]byte(`{"error":{"message":"boom","type":"invalid_request_error"}}`))
	if !errors.Is(err, ErrProvider) {
		t.Fatalf("err = %v, want ErrProvider", err)
	}
}

func TestDecodeResponseIgnoresUnknownField(t *testing.T) {
	// Forward compatibility: an unknown provider field must not fail decoding.
	if _, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
		"future_field":{"a":1}
	}`)); err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
}

func TestDecodeResponseRejectsUnknownEnum(t *testing.T) {
	_, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"bogus"}]
	}`))
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

func TestDecodeResponseRejectsUnknownRole(t *testing.T) {
	_, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"system","content":"hi"},"finish_reason":"stop"}]
	}`))
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}
