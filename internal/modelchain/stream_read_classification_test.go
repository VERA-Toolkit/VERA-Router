// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

type streamReadCase struct {
	name        string
	err         error
	wantType    string
	wantCode    string
	wantReason  string
	wantContent string
	wantAvail   string
}

func TestDispatchClassifiesStreamReadAndPayloadFailures(t *testing.T) {
	streamRead := func(cause error) error {
		return fmt.Errorf("%w: read stream: %w", deepseek.ErrStreamRead, cause)
	}
	cases := []streamReadCase{
		{
			name:     "stream read failure is provider_transport_error",
			err:      streamRead(io.ErrUnexpectedEOF),
			wantType: EventCallFailed, wantCode: codeProviderTransportError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "bare ErrStreamRead is provider_transport_error",
			err:      deepseek.ErrStreamRead,
			wantType: EventCallFailed, wantCode: codeProviderTransportError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "wrapped ErrProviderTransport is provider_transport_error",
			err:      fmt.Errorf("%w: dial tcp: connection refused", ErrProviderTransport),
			wantType: EventCallFailed, wantCode: codeProviderTransportError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "bare ErrProviderTransport is provider_transport_error",
			err:      ErrProviderTransport,
			wantType: EventCallFailed, wantCode: codeProviderTransportError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "stream read deadline is deadline_exceeded",
			err:      streamRead(context.DeadlineExceeded),
			wantType: EventCallFailed, wantCode: codeDeadlineExceeded,
			wantContent: knowledgeUnknown, wantAvail: availabilityUnknown,
		},
		{
			name:     "wrapped deadline is deadline_exceeded",
			err:      fmt.Errorf("provider body read: %w", context.DeadlineExceeded),
			wantType: EventCallFailed, wantCode: codeDeadlineExceeded,
			wantContent: knowledgeUnknown, wantAvail: availabilityUnknown,
		},
		{
			name:     "provider transport wrapping deadline stays deadline_exceeded",
			err:      fmt.Errorf("%w: %w", ErrProviderTransport, context.DeadlineExceeded),
			wantType: EventCallFailed, wantCode: codeDeadlineExceeded,
			wantContent: knowledgeUnknown, wantAvail: availabilityUnknown,
		},
		{
			name:     "stream read canceled is interrupted canceled",
			err:      streamRead(context.Canceled),
			wantType: EventCallInterrupted, wantCode: "canceled", wantReason: "request_canceled",
			wantContent: knowledgeInterrupted, wantAvail: availabilityUnknown,
		},
		{
			name:     "wrapped canceled is interrupted canceled",
			err:      fmt.Errorf("provider body read: %w", context.Canceled),
			wantType: EventCallInterrupted, wantCode: "canceled", wantReason: "request_canceled",
			wantContent: knowledgeInterrupted, wantAvail: availabilityUnknown,
		},
		{
			name:     "provider transport wrapping canceled stays interrupted canceled",
			err:      fmt.Errorf("%w: %w", ErrProviderTransport, context.Canceled),
			wantType: EventCallInterrupted, wantCode: "canceled", wantReason: "request_canceled",
			wantContent: knowledgeInterrupted, wantAvail: availabilityUnknown,
		},
		{
			name:     "provider status 400 stays provider_error",
			err:      fmt.Errorf("%w: status 400", ErrProviderStatus),
			wantType: EventCallFailed, wantCode: codeProviderError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "provider status 429 stays provider_error",
			err:      fmt.Errorf("%w: status 429", ErrProviderStatus),
			wantType: EventCallFailed, wantCode: codeProviderError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "provider status 500 stays provider_error",
			err:      fmt.Errorf("%w: status 500", ErrProviderStatus),
			wantType: EventCallFailed, wantCode: codeProviderError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "provider content type stays provider_error",
			err:      fmt.Errorf("%w: %q", ErrProviderContentType, "application/json"),
			wantType: EventCallFailed, wantCode: codeProviderError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "wrapped provider envelope stays provider_error",
			err:      fmt.Errorf("provider error envelope: %w", deepseek.ErrProvider),
			wantType: EventCallFailed, wantCode: codeProviderError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "malformed payload stays decode_error",
			err:      fmt.Errorf("%w: malformed SSE line", deepseek.ErrMalformed),
			wantType: EventCallFailed, wantCode: codeDecodeError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "unsupported payload stays decode_error",
			err:      fmt.Errorf("%w: unknown finish_reason", deepseek.ErrUnsupported),
			wantType: EventCallFailed, wantCode: codeDecodeError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "incomplete payload stays decode_error",
			err:      deepseek.ErrIncomplete,
			wantType: EventCallFailed, wantCode: codeDecodeError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			name:     "truncated payload stays decode_error",
			err:      deepseek.ErrTruncated,
			wantType: EventCallFailed, wantCode: codeDecodeError,
			wantContent: knowledgeUnknown, wantAvail: availabilityAvailable,
		},
		{
			// Configuration is a local failure: it keeps the existing default
			// classification and is never reported as a provider transport error.
			name:     "configuration failure is not provider_transport_error",
			err:      fmt.Errorf("%w: sender is not configured", ErrConfiguration),
			wantType: EventCallFailed, wantCode: codeInternalError,
			wantContent: knowledgeUnknown, wantAvail: availabilityUnknown,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertStreamFailureClassification(t, tc)
		})
	}
}

func assertStreamFailureClassification(t *testing.T, tc streamReadCase) {
	t.Helper()
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: tc.err}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	terminal := lastEvent(t, events)
	if terminal.Type != tc.wantType || terminal.Code != tc.wantCode || terminal.Reason != tc.wantReason {
		t.Fatalf("terminal = (%q,%q,%q); want (%q,%q,%q)",
			terminal.Type, terminal.Code, terminal.Reason, tc.wantType, tc.wantCode, tc.wantReason)
	}
	if tc.wantCode == codeProviderError || tc.wantCode == codeProviderTransportError {
		if terminal.Message != providerMessage(tc.err) {
			t.Fatalf("message = %q; want bounded providerMessage %q", terminal.Message, providerMessage(tc.err))
		}
	}
	if terminal.Type == EventCallFailed {
		if len(terminal.Message) > 515 || strings.ContainsAny(terminal.Message, "\r\n\t") {
			t.Fatalf("message = %q; want a bounded single line", terminal.Message)
		}
	}
	if terminal.Knowledge.Content != tc.wantContent || terminal.Knowledge.Cost != knowledgeUnknown {
		t.Fatalf("knowledge = %+v; want content %q and cost unknown", terminal.Knowledge, tc.wantContent)
	}
	if terminal.Usage != nil {
		t.Fatalf("failed/interrupted terminal carried usage: %+v", terminal.Usage)
	}
	stop := svc.Stop(context.Background(), req.Call)
	if stop.Result != StopAlreadyFinished || stop.Availability != tc.wantAvail {
		t.Fatalf("Stop = (%q,%q); want already_finished/%q", stop.Result, stop.Availability, tc.wantAvail)
	}
	for _, ev := range events {
		if ev.Type == EventCallCompleted {
			t.Fatal("a failed/interrupted stream was projected as completed")
		}
	}
	wire := marshalEvents(t, events)
	if strings.Contains(wire, testSecret) {
		t.Fatal("a projected event contains the configured credential")
	}
	if tc.wantCode == codeProviderTransportError && !strings.Contains(wire, `"code":"provider_transport_error"`) {
		t.Fatalf("wire = %s; want the wire-visible provider_transport_error code", wire)
	}
}

func TestProviderTransportErrorMessageIsBoundedSingleLine(t *testing.T) {
	longCause := "connection reset\nby peer\t" + strings.Repeat("x", 2048)
	err := fmt.Errorf("%w: read stream: %s", deepseek.ErrStreamRead, longCause)

	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: err}
	}
	d, beginErr := svc.Begin(context.Background(), req)
	if beginErr != nil {
		t.Fatalf("Begin: %v", beginErr)
	}
	events := collect(t, d)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallFailed || terminal.Code != codeProviderTransportError {
		t.Fatalf("terminal = (%q,%q); want call.failed/%q", terminal.Type, terminal.Code, codeProviderTransportError)
	}
	if len(terminal.Message) > 515 || strings.ContainsAny(terminal.Message, "\r\n\t") {
		t.Fatalf("message length = %d; want the unchanged bounded single-line providerMessage", len(terminal.Message))
	}
	if terminal.Message != providerMessage(err) {
		t.Fatalf("message = %q; want providerMessage %q", terminal.Message, providerMessage(err))
	}
	if strings.Contains(marshalEvents(t, events), testSecret) {
		t.Fatal("a projected event contains the configured credential")
	}
}

func TestDispatchPartialSSEThenReadErrorIsProviderTransportError(t *testing.T) {
	const partial = "data: {\"id\":\"chatcmpl-read\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"partial\"},\"finish_reason\":null}]}\n\n"
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	readErr := errors.New("connection reset by peer")
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		return deepseek.DecodeStreamWithReasoning(
			io.MultiReader(strings.NewReader(partial), iotest.ErrReader(readErr)),
			onDelta, onReasoning, onToolCall)
	}

	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallFailed || terminal.Code != codeProviderTransportError {
		t.Fatalf("terminal = (%q,%q,%q); want call.failed/provider_transport_error", terminal.Type, terminal.Code, terminal.Message)
	}
	if !strings.Contains(terminal.Message, "stream read failed") || !strings.Contains(terminal.Message, "connection reset by peer") {
		t.Fatalf("message = %q; want the bounded stream read diagnostic", terminal.Message)
	}
	var deltas []string
	for _, ev := range events {
		if ev.Type == EventCallCompleted {
			t.Fatal("a read failure was projected as completed")
		}
		if ev.Type == EventContentDelta {
			deltas = append(deltas, ev.Delta)
		}
	}
	if len(deltas) != 1 || deltas[0] != "partial" {
		t.Fatalf("content deltas = %q; want the already-observed [partial] fragment", deltas)
	}
	if terminal.Knowledge.Content == knowledgeEnded || terminal.Knowledge.Cost != knowledgeUnknown || terminal.Usage != nil {
		t.Fatalf("terminal knowledge/usage = %+v/%+v; must not claim completion or settled cost", terminal.Knowledge, terminal.Usage)
	}
	if strings.Contains(marshalEvents(t, events), testSecret) {
		t.Fatal("a projected event contains the configured credential")
	}
}

func TestDispatchOverlongSSELineRemainsDecodeError(t *testing.T) {
	const maxStreamLineBytes = 1 << 20
	body := "data: " + strings.Repeat("a", maxStreamLineBytes+1) + "\n\n"
	noopDelta := func(string) error { return nil }
	result := deepseek.DecodeStreamWithReasoning(strings.NewReader(body), noopDelta, noopDelta, func(deepseek.ToolCallDelta) error { return nil })
	if result.Status != deepseek.StreamFailed || !errors.Is(result.Err, deepseek.ErrMalformed) {
		t.Fatalf("decoder result = (%v,%v); want StreamFailed/ErrMalformed", result.Status, result.Err)
	}

	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return result
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	terminal := lastEvent(t, collect(t, d))
	if terminal.Type != EventCallFailed || terminal.Code != codeDecodeError {
		t.Fatalf("terminal = (%q,%q,%q); want call.failed/decode_error", terminal.Type, terminal.Code, terminal.Message)
	}
	if !strings.Contains(terminal.Message, "exceeds") {
		t.Fatalf("message = %q; want the line-bound diagnostic", terminal.Message)
	}
}

func TestDispatchHTTPSenderProviderStatusAndContentTypeStayProviderError(t *testing.T) {
	cases := []struct {
		name     string
		handler  http.HandlerFunc
		wantPart string
	}{
		{
			name: "HTTP 400 with provider error envelope",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, "{\"error\":{\"message\":\"invalid request\",\"type\":\"invalid_request_error\"}}")
			},
			wantPart: "status 400",
		},
		{
			name: "HTTP 429 rate limited",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, "rate limited")
			},
			wantPart: "status 429",
		},
		{
			name: "HTTP 500 server error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, "upstream failed")
			},
			wantPart: "status 500",
		},
		{
			name: "200 with non-SSE content type",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, "{\"object\":\"chat.completion\"}")
			},
			wantPart: "not an event stream",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, _ := newHTTPServiceHarness(t, testConfig(), tc.handler)
			req := testStartRequest(t, testCall(t), validRequestBytes(t))
			store.put(req)
			d, err := svc.Begin(context.Background(), req)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			events := collect(t, d)
			terminal := lastEvent(t, events)
			if terminal.Type != EventCallFailed || terminal.Code != codeProviderError {
				t.Fatalf("terminal = (%q,%q,%q); want call.failed/provider_error", terminal.Type, terminal.Code, terminal.Message)
			}
			if !strings.Contains(terminal.Message, tc.wantPart) {
				t.Fatalf("message = %q; want it to contain %q", terminal.Message, tc.wantPart)
			}
			if terminal.Knowledge.Content == knowledgeEnded || terminal.Knowledge.Cost != knowledgeUnknown || terminal.Usage != nil {
				t.Fatalf("terminal knowledge/usage = %+v/%+v; must not claim completion or settled cost", terminal.Knowledge, terminal.Usage)
			}
			assertNoCompletedAndNoSecret(t, events)
		})
	}
}

func TestUnconfiguredSenderIsNotClassifiedAsTransport(t *testing.T) {
	store := newFakeStore()
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	svc := NewService(store, fixedConfigLoader(testConfig(), nil), func(Config) Sender { return nil })
	d, err := svc.Begin(context.Background(), req)
	if d != nil || !errors.Is(err, ErrConfiguration) {
		t.Fatalf("Begin with a nil sender = (%v,%v); want nil dispatch and ErrConfiguration", d, err)
	}
}
