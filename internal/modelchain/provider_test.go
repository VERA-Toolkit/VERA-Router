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
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// chatSSE builds a complete Chat Completions SSE body: one content chunk per
// delta, a final chunk with finish_reason and usage, then [DONE].
func chatSSE(t *testing.T, deltas []string) string {
	t.Helper()
	var b strings.Builder
	for _, d := range deltas {
		chunk := map[string]any{
			"id":      "chatcmpl-test",
			"object":  "chat.completion.chunk",
			"created": 1,
			"model":   "deepseek-flash",
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         map[string]any{"content": d},
				"finish_reason": nil,
			}},
		}
		data, err := json.Marshal(chunk)
		if err != nil {
			t.Fatalf("marshal chunk: %v", err)
		}
		b.WriteString("data: ")
		b.WriteString(string(data))
		b.WriteString("\n\n")
	}
	final := map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-flash",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15},
	}
	data, err := json.Marshal(final)
	if err != nil {
		t.Fatalf("marshal final chunk: %v", err)
	}
	b.WriteString("data: ")
	b.WriteString(string(data))
	b.WriteString("\n\n")
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func TestHTTPSenderSendsOriginalBytesVerbatim(t *testing.T) {
	requestBody := requestBytes(t, nil)
	var (
		gotPath   string
		gotBody   []byte
		gotAuth   string
		gotCT     string
		gotAccept string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatSSE(t, []string{"Hel", "lo"}))
	}))
	defer srv.Close()

	sender := NewHTTPSender(Config{BaseURL: srv.URL, APIKey: testSecret, Model: "deepseek-flash"})
	var deltas []string
	result := sender.Stream(context.Background(), requestBody, func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	}, nil, nil)
	if result.Status != deepseek.StreamCompleted {
		t.Fatalf("status = %v (err %v); want completed", result.Status, result.Err)
	}
	if gotPath != "/chat/completions" {
		t.Fatalf("path = %q; want /chat/completions", gotPath)
	}
	if string(gotBody) != string(requestBody) {
		t.Fatalf("sent body = %q; want the original bytes %q", gotBody, requestBody)
	}
	if gotAuth != "Bearer "+testSecret {
		t.Fatalf("Authorization = %q; want the bearer credential", gotAuth)
	}
	if gotCT != "application/json" || gotAccept != "text/event-stream" {
		t.Fatalf("headers = (%q,%q)", gotCT, gotAccept)
	}
	if len(deltas) != 2 || deltas[0] != "Hel" || deltas[1] != "lo" {
		t.Fatalf("deltas = %v; want [Hel lo]", deltas)
	}
	if result.Response == nil || result.Response.Usage == nil || result.Response.Usage.TotalTokens == nil || *result.Response.Usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v; want the provider usage", result.Response)
	}
}

// toolCallSSE builds a provider tool-call stream: a call header chunk, two raw
// argument halve chunks, a finish_reason=tool_calls chunk and [DONE].
func toolCallSSE(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	writeChunk := func(delta map[string]any, finish any) {
		chunk := map[string]any{
			"id":      "chatcmpl-test",
			"object":  "chat.completion.chunk",
			"created": 1,
			"model":   "deepseek-flash",
			"choices": []any{map[string]any{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}},
		}
		data, err := json.Marshal(chunk)
		if err != nil {
			t.Fatalf("marshal chunk: %v", err)
		}
		b.WriteString("data: ")
		b.WriteString(string(data))
		b.WriteString("\n\n")
	}
	writeChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index":    0,
		"id":       "call_a",
		"type":     "function",
		"function": map[string]any{"name": "read_file", "arguments": ""},
	}}}, nil)
	writeChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index":    0,
		"function": map[string]any{"arguments": `{"path":"a`},
	}}}, nil)
	writeChunk(map[string]any{"tool_calls": []any{map[string]any{
		"index":    0,
		"function": map[string]any{"arguments": `.txt"}`},
	}}}, nil)
	writeChunk(map[string]any{}, "tool_calls")
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func TestHTTPSenderForwardsToolCallFragments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, toolCallSSE(t))
	}))
	defer srv.Close()

	sender := NewHTTPSender(Config{BaseURL: srv.URL, APIKey: testSecret, Model: "deepseek-flash"})
	var fragments []deepseek.ToolCallDelta
	result := sender.Stream(context.Background(), requestBytes(t, nil), nil, nil, func(fragment deepseek.ToolCallDelta) error {
		fragments = append(fragments, fragment)
		return nil
	})
	if result.Status != deepseek.StreamCompleted {
		t.Fatalf("status = %v (err %v); want completed", result.Status, result.Err)
	}
	if len(fragments) != 3 {
		t.Fatalf("fragments = %+v; want the three provider fragments", fragments)
	}
	if fragments[0].Index != 0 || fragments[0].ID != "call_a" || fragments[0].Name != "read_file" {
		t.Fatalf("first fragment = %+v", fragments[0])
	}
	if fragments[1].Arguments != `{"path":"a` || fragments[2].Arguments != `.txt"}` {
		t.Fatalf("argument fragments = %q,%q", fragments[1].Arguments, fragments[2].Arguments)
	}
	calls := result.Response.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Arguments != `{"path":"a.txt"}` {
		t.Fatalf("assembled call = %+v", calls)
	}
}

func TestHTTPSenderClassifiesProviderErrorStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "{\"error\":{\"message\":\"invalid credential\",\"type\":\"authentication\"}}")
	}))
	defer srv.Close()

	sender := NewHTTPSender(Config{BaseURL: srv.URL, APIKey: testSecret})
	result := sender.Stream(context.Background(), requestBytes(t, nil), nil, nil, nil)
	if result.Status != deepseek.StreamFailed {
		t.Fatalf("status = %v; want failed", result.Status)
	}
	if !errors.Is(result.Err, ErrProviderStatus) {
		t.Fatalf("error = %v; want ErrProviderStatus", result.Err)
	}
	if !strings.Contains(result.Err.Error(), "invalid credential") {
		t.Fatalf("error = %q; want the provider diagnostic", result.Err)
	}
	if strings.Contains(result.Err.Error(), testSecret) {
		t.Fatal("the provider error contains the configured credential")
	}
}

func TestHTTPSenderRejectsNonStreamResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{\"object\":\"chat.completion\"}")
	}))
	defer srv.Close()

	sender := NewHTTPSender(Config{BaseURL: srv.URL, APIKey: testSecret})
	result := sender.Stream(context.Background(), requestBytes(t, nil), nil, nil, nil)
	if result.Status != deepseek.StreamFailed || !errors.Is(result.Err, ErrProviderContentType) {
		t.Fatalf("result = (%v,%v); want a content-type failure", result.Status, result.Err)
	}
}

func TestHTTPSenderCancelAbortsInFlightRequest(t *testing.T) {
	firstDelta := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"first\"},\"finish_reason\":null}]}\n\n")
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *deepseek.StreamResult, 1)
	go func() {
		sender := NewHTTPSender(Config{BaseURL: srv.URL, APIKey: testSecret})
		done <- sender.Stream(ctx, requestBytes(t, nil), func(delta string) error {
			select {
			case <-firstDelta:
			default:
				close(firstDelta)
			}
			return nil
		}, nil, nil)
	}()
	select {
	case <-firstDelta:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream never delivered the first delta")
	}
	cancel()
	select {
	case result := <-done:
		if result.Status != deepseek.StreamFailed {
			t.Fatalf("status = %v; want failed after cancel", result.Status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the canceled request did not return")
	}
}

func TestHTTPSenderDoesNotFollowProviderRedirect(t *testing.T) {
	var redirectTargetCalls int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&redirectTargetCalls, 1)
		_, _ = io.WriteString(w, "should not be reached")
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/chat/completions", http.StatusFound)
	}))
	defer origin.Close()

	sender := NewHTTPSender(Config{BaseURL: origin.URL, APIKey: testSecret})
	result := sender.Stream(context.Background(), requestBytes(t, nil), nil, nil, nil)
	if result.Status != deepseek.StreamFailed || !errors.Is(result.Err, ErrProviderStatus) {
		t.Fatalf("result = (%v,%v); want a provider status failure on the redirect", result.Status, result.Err)
	}
	if got := atomic.LoadInt32(&redirectTargetCalls); got != 0 {
		t.Fatalf("redirect target calls = %d; want 0 (the credential must not follow a redirect)", got)
	}
}

func TestHTTPSenderWithoutCredentialFailsClosed(t *testing.T) {
	sender := NewHTTPSender(Config{BaseURL: "https://api.deepseek.com"})
	result := sender.Stream(context.Background(), requestBytes(t, nil), nil, nil, nil)
	if result.Status != deepseek.StreamFailed || !errors.Is(result.Err, ErrConfiguration) {
		t.Fatalf("result = (%v,%v); want a configuration failure", result.Status, result.Err)
	}
}
