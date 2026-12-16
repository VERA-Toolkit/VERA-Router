// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func diagnosticAt(t *testing.T, diags []FieldDiagnostic, path string) FieldDiagnostic {
	t.Helper()
	for _, d := range diags {
		if d.Path == path {
			return d
		}
	}
	t.Fatalf("diagnostics %+v have no path %q", diags, path)
	return FieldDiagnostic{}
}

func TestDecodeResponseReportsUnknownFieldMetadataOnly(t *testing.T) {
	resp, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi","reasoning_content":"r","future_message":"secret-raw"},"finish_reason":"stop"}],
		"future_field":{"a":1},
		"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3,"future_usage":123}
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse = %v; unknown fields must not fail decoding", err)
	}
	if got := resp.Choices[0].Message.Content; got != "hi" {
		t.Fatalf("content = %q; known fields must still decode", got)
	}
	if got := resp.Choices[0].Message.ReasoningContent; got != "r" {
		t.Fatalf("reasoning_content = %q; known fields must still decode", got)
	}
	diags := resp.Diagnostics
	if len(diags) != 3 {
		t.Fatalf("diagnostics = %+v; want 3", diags)
	}
	wantMessage := FieldDiagnostic{Path: "$.choices[0].message.future_message", Length: 12, SHA256: sha256Hex(`"secret-raw"`)}
	wantRoot := FieldDiagnostic{Path: "$.future_field", Length: 7, SHA256: sha256Hex(`{"a":1}`)}
	wantUsage := FieldDiagnostic{Path: "$.usage.future_usage", Length: 3, SHA256: sha256Hex(`123`)}
	if diags[0] != wantMessage || diags[1] != wantRoot || diags[2] != wantUsage {
		t.Fatalf("diagnostics = %+v\nwant = [%+v %+v %+v]", diags, wantMessage, wantRoot, wantUsage)
	}
	encoded, err := json.Marshal(diags)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, raw := range []string{"secret-raw", `{"a":1}`, "future_usage\":123"} {
		if strings.Contains(string(encoded), raw) {
			t.Fatalf("diagnostics leaked raw value %q: %s", raw, encoded)
		}
	}
}

func TestResponseUnknownNullFieldsAreIgnored(t *testing.T) {
	resp, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"delta":null,"message":{"role":"assistant","content":"hi","future_null":null,"tool_calls":null},"logprobs":null,"finish_reason":"stop"}],
		"usage":null,"future_null":null
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; null-valued unknown fields carry no semantics", resp.Diagnostics)
	}
}

func TestResponseWithKnownProviderFieldsHasNoDiagnostics(t *testing.T) {
	resp, err := DecodeResponse([]byte(reasoningNonStreamResponse))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; want none for known provider fields", resp.Diagnostics)
	}
}

func TestDecodeStreamReportsUnknownFieldMetadataOnly(t *testing.T) {
	body := reasoningChunk(t, map[string]any{"role": "assistant", "reasoning_content": "r", "content": "c"}, nil) +
		// Unknown root field plus unknown choice field and a non-null logprobs.
		"data: " + `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","system_fingerprint":"fp_reason","future_field":"secret-stream","choices":[{"index":0,"delta":{"content":"more"},"finish_reason":null,"logprobs":{"content":[]},"future_choice":{"x":1}}]}` + "\n\n" +
		// Same unknown root value repeated: deduplicated by path + digest.
		"data: " + `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","system_fingerprint":"fp_reason","future_field":"secret-stream","choices":[{"index":0,"delta":{},"finish_reason":null}]}` + "\n\n" +
		reasoningChunk(t, map[string]any{}, FinishReasonStop) +
		"data: [DONE]\n\n"
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	if res.Response.Choices[0].Message.Content != "cmore" {
		t.Fatalf("content = %q; known fields must still decode", res.Response.Choices[0].Message.Content)
	}
	diags := res.Response.Diagnostics
	if len(diags) != 3 {
		t.Fatalf("diagnostics = %+v; want 3 unique entries", diags)
	}
	wantChoice := FieldDiagnostic{Path: "$.choices[0].future_choice", Length: 7, SHA256: sha256Hex(`{"x":1}`)}
	wantLogprobs := FieldDiagnostic{Path: "$.choices[0].logprobs", Length: 14, SHA256: sha256Hex(`{"content":[]}`)}
	wantRoot := FieldDiagnostic{Path: "$.future_field", Length: 15, SHA256: sha256Hex(`"secret-stream"`)}
	if diags[0] != wantChoice || diags[1] != wantLogprobs || diags[2] != wantRoot {
		t.Fatalf("diagnostics = %+v\nwant = [%+v %+v %+v]", diags, wantChoice, wantLogprobs, wantRoot)
	}
	if len(res.Diagnostics) != len(diags) {
		t.Fatalf("StreamResult.Diagnostics = %d; want %d", len(res.Diagnostics), len(diags))
	}
	encoded, err := json.Marshal(diags)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	if strings.Contains(string(encoded), "secret-stream") {
		t.Fatalf("diagnostics leaked raw value: %s", encoded)
	}
}

func TestDecodeStreamUnknownNullFieldsAreIgnored(t *testing.T) {
	body := "data: " + `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"logprobs":null,"finish_reason":null}]}` + "\n\n" +
		"data: " + `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	if len(res.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; null-valued logprobs carries no semantics", res.Diagnostics)
	}
}

func TestDecodeStreamDiagnosticsAreBounded(t *testing.T) {
	fields := map[string]any{
		"id": "chatcmpl-r", "object": ObjectCompletionChunk, "created": 1700000000,
		"model": "deepseek-flash", "choices": []any{},
	}
	for i := 0; i < maxFieldDiagnostics+10; i++ {
		key := "future_" + string(rune('a'+i/10)) + string(rune('0'+i%10))
		fields[key] = i
	}
	chunk, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal chunk: %v", err)
	}
	res := DecodeStream(strings.NewReader("data: " + string(chunk) + "\n\n" +
		"data: " + `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1700000000,"model":"deepseek-flash","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
		"data: [DONE]\n\n"))
	if res.Status != StreamCompleted || res.Err != nil {
		t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
	}
	if len(res.Diagnostics) != maxFieldDiagnostics {
		t.Fatalf("diagnostics = %d; want bounded at %d", len(res.Diagnostics), maxFieldDiagnostics)
	}
	for _, d := range res.Diagnostics {
		if !strings.HasPrefix(d.Path, "$.future_") || d.Length <= 0 || len(d.SHA256) != 64 {
			t.Fatalf("diagnostic = %+v; want bounded path/length/digest metadata", d)
		}
	}
}
