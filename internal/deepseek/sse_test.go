// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"errors"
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
        {"id":"call_a","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.txt\"}"}},
        {"id":"call_b","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"b.txt\"}"}}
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
