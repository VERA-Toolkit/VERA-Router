// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

// Fixtures are self-built minimal samples derived from the provider's public
// documentation field descriptions; no keys, tokens, or accounts are present.

// sse renders data payloads as an SSE text body.
func sse(data ...string) string {
	var b strings.Builder
	for _, d := range data {
		b.WriteString("data: ")
		b.WriteString(d)
		b.WriteString("\n\n")
	}
	return b.String()
}

const fullResponse = `{
  "id": "chatcmpl-1",
  "object": "chat.completion",
  "created": 1700000000,
  "model": "deepseek-flash",
  "choices": [{
    "index": 0,
    "message": {
      "role": "assistant",
      "content": "Let me look.",
      "tool_calls": [
        {"index":0,"id":"call_a","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"}},
        {"index":1,"id":"call_b","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"b.txt\"}"}}
      ]
    },
    "finish_reason": "tool_calls"
  }],
  "usage": {"prompt_tokens":20,"completion_tokens":7,"total_tokens":27}
}`

const (
	chunkHead  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"Let me look.","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"read_file","arguments":""}}]},"finish_reason":null}]}`
	chunkCallB = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"read_file","arguments":""}}]},"finish_reason":null}]}`
	chunkArgA1 = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":\"a"}}]},"finish_reason":null}]}`
	chunkArgB1 = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{\"path\":\"b"}}]},"finish_reason":null}]}`
	chunkArgA2 = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":".txt\"}"}}]},"finish_reason":null}]}`
	chunkArgB2 = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":".txt\"}"}}]},"finish_reason":null}]}`
	chunkDone  = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
	chunkUsage = `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[],"usage":{"prompt_tokens":20,"completion_tokens":7,"total_tokens":27}}`
)

func TestDecodeStreamEqualsNonStream(t *testing.T) {
	want, err := DecodeResponse([]byte(fullResponse))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	body := sse(chunkHead, chunkCallB, chunkArgA1, chunkArgB1, chunkArgA2, chunkArgB2, chunkDone, chunkUsage, "[DONE]")
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v", res.Status, res.Err)
	}
	if !reflect.DeepEqual(res.Response, want) {
		t.Fatalf("assembled != non-stream\n got: %+v\nwant: %+v", res.Response, want)
	}
	calls := res.Response.Choices[0].Message.ToolCalls
	if len(calls) != 2 || calls[0].Index == nil || *calls[0].Index != 0 ||
		calls[1].Index == nil || *calls[1].Index != 1 {
		t.Fatalf("tool call indexes = %+v; want 0 and 1 (two-call stream/non-stream parity)", calls)
	}
}

func TestDecodeStreamInterleavedToolCallOrder(t *testing.T) {
	body := sse(chunkHead, chunkCallB, chunkArgA1, chunkArgB1, chunkArgA2, chunkArgB2, chunkDone, "[DONE]")
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted {
		t.Fatalf("status = %v, err=%v", res.Status, res.Err)
	}
	tc := res.Response.Choices[0].Message.ToolCalls
	if len(tc) != 2 {
		t.Fatalf("tool_calls = %d, want 2", len(tc))
	}
	if tc[0].ID != "call_a" || tc[0].Function.Arguments != `{"path":"a.txt"}` {
		t.Fatalf("call 0 = %+v", tc[0])
	}
	if tc[1].ID != "call_b" || tc[1].Function.Arguments != `{"path":"b.txt"}` {
		t.Fatalf("call 1 = %+v", tc[1])
	}
}

func TestDecodeStreamIncompleteFragmentNoCompletedCall(t *testing.T) {
	// Arguments arrive partially, then EOF without [DONE]: no completed call.
	body := sse(chunkHead, chunkCallB, chunkArgA1)
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamTruncated {
		t.Fatalf("status = %v, want truncated", res.Status)
	}
	if !errors.Is(res.Err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", res.Err)
	}
	got := res.Response.Choices[0].Message.ToolCalls[0]
	if got.Function.Arguments != `{"path":"a` {
		t.Fatalf("partial arguments = %q", got.Function.Arguments)
	}
}

func TestDecodeStreamFinishReasonWithoutDoneIsTruncated(t *testing.T) {
	// Even a complete finish_reason=tool_calls is not a completed call until
	// [DONE] arrives.
	body := sse(chunkHead, chunkDone)
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamTruncated {
		t.Fatalf("status = %v, want truncated", res.Status)
	}
	if !errors.Is(res.Err, ErrTruncated) {
		t.Fatalf("err = %v, want ErrTruncated", res.Err)
	}
}

func TestDecodeStreamUsageNull(t *testing.T) {
	body := sse(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`, "[DONE]")
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v", res.Status, res.Err)
	}
	if res.Response.Usage != nil {
		t.Fatalf("usage = %+v, want nil", res.Response.Usage)
	}
}

func TestDecodeStreamDoneWithoutFinishReason(t *testing.T) {
	body := sse(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`, "[DONE]")
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamIncomplete {
		t.Fatalf("status = %v, want incomplete", res.Status)
	}
	if !errors.Is(res.Err, ErrIncomplete) {
		t.Fatalf("err = %v, want ErrIncomplete", res.Err)
	}
}

func TestDecodeStreamExplicitError(t *testing.T) {
	res := DecodeStream(strings.NewReader(sse(`{"error":{"message":"boom","type":"invalid_request_error"}}`)))
	if res.Status != StreamFailed {
		t.Fatalf("status = %v, want failed", res.Status)
	}
	if !errors.Is(res.Err, ErrProvider) {
		t.Fatalf("err = %v, want ErrProvider", res.Err)
	}
}

func TestDecodeStreamRejectsUnknownFinishReason(t *testing.T) {
	body := sse(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{},"finish_reason":"bogus"}]}`)
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamFailed {
		t.Fatalf("status = %v, want failed", res.Status)
	}
	if !errors.Is(res.Err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", res.Err)
	}
}

func TestDecodeStreamIgnoresUnknownField(t *testing.T) {
	body := sse(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"future_field":1}`, "[DONE]")
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v", res.Status, res.Err)
	}
}

func TestDecodeStreamFragmentedInput(t *testing.T) {
	body := sse(chunkHead, chunkCallB, chunkArgA1, chunkArgB1, chunkArgA2, chunkArgB2, chunkDone, chunkUsage, "[DONE]")
	want, _ := DecodeResponse([]byte(fullResponse))
	// Feed one byte at a time to prove the decoder does not depend on chunk
	// boundaries of the underlying reader.
	res := DecodeStream(iotest.OneByteReader(strings.NewReader(body)))
	if res.Status != StreamCompleted {
		t.Fatalf("status = %v, err=%v", res.Status, res.Err)
	}
	if !reflect.DeepEqual(res.Response, want) {
		t.Fatalf("assembled != non-stream")
	}
}

// choiceChunk renders one chunk that touches choice index and finishes it.
func choiceChunk(index int, content string) string {
	return fmt.Sprintf(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":%d,"delta":{"content":%q},"finish_reason":"stop"}]}`,
		index, content)
}

// toolCallChunk renders one chunk that touches tool call index on choice 0.
func toolCallChunk(index int) string {
	return fmt.Sprintf(
		`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"tool_calls":[{"index":%d,"id":"call_%d","type":"function","function":{"name":"read_file","arguments":"{}"}}]},"finish_reason":null}]}`,
		index, index)
}

func TestDecodeStreamKeepsInRangeChoiceOrder(t *testing.T) {
	// Legal indexes assemble in index order even when chunks arrive out of
	// order; the bound must not change the shape of a normal 0..N stream.
	body := sse(choiceChunk(2, "c"), choiceChunk(0, "a"), choiceChunk(1, "b"), "[DONE]")
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v", res.Status, res.Err)
	}
	want := []string{"a", "b", "c"}
	if len(res.Response.Choices) != len(want) {
		t.Fatalf("choices = %d, want %d", len(res.Response.Choices), len(want))
	}
	for i, content := range want {
		got := res.Response.Choices[i]
		if got.Index != i || got.Message.Content != content {
			t.Fatalf("choice %d = %+v, want index=%d content=%q", i, got, i, content)
		}
	}
}

func TestDecodeStreamAcceptsLargestInRangeIndexes(t *testing.T) {
	t.Run("choice", func(t *testing.T) {
		res := DecodeStream(strings.NewReader(sse(choiceChunk(maxChoicesPerResponse-1, "ok"), "[DONE]")))
		if res.Status != StreamCompleted || res.Err != nil {
			t.Fatalf("status=%v err=%v", res.Status, res.Err)
		}
		if len(res.Response.Choices) != 1 || res.Response.Choices[0].Index != maxChoicesPerResponse-1 {
			t.Fatalf("choices = %+v", res.Response.Choices)
		}
	})
	t.Run("tool_call", func(t *testing.T) {
		done := `{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
		body := sse(toolCallChunk(maxToolCallsPerChoice-1), done, "[DONE]")
		res := DecodeStream(strings.NewReader(body))
		if res.Status != StreamCompleted || res.Err != nil {
			t.Fatalf("status=%v err=%v", res.Status, res.Err)
		}
		calls := res.Response.Choices[0].Message.ToolCalls
		if len(calls) != 1 || calls[0].ID != fmt.Sprintf("call_%d", maxToolCallsPerChoice-1) {
			t.Fatalf("tool_calls = %+v", calls)
		}
	})
}

func TestDecodeStreamRejectsOutOfRangeChoiceIndex(t *testing.T) {
	for _, idx := range []int{maxChoicesPerResponse, 1 << 30} {
		t.Run(fmt.Sprintf("index_%d", idx), func(t *testing.T) {
			res := DecodeStream(strings.NewReader(sse(choiceChunk(idx, "x"), "[DONE]")))
			if res.Status != StreamFailed {
				t.Fatalf("status = %v, want failed", res.Status)
			}
			if !errors.Is(res.Err, ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", res.Err)
			}
			errText := res.Err.Error()
			if !strings.Contains(errText, "choice index") || !strings.Contains(errText, "exceeds limit") {
				t.Fatalf("err = %q, want a readable choice index bound error", errText)
			}
		})
	}
}

func TestDecodeStreamRejectsOutOfRangeToolCallIndex(t *testing.T) {
	for _, idx := range []int{maxToolCallsPerChoice, 1 << 30} {
		t.Run(fmt.Sprintf("index_%d", idx), func(t *testing.T) {
			res := DecodeStream(strings.NewReader(sse(toolCallChunk(idx), "[DONE]")))
			if res.Status != StreamFailed {
				t.Fatalf("status = %v, want failed", res.Status)
			}
			if !errors.Is(res.Err, ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", res.Err)
			}
			errText := res.Err.Error()
			if !strings.Contains(errText, "tool call index") || !strings.Contains(errText, "exceeds limit") {
				t.Fatalf("err = %q, want a readable tool call index bound error", errText)
			}
		})
	}
}
