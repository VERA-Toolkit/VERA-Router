// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"errors"
	"fmt"
	"io"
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
			name:     "stream read failure is provider_error",
			err:      streamRead(io.ErrUnexpectedEOF),
			wantType: EventCallFailed, wantCode: codeProviderError,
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
	if tc.wantCode == codeProviderError && terminal.Message != providerMessage(tc.err) {
		t.Fatalf("message = %q; want bounded providerMessage %q", terminal.Message, providerMessage(tc.err))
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
	if strings.Contains(marshalEvents(t, events), testSecret) {
		t.Fatal("a projected event contains the configured credential")
	}
}

func TestDispatchPartialSSEThenReadErrorIsProviderError(t *testing.T) {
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
	if terminal.Type != EventCallFailed || terminal.Code != codeProviderError {
		t.Fatalf("terminal = (%q,%q,%q); want call.failed/provider_error", terminal.Type, terminal.Code, terminal.Message)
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
