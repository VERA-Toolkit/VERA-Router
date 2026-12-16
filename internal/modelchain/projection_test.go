// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// legacyEventV1 mirrors the original Agent strict decoder shape: only the v1
// fields exist, and unknown fields are rejected. It proves a v1 default
// disabled Router stream is still consumable by the old strict decoder.
type legacyEventV1 struct {
	Version int    `json:"version"`
	Type    string `json:"type"`
	Call    struct {
		Namespace  string `json:"namespace"`
		Generation string `json:"generation"`
		CallID     string `json:"call_id"`
	} `json:"call"`
	Delta    string `json:"delta,omitempty"`
	ToolCall *struct {
		Index      int    `json:"index"`
		ToolCallID string `json:"tool_call_id,omitempty"`
		Name       string `json:"name,omitempty"`
		Arguments  string `json:"arguments,omitempty"`
	} `json:"tool_call,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
	Usage        *struct {
		PromptTokens        *int64 `json:"prompt_tokens"`
		CompletionTokens    *int64 `json:"completion_tokens"`
		TotalTokens         *int64 `json:"total_tokens"`
		PromptTokensDetails *struct {
			CachedTokens *int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details,omitempty"`
	} `json:"usage,omitempty"`
	Knowledge struct {
		P1       string `json:"p1"`
		Dispatch string `json:"dispatch"`
		Content  string `json:"content"`
		Cost     string `json:"cost"`
	} `json:"knowledge"`
	Reason string `json:"reason,omitempty"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
	LocalPriceEstimate *struct {
		Currency       string `json:"currency"`
		Unit           string `json:"unit"`
		InputTokens    int64  `json:"input_tokens"`
		OutputTokens   int64  `json:"output_tokens"`
		InputMicroUSD  int64  `json:"input_micro_usd"`
		OutputMicroUSD int64  `json:"output_micro_usd"`
		TotalMicroUSD  int64  `json:"total_micro_usd"`
		Basis          string `json:"basis"`
		Settled        bool   `json:"settled"`
	} `json:"local_price_estimate,omitempty"`
}

type projectionFrame struct {
	Event string
	Data  string
}

func parseProjectionFrames(t *testing.T, body string) []projectionFrame {
	t.Helper()
	var frames []projectionFrame
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var frame projectionFrame
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				frame.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				frame.Data += strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if frame.Event == "" || frame.Data == "" {
			t.Fatalf("malformed projection frame %q", block)
		}
		frames = append(frames, frame)
	}
	if len(frames) == 0 {
		t.Fatal("projection contained no SSE frames")
	}
	return frames
}

func decodeLegacyV1Frame(data string) (legacyEventV1, error) {
	dec := json.NewDecoder(strings.NewReader(data))
	dec.DisallowUnknownFields()
	var ev legacyEventV1
	if err := dec.Decode(&ev); err != nil {
		return legacyEventV1{}, err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return legacyEventV1{}, errors.New("trailing data after legacy event")
	}
	return ev, nil
}

func postDispatchWithVersion(t *testing.T, url string, body []byte, version string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("build dispatch request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if version != "" {
		req.Header.Set(ProjectionVersionHeader, version)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST dispatch: %v", err)
	}
	return resp
}

func TestV1CompletedEventWireDropsV2Fields(t *testing.T) {
	usage := fullUsage()
	event := Event{
		Type: EventCallCompleted, Call: wireFixtureCall, FinishReason: deepseek.FinishReasonStop,
		Usage: usage,
		Knowledge: Knowledge{
			P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeEnded, Cost: knowledgePending,
		},
		Estimate:          estimateUsage(usage, testConfig()),
		ReasoningContent:  strPtr("must-not-appear"),
		RequestedModel:    "deepseek-flash",
		ServedModel:       "deepseek-flash",
		SystemFingerprint: "fp_v1",
		Diagnostics:       []deepseek.FieldDiagnostic{{Path: "$.future", Length: 3, SHA256: strings.Repeat("a", 64)}},
	}
	got, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal v1 completed event: %v", err)
	}
	callJSON := `{"namespace":"wire-fixture-ns","generation":"00000000-0000-4000-8000-000000000001","call_id":"00000000-0000-4000-8000-000000000002"}`
	want := `{"version":1,"type":"call.completed","call":` + callJSON +
		`,"finish_reason":"stop","usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":4}}` +
		`,"knowledge":{"p1":"committed","dispatch":"started","content":"ended","cost":"pending"}` +
		`,"local_price_estimate":{"currency":"USD","unit":"micro-USD","input_tokens":10,"output_tokens":5,"input_micro_usd":5,"output_micro_usd":10,"total_micro_usd":15,"basis":"fixed-local-price, not a provider bill","settled":false}}`
	if string(got) != want {
		t.Fatalf("v1 completed wire = %s\nwant = %s", got, want)
	}
}

func TestHTTPProjectionNegotiationAndLegacyDecoder(t *testing.T) {
	providerBody := modelchainChunk(t, map[string]any{"role": "assistant", "reasoning_content": "injected-leak"}, nil, nil) +
		modelchainChunk(t, map[string]any{"content": "hi"}, nil, nil) +
		modelchainChunk(t, map[string]any{}, deepseek.FinishReasonStop, fullUsageJSON()) +
		"data: [DONE]\n\n"
	var providerHits int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&providerHits, 1)
		sseHandler(providerBody)(w, r)
	}))
	defer provider.Close()
	cfg := testConfig()
	cfg.BaseURL = provider.URL
	store := newFakeStore()
	svc := NewService(store, fixedConfigLoader(cfg, nil), func(Config) Sender { return NewHTTPSender(cfg) })
	router := newModelChainServer(t, svc)
	defer router.Close()

	// 1) No header: the original v1 projection, strictly decodable by the old
	// Agent decoder even though the provider returned reasoning and usage
	// breakdown fields that the v1 wire must not carry.
	req1 := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req1)
	resp1 := postDispatchWithVersion(t, router.URL+DispatchPath, startEnvelope(t, req1), "")
	if resp1.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp1.Body)
		_ = resp1.Body.Close()
		t.Fatalf("v1 dispatch status = %d (body %s)", resp1.StatusCode, data)
	}
	body1 := readWire(t, resp1)
	frames1 := parseProjectionFrames(t, body1)
	var sawCompleted bool
	for _, frame := range frames1 {
		if frame.Event == EventReasoningDelta {
			t.Fatalf("v1 projection emitted reasoning.delta: %+v", frame)
		}
		ev, err := decodeLegacyV1Frame(frame.Data)
		if err != nil {
			t.Fatalf("old strict decoder rejected v1 %s event: %v (%s)", frame.Event, err, frame.Data)
		}
		if ev.Version != 1 {
			t.Fatalf("v1 event version = %d; want 1", ev.Version)
		}
		if ev.Type == EventCallCompleted {
			sawCompleted = true
			if ev.Usage == nil || ev.Usage.PromptTokens == nil || *ev.Usage.PromptTokens != 10 ||
				ev.Usage.CompletionTokens == nil || *ev.Usage.CompletionTokens != 5 ||
				ev.Usage.TotalTokens == nil || *ev.Usage.TotalTokens != 15 {
				t.Fatalf("v1 completed usage = %+v; want 10/5/15", ev.Usage)
			}
			if ev.Usage.PromptTokensDetails == nil || ev.Usage.PromptTokensDetails.CachedTokens == nil ||
				*ev.Usage.PromptTokensDetails.CachedTokens != 4 {
				t.Fatalf("v1 cached details = %+v; want 4", ev.Usage.PromptTokensDetails)
			}
		}
	}
	if !sawCompleted {
		t.Fatal("v1 projection did not complete")
	}
	for _, absent := range []string{
		"reasoning.delta", "reasoning_content", "injected-leak", "requested_model", "served_model",
		"system_fingerprint", "completion_tokens_details", "prompt_cache_hit_tokens",
		"prompt_cache_miss_tokens", "diagnostics", `"version":2`,
	} {
		if strings.Contains(body1, absent) {
			t.Fatalf("v1 projection leaked %q: %s", absent, body1)
		}
	}

	// 2) Explicit v2 header: the new envelope with new fields; the old strict
	// decoder must not be asked to consume it.
	req2 := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req2)
	resp2 := postDispatchWithVersion(t, router.URL+DispatchPath, startEnvelope(t, req2), "2")
	if resp2.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp2.Body)
		_ = resp2.Body.Close()
		t.Fatalf("v2 dispatch status = %d (body %s)", resp2.StatusCode, data)
	}
	body2 := readWire(t, resp2)
	frames2 := parseProjectionFrames(t, body2)
	for _, frame := range frames2 {
		if frame.Event == EventReasoningDelta {
			t.Fatalf("disabled v2 projection emitted reasoning.delta: %+v", frame)
		}
		var shape map[string]any
		if err := json.Unmarshal([]byte(frame.Data), &shape); err != nil {
			t.Fatalf("decode v2 frame: %v", err)
		}
		if got, _ := shape["version"].(float64); got != 2 {
			t.Fatalf("v2 frame version = %v; want 2 (%s)", shape["version"], frame.Data)
		}
		if frame.Event == EventCallCompleted {
			if _, err := decodeLegacyV1Frame(frame.Data); err == nil {
				t.Fatalf("legacy decoder unexpectedly accepted v2 completed event: %s", frame.Data)
			}
		}
	}
	for _, want := range []string{
		`"requested_model":"deepseek-flash"`, `"served_model":"deepseek-flash"`,
		`"system_fingerprint":"fp_sse"`, `"reasoning_tokens":3`, `"prompt_cache_hit_tokens":4`,
		`"prompt_cache_miss_tokens":6`, `"cached_tokens":4`,
	} {
		if !strings.Contains(body2, want) {
			t.Fatalf("v2 projection lacks %s: %s", want, body2)
		}
	}
	if strings.Contains(body2, "injected-leak") || strings.Contains(body2, "reasoning_content") {
		t.Fatalf("disabled v2 projection leaked reasoning: %s", body2)
	}

	// 3) An unknown version is rejected before any upstream send.
	req3 := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req3)
	resp3 := postDispatchWithVersion(t, router.URL+DispatchPath, startEnvelope(t, req3), "3")
	if resp3.StatusCode != http.StatusUnprocessableEntity {
		data, _ := io.ReadAll(resp3.Body)
		_ = resp3.Body.Close()
		t.Fatalf("unknown version status = %d (body %s); want 422", resp3.StatusCode, data)
	}
	if got := errorCode(t, decodeBody(t, resp3)); got != codeUnsupportedContract {
		t.Fatalf("unknown version error code = %q; want %q", got, codeUnsupportedContract)
	}
	if got := atomic.LoadInt32(&providerHits); got != 2 {
		t.Fatalf("provider hits = %d; want 2 (unknown version must not dispatch)", got)
	}
}

func TestBeginRequiresV2ForEnabledThinking(t *testing.T) {
	svc, store, sender := newServiceHarness(t, enabledConfig(), nil)
	req := testStartRequest(t, testCall(t), enabledRequestBytes(t, "deepseek-flash", deepseek.ReasoningEffortLow, nil))
	store.put(req)
	if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Begin(enabled, v1) = %v; want ErrInvalidRequest", err)
	}
	if sender.callCount() != 0 {
		t.Fatalf("provider calls = %d; want 0", sender.callCount())
	}
}

func TestBeginPreservesUnderlyingDecodeError(t *testing.T) {
	svc, store, sender := newServiceHarness(t, enabledConfig(), nil)
	req := testStartRequest(t, testCall(t), rawChatRequest(`{"type":"enabled"}`, "medium", ""))
	store.put(req)
	_, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req)
	if !errors.Is(err, ErrInvalidRequest) || !errors.Is(err, deepseek.ErrUnsupported) {
		t.Fatalf("Begin = %v; want ErrInvalidRequest wrapping deepseek.ErrUnsupported", err)
	}
	if sender.callCount() != 0 {
		t.Fatalf("provider calls = %d; want 0", sender.callCount())
	}
}

func TestBeginRejectsDisabledAssistantReasoningContentPresence(t *testing.T) {
	for _, content := range []string{`""`, `"hidden thought"`} {
		t.Run(content, func(t *testing.T) {
			body := `{"model":"deepseek-flash","messages":[{"role":"assistant","content":"x","reasoning_content":` + content +
				`}],"stream":true,"stream_options":{"include_usage":true},"thinking":{"type":"disabled"}}`
			svc, store, sender := newServiceHarness(t, testConfig(), nil)
			req := testStartRequest(t, testCall(t), []byte(body))
			store.put(req)
			if _, err := svc.Begin(WithProjectionVersion(context.Background(), ProjectionVersionV2), req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Begin = %v; want ErrInvalidRequest for disabled reasoning_content presence", err)
			}
			if sender.callCount() != 0 {
				t.Fatalf("provider calls = %d; want 0", sender.callCount())
			}
		})
	}
}

func TestV1UnknownFieldFailsWithoutV2DiagnosticsField(t *testing.T) {
	chunk := `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","future_field":"secret-value","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"},"finish_reason":null}]}`
	final := `{"id":"chatcmpl-r","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	body := "data: " + chunk + "\n\ndata: " + final + "\n\ndata: [DONE]\n\n"
	svc, store, _ := newHTTPServiceHarness(t, testConfig(), sseHandler(body))
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	terminal := lastEvent(t, collect(t, d))
	if terminal.Type != EventCallFailed || terminal.Code != codeUnsupportedResponseField {
		t.Fatalf("terminal = (%q,%q); want failed/%q", terminal.Type, terminal.Code, codeUnsupportedResponseField)
	}
	if len(terminal.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v; want one in the internal event", terminal.Diagnostics)
	}
	data, err := json.Marshal(terminal)
	if err != nil {
		t.Fatalf("marshal terminal: %v", err)
	}
	wire := string(data)
	if !strings.Contains(wire, `"version":1`) {
		t.Fatalf("v1 terminal wire lacks version 1: %s", wire)
	}
	if strings.Contains(wire, `"diagnostics"`) || strings.Contains(wire, "secret-value") {
		t.Fatalf("v1 terminal wire carried v2 diagnostics or raw value: %s", wire)
	}
	if _, err := decodeLegacyV1Frame(wire); err != nil {
		t.Fatalf("old strict decoder rejected v1 failure payload: %v (%s)", err, wire)
	}
}
