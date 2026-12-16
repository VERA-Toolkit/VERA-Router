// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func reasoningSSEChunk(t *testing.T, fields map[string]any) string {
	t.Helper()
	chunk := map[string]any{
		"id":                 "chatcmpl-r",
		"object":             ObjectCompletionChunk,
		"created":            1700000000,
		"model":              "deepseek-flash",
		"system_fingerprint": "fp_reason",
	}
	for k, v := range fields {
		chunk[k] = v
	}
	data, err := json.Marshal(chunk)
	if err != nil {
		t.Fatalf("marshal chunk: %v", err)
	}
	return "data: " + string(data) + "\n\n"
}

func reasoningChunk(t *testing.T, delta map[string]any, finish any) string {
	t.Helper()
	return reasoningSSEChunk(t, map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	})
}

const reasoningNonStreamResponse = `{
  "id": "chatcmpl-r",
  "object": "chat.completion",
  "created": 1700000000,
  "model": "deepseek-flash",
  "system_fingerprint": "fp_reason",
  "choices": [{
    "index": 0,
    "message": {
      "role": "assistant",
      "content": "Let me look.",
      "reasoning_content": "First I think. Second I plan.",
      "tool_calls": [
        {"index":0,"id":"call_a","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"}}
      ]
    },
    "finish_reason": "tool_calls"
  }],
  "usage": {
    "prompt_tokens": 20,
    "completion_tokens": 7,
    "total_tokens": 27,
    "prompt_tokens_details": {"cached_tokens": 4},
    "completion_tokens_details": {"reasoning_tokens": 3},
    "prompt_cache_hit_tokens": 4,
    "prompt_cache_miss_tokens": 16
  }
}`

func reasoningStreamBody(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(reasoningChunk(t, map[string]any{"role": "assistant", "reasoning_content": "First I think. "}, nil))
	b.WriteString(reasoningChunk(t, map[string]any{"reasoning_content": "Second I plan."}, nil))
	b.WriteString(reasoningChunk(t, map[string]any{"content": "Let me "}, nil))
	b.WriteString(reasoningChunk(t, map[string]any{"content": "look."}, nil))
	b.WriteString(reasoningChunk(t, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_a", "type": "function",
		"function": map[string]any{"name": "read_file", "arguments": ""},
	}}}, nil))
	b.WriteString(reasoningChunk(t, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "function": map[string]any{"arguments": `{"path":"a`},
	}}}, nil))
	b.WriteString(reasoningChunk(t, map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "function": map[string]any{"arguments": `.txt"}`},
	}}}, nil))
	b.WriteString(reasoningChunk(t, map[string]any{}, FinishReasonToolCalls))
	b.WriteString(reasoningSSEChunk(t, map[string]any{
		"choices": []any{},
		"usage": map[string]any{
			"prompt_tokens": 20, "completion_tokens": 7, "total_tokens": 27,
			"prompt_tokens_details":     map[string]any{"cached_tokens": 4},
			"completion_tokens_details": map[string]any{"reasoning_tokens": 3},
			"prompt_cache_hit_tokens":   4, "prompt_cache_miss_tokens": 16,
		},
	}))
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func TestDecodeStreamReasoningEqualsNonStream(t *testing.T) {
	want, err := DecodeResponse([]byte(reasoningNonStreamResponse))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	var contentDeltas, reasoningDeltas []string
	var fragments []ToolCallDelta
	result := DecodeStreamWithReasoning(strings.NewReader(reasoningStreamBody(t)),
		func(delta string) error {
			contentDeltas = append(contentDeltas, delta)
			return nil
		},
		func(delta string) error {
			reasoningDeltas = append(reasoningDeltas, delta)
			return nil
		},
		func(fragment ToolCallDelta) error {
			fragments = append(fragments, fragment)
			return nil
		})
	if result.Status != StreamCompleted || result.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", result.Status, result.Err)
	}
	if !reflect.DeepEqual(result.Response, want) {
		t.Fatalf("stream response != non-stream\n got: %+v\nwant: %+v", result.Response, want)
	}
	if got := strings.Join(reasoningDeltas, ""); got != "First I think. Second I plan." {
		t.Fatalf("reasoning deltas join = %q", got)
	}
	if got := strings.Join(contentDeltas, ""); got != "Let me look." {
		t.Fatalf("content deltas join = %q", got)
	}
	for _, d := range reasoningDeltas {
		if strings.Contains(d, "Let me") || strings.Contains(d, "look.") {
			t.Fatalf("content leaked into reasoning delta %q", d)
		}
	}
	for _, d := range contentDeltas {
		if strings.Contains(d, "think") || strings.Contains(d, "plan") {
			t.Fatalf("reasoning leaked into content delta %q", d)
		}
	}
	if len(fragments) != 3 {
		t.Fatalf("tool fragments = %d; want 3", len(fragments))
	}
	msg := result.Response.Choices[0].Message
	if msg.ReasoningContent == nil || *msg.ReasoningContent != "First I think. Second I plan." || msg.Content != "Let me look." {
		t.Fatalf("assembled reasoning/content = %v / %q", msg.ReasoningContent, msg.Content)
	}
	if len(result.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; want none", result.Diagnostics)
	}
}

func TestDecodeStreamWithoutReasoningCallbackStillAccumulates(t *testing.T) {
	res := DecodeStream(strings.NewReader(reasoningStreamBody(t)))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	if got := res.Response.Choices[0].Message.ReasoningContent; got == nil || *got != "First I think. Second I plan." {
		t.Fatalf("accumulated reasoning = %v", got)
	}
}

func TestDecodeStreamReasoningAndContentInOneChunkStaySeparate(t *testing.T) {
	body := reasoningChunk(t, map[string]any{"role": "assistant", "reasoning_content": "r1", "content": "c1"}, nil) +
		reasoningChunk(t, map[string]any{"reasoning_content": "r2"}, nil) +
		reasoningChunk(t, map[string]any{"content": "c2"}, FinishReasonStop) +
		"data: [DONE]\n\n"
	var content, reasoning []string
	res := DecodeStreamWithReasoning(strings.NewReader(body),
		func(delta string) error { content = append(content, delta); return nil },
		func(delta string) error { reasoning = append(reasoning, delta); return nil },
		nil)
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	if strings.Join(reasoning, "") != "r1r2" || strings.Join(content, "") != "c1c2" {
		t.Fatalf("reasoning=%v content=%v; channels must stay separate", reasoning, content)
	}
	msg := res.Response.Choices[0].Message
	if msg.ReasoningContent == nil || *msg.ReasoningContent != "r1r2" || msg.Content != "c1c2" {
		t.Fatalf("assembled reasoning/content = %v / %q", msg.ReasoningContent, msg.Content)
	}
}

func TestDecodeStreamReasoningContentPresenceDistinguishesEmptyFromAbsent(t *testing.T) {
	presentBody := reasoningChunk(t, map[string]any{"role": "assistant", "reasoning_content": "", "content": "hi"}, nil) +
		reasoningChunk(t, map[string]any{}, FinishReasonStop) + "data: [DONE]\n\n"
	present := DecodeStream(strings.NewReader(presentBody))
	if present.Status != StreamCompleted || present.Err != nil {
		t.Fatalf("present status=%v err=%v", present.Status, present.Err)
	}
	rc := present.Response.Choices[0].Message.ReasoningContent
	if rc == nil || *rc != "" {
		t.Fatalf("stream present-empty reasoning_content = %v; want non-nil pointer to empty string", rc)
	}
	absentBody := reasoningChunk(t, map[string]any{"role": "assistant", "content": "hi"}, nil) +
		reasoningChunk(t, map[string]any{}, FinishReasonStop) + "data: [DONE]\n\n"
	absent := DecodeStream(strings.NewReader(absentBody))
	if absent.Status != StreamCompleted || absent.Err != nil {
		t.Fatalf("absent status=%v err=%v", absent.Status, absent.Err)
	}
	if absent.Response.Choices[0].Message.ReasoningContent != nil {
		t.Fatalf("stream absent reasoning_content = %v; want nil", absent.Response.Choices[0].Message.ReasoningContent)
	}
	encoded, err := json.Marshal(absent.Response.Choices[0].Message)
	if err != nil {
		t.Fatalf("marshal absent message: %v", err)
	}
	if strings.Contains(string(encoded), "reasoning_content") {
		t.Fatalf("stream fabricated reasoning_content for an absent key: %s", encoded)
	}
}

func TestDecodeStreamReasoningCallbackErrorAborts(t *testing.T) {
	body := reasoningChunk(t, map[string]any{"role": "assistant", "reasoning_content": "partial"}, nil) +
		reasoningChunk(t, map[string]any{"content": "content"}, nil) +
		reasoningChunk(t, map[string]any{}, FinishReasonStop) + "data: [DONE]\n\n"
	sinkErr := errors.New("reasoning sink failed")
	var content []string
	res := DecodeStreamWithReasoning(strings.NewReader(body),
		func(delta string) error { content = append(content, delta); return nil },
		func(delta string) error { return sinkErr },
		nil)
	if res.Status != StreamFailed || !errors.Is(res.Err, sinkErr) {
		t.Fatalf("status/err = (%v,%v); want failed with the callback error", res.Status, res.Err)
	}
	if len(content) != 0 {
		t.Fatalf("content deltas = %v; the abort must stop before later content", content)
	}
}
