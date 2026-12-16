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
	if got := resp.Choices[0].Message.ReasoningContent; got == nil || *got != "r" {
		t.Fatalf("reasoning_content = %v; known fields must still decode", got)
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

func TestResponseToolCallIndexIsKnownField(t *testing.T) {
	resp, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"",
			"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]},
			"finish_reason":"tool_calls"}],
		"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; non-stream tool_calls index must be a known field", resp.Diagnostics)
	}
	calls := resp.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Index == nil || *calls[0].Index != 0 {
		t.Fatalf("tool_calls = %+v", calls)
	}
}

func TestServerToolResponseFieldsAreDiagnosedNotAccepted(t *testing.T) {
	d16 := `{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash","system_fingerprint":"fp",
		"choices":[{"index":0,"message":{"role":"assistant","content":"answer","reasoning_content":"last step",
			"server_tool_calls":[{"index":0,"kind":"deep_search","reasoning_content":"step","calls":[]}]},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":13401,"completion_tokens":453,"total_tokens":13854,
			"prompt_tokens_details":{"cached_tokens":7936},"completion_tokens_details":{"reasoning_tokens":210},
			"prompt_cache_hit_tokens":7936,"prompt_cache_miss_tokens":5465,
			"server_tool_use":{"tool_search":1,"tool_fetch":1,"tool_image_search":0}}
	}`
	resp, err := DecodeResponse([]byte(d16))
	if err != nil {
		t.Fatalf("DecodeResponse(D16 shape): %v", err)
	}
	// Known fields still decode, but server-tool payloads are never accepted as
	// ordinary results: each unmodeled non-null field is diagnosed.
	if len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "answer" {
		t.Fatalf("known content did not decode: %+v", resp.Choices)
	}
	if len(resp.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v; want server_tool_calls and usage.server_tool_use", resp.Diagnostics)
	}
	serverCalls := diagnosticAt(t, resp.Diagnostics, "$.choices[0].message.server_tool_calls")
	serverUse := diagnosticAt(t, resp.Diagnostics, "$.usage.server_tool_use")
	if serverCalls.Length <= 0 || serverUse.Length <= 0 {
		t.Fatalf("diagnostics lengths = %+v / %+v", serverCalls, serverUse)
	}
	encoded, err := json.Marshal(resp.Diagnostics)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, raw := range []string{"deep_search", "tool_search", "reasoning_content"} {
		if strings.Contains(string(encoded), raw) {
			t.Fatalf("diagnostics leaked server-tool payload %q: %s", raw, encoded)
		}
	}

	d17 := `{
		"id":"c2","object":"chat.completion","created":1,"model":"deepseek-flash","system_fingerprint":"fp",
		"choices":[{"index":0,"message":{"role":"assistant","content":"answer",
			"annotations":[{"type":"url_citation","url_citation":{"url":"https://example.test/x","title":"x"}}],
			"server_tool_calls":[{"index":0,"kind":"search","calls":[]}]},"finish_reason":"stop"}],
		"usage":{"prompt_tokens":8767,"completion_tokens":95,"total_tokens":8862,
			"prompt_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":8767,
			"server_tool_use":{"tool_search":3,"tool_fetch":0,"tool_image_search":0}}
	}`
	resp17, err := DecodeResponse([]byte(d17))
	if err != nil {
		t.Fatalf("DecodeResponse(D17 shape): %v", err)
	}
	if resp17.Choices[0].Message.ReasoningContent != nil {
		t.Fatalf("D17-shaped response fabricated reasoning_content: %v", resp17.Choices[0].Message.ReasoningContent)
	}
	if len(resp17.Diagnostics) != 3 {
		t.Fatalf("diagnostics = %+v; want annotations, server_tool_calls and usage.server_tool_use", resp17.Diagnostics)
	}
	diagnosticAt(t, resp17.Diagnostics, "$.choices[0].message.annotations")
	diagnosticAt(t, resp17.Diagnostics, "$.choices[0].message.server_tool_calls")
	diagnosticAt(t, resp17.Diagnostics, "$.usage.server_tool_use")
	encoded17, err := json.Marshal(resp17.Diagnostics)
	if err != nil {
		t.Fatalf("marshal diagnostics: %v", err)
	}
	for _, raw := range []string{"url_citation", "example.test", "tool_search"} {
		if strings.Contains(string(encoded17), raw) {
			t.Fatalf("diagnostics leaked server-tool payload %q: %s", raw, encoded17)
		}
	}
}

func TestDiagnosticPathsEscapeProviderKeys(t *testing.T) {
	body, err := json.Marshal(map[string]any{
		"id": "c1", "object": "chat.completion", "created": 1, "model": "deepseek-flash",
		"choices": []any{map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": "hi"},
			"finish_reason": "stop",
		}},
		"future.bad key": 1,
		"line\nfeed":     2,
		`quote"key`:      3,
	})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	resp, err := DecodeResponse(body)
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if len(resp.Diagnostics) != 3 {
		t.Fatalf("diagnostics = %+v; want 3", resp.Diagnostics)
	}
	wantPaths := []string{
		`$["future.bad key"]`,
		`$["line\nfeed"]`,
		`$["quote\"key"]`,
	}
	for i, want := range wantPaths {
		if resp.Diagnostics[i].Path != want {
			t.Fatalf("diagnostic[%d].path = %q; want %q", i, resp.Diagnostics[i].Path, want)
		}
		if strings.ContainsAny(resp.Diagnostics[i].Path, "\n\r") {
			t.Fatalf("diagnostic path contains a raw control character: %q", resp.Diagnostics[i].Path)
		}
		if len(resp.Diagnostics[i].Path) > maxDiagnosticPathBytes {
			t.Fatalf("diagnostic path exceeds bound: %d", len(resp.Diagnostics[i].Path))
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
