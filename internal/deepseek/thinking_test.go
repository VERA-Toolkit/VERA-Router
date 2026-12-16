// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func strPtr(s string) *string { return &s }

func indexPtr(v int) *int { return &v }

func enabledRequest(effort string) *Request {
	return &Request{
		Model:           defaultModel,
		Messages:        []Message{{Role: RoleUser, Content: "hello"}},
		Stream:          true,
		StreamOptions:   &StreamOptions{IncludeUsage: true},
		Thinking:        ThinkingEnabled(),
		ReasoningEffort: effort,
	}
}

func TestDefaultModelIsContractValue(t *testing.T) {
	if defaultModel != "deepseek-flash" {
		t.Fatalf("defaultModel = %q; want the contract value deepseek-flash", defaultModel)
	}
}

func TestEncodeRequestEnabledThinkingRoundTrip(t *testing.T) {
	for _, effort := range []string{ReasoningEffortLow, ReasoningEffortHigh, ReasoningEffortMax} {
		t.Run(effort, func(t *testing.T) {
			req := enabledRequest(effort)
			req.Messages = []Message{
				{Role: RoleUser, Content: "hello"},
				{
					Role:             RoleAssistant,
					Content:          "final answer",
					ReasoningContent: strPtr("private chain of thought"),
					ToolCalls: []ToolCall{{
						ID: "call_1", Type: ToolTypeFunction,
						Function: FunctionCall{Name: "read_file", Arguments: `{"path":"a"}`},
					}},
				},
			}
			data, err := EncodeRequest(req)
			if err != nil {
				t.Fatalf("EncodeRequest: %v", err)
			}
			var shape struct {
				Thinking        map[string]any   `json:"thinking"`
				ReasoningEffort string           `json:"reasoning_effort"`
				Messages        []map[string]any `json:"messages"`
			}
			if err := json.Unmarshal(data, &shape); err != nil {
				t.Fatalf("unmarshal encoded request: %v", err)
			}
			if shape.Thinking["type"] != ThinkingTypeEnabled || shape.ReasoningEffort != effort {
				t.Fatalf("thinking/effort = %v/%q; want enabled/%q", shape.Thinking, shape.ReasoningEffort, effort)
			}
			if len(shape.Messages) != 2 {
				t.Fatalf("messages = %d", len(shape.Messages))
			}
			assistant := shape.Messages[1]
			if assistant["reasoning_content"] != "private chain of thought" {
				t.Fatalf("assistant reasoning_content = %v; want it as a sibling field", assistant["reasoning_content"])
			}
			if assistant["content"] != "final answer" {
				t.Fatalf("assistant content = %v; reasoning must not be spliced into content", assistant["content"])
			}
			if _, ok := assistant["tool_calls"]; !ok {
				t.Fatal("assistant tool_calls were lost")
			}

			decoded, err := DecodeRequest(data)
			if err != nil {
				t.Fatalf("DecodeRequest: %v", err)
			}
			if decoded.Thinking == nil || decoded.Thinking.Type != ThinkingTypeEnabled || decoded.ReasoningEffort != effort {
				t.Fatalf("decoded thinking/effort = %+v/%q", decoded.Thinking, decoded.ReasoningEffort)
			}
			if got := decoded.Messages[1].ReasoningContent; got == nil || *got != "private chain of thought" {
				t.Fatalf("decoded reasoning_content = %v", got)
			}
		})
	}
}

func TestEncodeDisabledRequestCarriesNoEffortOrReasoning(t *testing.T) {
	req := &Request{
		Model:         defaultModel,
		Messages:      []Message{{Role: RoleUser, Content: "hello"}, {Role: RoleAssistant, Content: "ok"}},
		Stream:        true,
		StreamOptions: &StreamOptions{IncludeUsage: true},
		Thinking:      ThinkingDisabled(),
	}
	data, err := EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	if strings.Contains(string(data), "reasoning_effort") {
		t.Fatalf("disabled request carries reasoning_effort: %s", data)
	}
	if strings.Contains(string(data), "reasoning_content") {
		t.Fatalf("request fabricated reasoning_content: %s", data)
	}
}

func TestRequestRequiresExplicitThinking(t *testing.T) {
	const body = `{"model":"deepseek-flash","messages":[{"role":"user","content":"hi"}]}`
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("DecodeRequest(no thinking) = %v; want ErrInvalidRequest", err)
	}
	req := &Request{Model: defaultModel, Messages: []Message{{Role: RoleUser, Content: "hello"}}}
	if _, err := EncodeRequest(req); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("EncodeRequest(no thinking) = %v; want ErrInvalidRequest", err)
	}
}

func TestDisabledRequestRejectsAnyReasoningContentPresence(t *testing.T) {
	for _, content := range []string{`""`, `"thought"`} {
		t.Run(content, func(t *testing.T) {
			body := `{"model":"deepseek-flash","messages":[{"role":"assistant","content":"x","reasoning_content":` + content + `}],"thinking":{"type":"disabled"}}`
			if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("DecodeRequest = %v; want ErrInvalidRequest", err)
			}
		})
	}
	for _, content := range []string{"", "thought"} {
		t.Run("encode_"+content, func(t *testing.T) {
			req := &Request{
				Model: defaultModel,
				Messages: []Message{{
					Role: RoleAssistant, Content: "x", ReasoningContent: strPtr(content),
				}},
				Thinking: ThinkingDisabled(),
			}
			if _, err := EncodeRequest(req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("EncodeRequest = %v; want ErrInvalidRequest", err)
			}
		})
	}
}

func TestResponseReasoningContentPresenceDistinguishesEmptyFromAbsent(t *testing.T) {
	present, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi","reasoning_content":""},"finish_reason":"stop"}]
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse(present empty): %v", err)
	}
	rc := present.Choices[0].Message.ReasoningContent
	if rc == nil || *rc != "" {
		t.Fatalf("present empty reasoning_content = %v; want non-nil pointer to empty string", rc)
	}
	encoded, err := json.Marshal(present.Choices[0].Message)
	if err != nil {
		t.Fatalf("marshal present message: %v", err)
	}
	if !strings.Contains(string(encoded), `"reasoning_content":""`) {
		t.Fatalf("present empty reasoning_content was lost on marshal: %s", encoded)
	}
	absent, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse(absent): %v", err)
	}
	if absent.Choices[0].Message.ReasoningContent != nil {
		t.Fatalf("absent reasoning_content = %v; want nil", absent.Choices[0].Message.ReasoningContent)
	}
	encodedAbsent, err := json.Marshal(absent.Choices[0].Message)
	if err != nil {
		t.Fatalf("marshal absent message: %v", err)
	}
	if strings.Contains(string(encodedAbsent), "reasoning_content") {
		t.Fatalf("absent reasoning_content was fabricated: %s", encodedAbsent)
	}
}

func TestRequestRejectsIllegalThinkingAndEffort(t *testing.T) {
	const base = `"model":"deepseek-flash","messages":[{"role":"user","content":"hi"}]`
	cases := []struct {
		name string
		body string
		want error
	}{
		{"enabled missing effort", `{` + base + `,"thinking":{"type":"enabled"}}`, ErrInvalidRequest},
		{"enabled none", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"none"}`, ErrUnsupported},
		{"enabled medium", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"medium"}`, ErrUnsupported},
		{"enabled ultra", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"ultra"}`, ErrUnsupported},
		{"enabled minimal", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"minimal"}`, ErrUnsupported},
		{"enabled xhigh", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"xhigh"}`, ErrUnsupported},
		{"enabled upper-case alias", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"LOW"}`, ErrUnsupported},
		{"enabled padded alias", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"high "}`, ErrUnsupported},
		{"enabled unknown alias", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":"auto"}`, ErrUnsupported},
		{"disabled with effort", `{` + base + `,"thinking":{"type":"disabled"},"reasoning_effort":"low"}`, ErrInvalidRequest},
		{"effort without thinking", `{` + base + `,"reasoning_effort":"low"}`, ErrInvalidRequest},
		{"unknown thinking type", `{` + base + `,"thinking":{"type":"auto"}}`, ErrUnsupported},
		{"enabled numeric effort", `{` + base + `,"thinking":{"type":"enabled"},"reasoning_effort":1}`, ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeRequest([]byte(tc.body)); !errors.Is(err, tc.want) {
				t.Fatalf("DecodeRequest = %v; want %v", err, tc.want)
			}
		})
	}
}

func TestEncodeRequestRejectsIllegalEffectiveThinking(t *testing.T) {
	cases := []struct {
		name string
		req  *Request
		want error
	}{
		{"enabled missing effort", func() *Request {
			r := enabledRequest("")
			return r
		}(), ErrInvalidRequest},
		{"enabled medium", enabledRequest("medium"), ErrUnsupported},
		{"enabled ultra", enabledRequest("ultra"), ErrUnsupported},
		{"enabled none", enabledRequest("none"), ErrUnsupported},
		{"disabled with effort", func() *Request {
			r := enabledRequest(ReasoningEffortLow)
			r.Thinking = ThinkingDisabled()
			return r
		}(), ErrInvalidRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := EncodeRequest(tc.req); !errors.Is(err, tc.want) {
				t.Fatalf("EncodeRequest = %v; want %v", err, tc.want)
			}
		})
	}
}

func TestMessageReasoningContentOnlyOnAssistant(t *testing.T) {
	for _, role := range []string{RoleSystem, RoleUser, RoleTool} {
		t.Run(role, func(t *testing.T) {
			msg := Message{Role: role, Content: "x", ReasoningContent: strPtr("secret"), ToolCallID: "call_1"}
			if err := msg.Validate(); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Validate = %v; want ErrInvalidRequest", err)
			}
			empty := Message{Role: role, Content: "x", ReasoningContent: strPtr(""), ToolCallID: "call_1"}
			if err := empty.Validate(); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Validate(empty present) = %v; want ErrInvalidRequest", err)
			}
		})
	}
	assistant := Message{Role: RoleAssistant, Content: "x", ReasoningContent: strPtr("thought")}
	data, err := json.Marshal(assistant)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(data), `"reasoning_content":"thought"`) {
		t.Fatalf("assistant message lacks reasoning_content sibling: %s", data)
	}
	// An absent reasoning field is omitted, never fabricated as an empty string.
	noReasoning, err := json.Marshal(Message{Role: RoleAssistant, Content: "x"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(noReasoning), "reasoning_content") {
		t.Fatalf("empty reasoning_content was fabricated: %s", noReasoning)
	}
}

func TestRequestRejectsProviderServerTools(t *testing.T) {
	for _, toolType := range []string{"deepseek_web_search", "deepseek_read_url", "web_search", ""} {
		t.Run("encode/"+toolType, func(t *testing.T) {
			req := validRequest()
			req.Tools = []Tool{{Type: toolType}}
			if _, err := EncodeRequest(req); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("EncodeRequest = %v; want ErrUnsupported", err)
			}
		})
		t.Run("decode/"+toolType, func(t *testing.T) {
			body := `{"model":"deepseek-flash","messages":[{"role":"user","content":"hi"}],` +
				`"tools":[{"type":"` + toolType + `"}]}`
			if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("DecodeRequest = %v; want ErrUnsupported", err)
			}
		})
	}
	// A host function tool remains legal; a mixed list with any server tool is
	// not.
	mixed := `{"model":"deepseek-flash","messages":[{"role":"user","content":"hi"}],"tools":[` +
		`{"type":"function","function":{"name":"read_file"}},{"type":"deepseek_web_search"}]}`
	if _, err := DecodeRequest([]byte(mixed)); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("mixed tools = %v; want ErrUnsupported", err)
	}
}

func TestResponseOnlyToolCallIndexIsRejectedInRequests(t *testing.T) {
	body := `{"model":"deepseek-flash","messages":[{"role":"assistant","content":"","tool_calls":[` +
		`{"index":0,"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]}],` +
		`"thinking":{"type":"disabled"}}`
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("DecodeRequest(with response-only index) = %v; want ErrInvalidRequest", err)
	}
	req := &Request{
		Model: defaultModel,
		Messages: []Message{{
			Role: RoleAssistant,
			ToolCalls: []ToolCall{{
				ID: "call_1", Type: ToolTypeFunction, Index: indexPtr(0),
				Function: FunctionCall{Name: "read_file", Arguments: "{}"},
			}},
		}},
		Thinking: ThinkingDisabled(),
	}
	if _, err := EncodeRequest(req); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("EncodeRequest(with response-only index) = %v; want ErrInvalidRequest", err)
	}
	// The same field remains valid and preserved on response decoding.
	resp, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"",
			"tool_calls":[
				{"index":0,"id":"call_0","type":"function","function":{"name":"read_file","arguments":"{}"}},
				{"index":1,"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}
			]},"finish_reason":"tool_calls"}]
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	calls := resp.Choices[0].Message.ToolCalls
	if len(calls) != 2 || calls[0].Index == nil || *calls[0].Index != 0 ||
		calls[1].Index == nil || *calls[1].Index != 1 {
		t.Fatalf("response tool indexes = %+v; want 0 and 1", calls)
	}
}

func TestDecodeResponseReasoningContent(t *testing.T) {
	resp, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"system_fingerprint":"fp_test",
		"choices":[{"index":0,"message":{"role":"assistant","content":"answer",
			"reasoning_content":"first thought\nsecond thought",
			"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}}]},
			"finish_reason":"tool_calls"}],
		"usage":null
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	msg := resp.Choices[0].Message
	if msg.ReasoningContent == nil || *msg.ReasoningContent != "first thought\nsecond thought" {
		t.Fatalf("reasoning_content = %v", msg.ReasoningContent)
	}
	if msg.Content != "answer" {
		t.Fatalf("content = %q; reasoning must stay separate", msg.Content)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "call_1" {
		t.Fatalf("tool_calls = %+v", msg.ToolCalls)
	}
	if resp.SystemFingerprint != "fp_test" {
		t.Fatalf("system_fingerprint = %q", resp.SystemFingerprint)
	}
	if len(resp.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v; want none for known fields", resp.Diagnostics)
	}
}

func TestDecodeResponseWithoutReasoningDoesNotFabricate(t *testing.T) {
	resp, err := DecodeResponse([]byte(`{
		"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",
		"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]
	}`))
	if err != nil {
		t.Fatalf("DecodeResponse: %v", err)
	}
	if resp.Choices[0].Message.ReasoningContent != nil {
		t.Fatalf("reasoning_content = %q; want absent (nil)", *resp.Choices[0].Message.ReasoningContent)
	}
	encoded, err := json.Marshal(resp.Choices[0].Message)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}
	if strings.Contains(string(encoded), "reasoning_content") {
		t.Fatalf("decoded message fabricated reasoning_content: %s", encoded)
	}
}

func TestDecodeResponseNewFinishReasons(t *testing.T) {
	for _, reason := range []string{FinishReasonAborted, FinishReasonInsufficientSystemResource} {
		t.Run(reason, func(t *testing.T) {
			body := `{"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",` +
				`"choices":[{"index":0,"message":{"role":"assistant","content":"partial"},"finish_reason":"` + reason + `"}]}`
			resp, err := DecodeResponse([]byte(body))
			if err != nil {
				t.Fatalf("DecodeResponse: %v", err)
			}
			if resp.Choices[0].FinishReason != reason {
				t.Fatalf("finish_reason = %q; want %q", resp.Choices[0].FinishReason, reason)
			}
		})
	}
	unknown := `{"id":"c1","object":"chat.completion","created":1,"model":"deepseek-flash",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"x"},"finish_reason":"future_reason"}]}`
	if _, err := DecodeResponse([]byte(unknown)); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unknown finish_reason = %v; want ErrUnsupported", err)
	}
}

func TestDecodeStreamNewFinishReasons(t *testing.T) {
	for _, reason := range []string{FinishReasonAborted, FinishReasonInsufficientSystemResource} {
		t.Run(reason, func(t *testing.T) {
			body := sse(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash",`+
				`"choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}`,
				`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash",`+
					`"choices":[{"index":0,"delta":{},"finish_reason":"`+reason+`"}]}`, "[DONE]")
			res := DecodeStream(strings.NewReader(body))
			if res.Status != StreamCompleted || res.Err != nil {
				t.Fatalf("status=%v err=%v; want completed", res.Status, res.Err)
			}
			if res.Response.Choices[0].FinishReason != reason {
				t.Fatalf("finish_reason = %q; want %q", res.Response.Choices[0].FinishReason, reason)
			}
			if len(res.Diagnostics) != 0 {
				t.Fatalf("diagnostics = %+v; want none", res.Diagnostics)
			}
		})
	}
	body := sse(`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"deepseek-flash",`+
		`"choices":[{"index":0,"delta":{},"finish_reason":"future_reason"}]}`, "[DONE]")
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamFailed || !errors.Is(res.Err, ErrUnsupported) {
		t.Fatalf("status/err = (%v,%v); want failed/ErrUnsupported", res.Status, res.Err)
	}
}
