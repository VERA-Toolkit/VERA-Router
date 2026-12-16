// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

func TestBeginRejectsBeforeAnyUpstreamSend(t *testing.T) {
	t.Run("not admitted", func(t *testing.T) {
		svc, _, sender := newServiceHarness(t, testConfig(), nil)
		req := testStartRequest(t, testCall(t), validRequestBytes(t))
		if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrNotAdmitted) {
			t.Fatalf("Begin = %v; want ErrNotAdmitted", err)
		}
		if sender.callCount() != 0 {
			t.Fatalf("provider calls = %d; want 0", sender.callCount())
		}
	})

	t.Run("content does not match the admitted bytes", func(t *testing.T) {
		svc, store, sender := newServiceHarness(t, testConfig(), nil)
		call := testCall(t)
		store.put(testStartRequest(t, call, requestBytes(t, func(r *deepseek.Request) { r.Messages[0].Content = "first" })))
		req := testStartRequest(t, call, requestBytes(t, func(r *deepseek.Request) { r.Messages[0].Content = "changed" }))
		if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrContentConflict) {
			t.Fatalf("Begin = %v; want ErrContentConflict", err)
		}
		if sender.callCount() != 0 {
			t.Fatalf("provider calls = %d; want 0", sender.callCount())
		}
	})

	t.Run("store read unavailable", func(t *testing.T) {
		svc, store, sender := newServiceHarness(t, testConfig(), nil)
		store.err = errors.New("connection lost")
		req := testStartRequest(t, testCall(t), validRequestBytes(t))
		if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrStoreUnavailable) {
			t.Fatalf("Begin = %v; want ErrStoreUnavailable", err)
		}
		if sender.callCount() != 0 {
			t.Fatalf("provider calls = %d; want 0", sender.callCount())
		}
	})

	t.Run("missing fixed local configuration", func(t *testing.T) {
		cfgErr := &ConfigError{Missing: []string{EnvAPIKey}}
		svc, store, sender := newServiceHarness(t, Config{}, cfgErr)
		req := testStartRequest(t, testCall(t), validRequestBytes(t))
		store.put(req)
		_, err := svc.Begin(context.Background(), req)
		if !errors.Is(err, ErrConfiguration) {
			t.Fatalf("Begin = %v; want ErrConfiguration", err)
		}
		if !strings.Contains(err.Error(), EnvAPIKey) || strings.Contains(err.Error(), testSecret) {
			t.Fatalf("configuration error = %q; want the variable name and no value", err.Error())
		}
		if sender.callCount() != 0 {
			t.Fatalf("provider calls = %d; want 0", sender.callCount())
		}
	})

	requestCases := []struct {
		name   string
		mutate func(*deepseek.Request)
		bytes  func(*testing.T) []byte
	}{
		{name: "model is not the configured model", mutate: func(r *deepseek.Request) { r.Model = "other-model" }},
		{name: "streaming is not enabled", mutate: func(r *deepseek.Request) { r.Stream = false }},
		{name: "stream usage is not enabled", mutate: func(r *deepseek.Request) { r.StreamOptions = nil }},
		{name: "thinking is not explicitly disabled", bytes: func(*testing.T) []byte { return rawChatRequest("", "", "") }},
		{name: "request enables thinking while trusted config keeps it disabled", mutate: func(r *deepseek.Request) {
			r.Thinking = deepseek.ThinkingEnabled()
			r.ReasoningEffort = deepseek.ReasoningEffortLow
		}},
		{name: "request is not valid JSON", bytes: func(*testing.T) []byte { return []byte("{") }},
	}
	for _, tc := range requestCases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, sender := newServiceHarness(t, testConfig(), nil)
			var reqBytes []byte
			if tc.bytes != nil {
				reqBytes = tc.bytes(t)
			} else {
				reqBytes = requestBytes(t, tc.mutate)
			}
			req := testStartRequest(t, testCall(t), reqBytes)
			store.put(req)
			if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Begin = %v; want ErrInvalidRequest", err)
			}
			if sender.callCount() != 0 {
				t.Fatalf("provider calls = %d; want 0", sender.callCount())
			}
		})
	}

	t.Run("immutable deadline already expired", func(t *testing.T) {
		svc, store, sender := newServiceHarness(t, testConfig(), nil)
		deadline := time.Now().Add(-time.Minute).UTC()
		req := testStartRequest(t, testCall(t), validRequestBytes(t))
		req.Deadline = &deadline
		store.put(req)
		if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("Begin = %v; want ErrInvalidRequest", err)
		}
		if sender.callCount() != 0 {
			t.Fatalf("provider calls = %d; want 0", sender.callCount())
		}
	})
}

func TestDispatchSendsAdmittedBytesVerbatimAndProjectsStream(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), requestBytes(t, nil))
	store.put(req)
	usage := &deepseek.Usage{PromptTokens: intPtr(10), CompletionTokens: intPtr(5), TotalTokens: intPtr(15)}
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("Hel")
		_ = onDelta("lo")
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedResponse("Hello", usage)}
	}

	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)

	wantTypes := []string{EventCallStarted, EventContentDelta, EventContentDelta, EventCallCompleted}
	gotTypes := eventTypes(events)
	if len(gotTypes) != len(wantTypes) {
		t.Fatalf("event types = %v; want %v", gotTypes, wantTypes)
	}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Fatalf("event types = %v; want %v", gotTypes, wantTypes)
		}
	}
	if events[1].Delta != "Hel" || events[2].Delta != "lo" {
		t.Fatalf("deltas = %q,%q; want Hel,lo", events[1].Delta, events[2].Delta)
	}

	terminal := lastEvent(t, events)
	if terminal.FinishReason != deepseek.FinishReasonStop {
		t.Fatalf("finish_reason = %q", terminal.FinishReason)
	}
	if terminal.Knowledge != (Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeEnded, Cost: knowledgePending}) {
		t.Fatalf("terminal knowledge = %+v", terminal.Knowledge)
	}
	if terminal.Estimate == nil || terminal.Estimate.TotalMicroUSD != 15 {
		t.Fatalf("estimate = %+v; want total 15 micro-USD (10*500000/1e6 + 5*2000000/1e6)", terminal.Estimate)
	}
	// The estimate is projected as explicitly not settled.
	if wire := marshalEvents(t, events); !strings.Contains(wire, "\"settled\":false") {
		t.Fatalf("projected events do not mark the local estimate as unsettled: %s", wire)
	}

	// The provider saw exactly the admitted original bytes, not a re-marshal.
	sender.mu.Lock()
	got := sender.requests
	sender.mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("provider requests = %d; want 1", len(got))
	}
	if string(got[0]) != string(req.Request) {
		t.Fatalf("provider bytes = %q; want the admitted bytes %q", got[0], req.Request)
	}

	// No configured value may leak into the projected events.
	if wire := marshalEvents(t, events); strings.Contains(wire, testSecret) {
		t.Fatal("a projected event contains the configured credential")
	}

	// A second dispatch for the same call never creates a second attempt.
	if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrDispatchConflict) {
		t.Fatalf("second Begin = %v; want ErrDispatchConflict", err)
	}
	if sender.callCount() != 1 {
		t.Fatalf("provider calls = %d; want 1", sender.callCount())
	}

	stop := svc.Stop(context.Background(), req.Call)
	if stop.Result != StopAlreadyFinished {
		t.Fatalf("Stop after completion = %q; want %q", stop.Result, StopAlreadyFinished)
	}
	if stop.Knowledge.Content != knowledgeEnded {
		t.Fatalf("Stop knowledge content = %q; want ended", stop.Knowledge.Content)
	}
}

func TestDispatchTruncatedStreamIsInterruptedNotCompleted(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("partial")
		return &deepseek.StreamResult{Status: deepseek.StreamTruncated, Err: deepseek.ErrTruncated}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallInterrupted {
		t.Fatalf("terminal = %q; want interrupted", terminal.Type)
	}
	if terminal.Code != codeStreamTruncated {
		t.Fatalf("terminal code = %q", terminal.Code)
	}
	if terminal.Knowledge.Content != knowledgeInterrupted || terminal.Knowledge.Cost != knowledgeUnknown {
		t.Fatalf("terminal knowledge = %+v", terminal.Knowledge)
	}
	for _, e := range events {
		if e.Type == EventCallCompleted {
			t.Fatal("a truncated stream was projected as completed")
		}
	}
}

func TestDispatchProviderFailureKeepsCostUnknown(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: ErrProviderStatus}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallFailed || terminal.Code != codeProviderError {
		t.Fatalf("terminal = (%q,%q); want (%q,%q)", terminal.Type, terminal.Code, EventCallFailed, codeProviderError)
	}
	if terminal.Knowledge.Cost != knowledgeUnknown || terminal.Knowledge.Content == knowledgeEnded {
		t.Fatalf("terminal knowledge = %+v; a failed call must not report ended content or a settled cost", terminal.Knowledge)
	}
}

func TestDispatchIncompleteStreamFails(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(context.Context, []byte, deepseek.DeltaFunc, deepseek.ReasoningDeltaFunc, deepseek.ToolCallFunc) *deepseek.StreamResult {
		return &deepseek.StreamResult{Status: deepseek.StreamIncomplete, Err: deepseek.ErrIncomplete}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	terminal := lastEvent(t, collect(t, d))
	if terminal.Type != EventCallFailed || terminal.Code != codeStreamIncomplete {
		t.Fatalf("terminal = (%q,%q); want (%q,%q)", terminal.Type, terminal.Code, EventCallFailed, codeStreamIncomplete)
	}
}

func TestStopCancelsInFlightUpstream(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)

	started := make(chan struct{})
	canceled := make(chan struct{})
	sender.action = func(ctx context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("first")
		close(started)
		<-ctx.Done()
		close(canceled)
		return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: ctx.Err()}
	}

	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	done := make(chan []Event, 1)
	go func() { done <- collect(t, d) }()
	<-started

	stop := svc.Stop(context.Background(), req.Call)
	if stop.Result != StopRequested {
		t.Fatalf("Stop = %q; want stop_requested", stop.Result)
	}
	if stop.Knowledge.Content != knowledgeOpen {
		t.Fatalf("stop_requested knowledge content = %q; want open (not stopped yet)", stop.Knowledge.Content)
	}
	<-canceled
	events := <-done
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallInterrupted || terminal.Reason != "stop_requested" {
		t.Fatalf("terminal = (%q,%q); want interrupted/stop_requested", terminal.Type, terminal.Reason)
	}
	if terminal.Knowledge.Cost != knowledgeUnknown || terminal.Knowledge.Content != knowledgeInterrupted {
		t.Fatalf("terminal knowledge = %+v; a stop must not settle cost or claim completion", terminal.Knowledge)
	}

	repeat := svc.Stop(context.Background(), req.Call)
	if repeat.Result != StopAlreadyFinished || repeat.Knowledge.Content != knowledgeInterrupted {
		t.Fatalf("second Stop = %+v; want already_finished with interrupted content", repeat)
	}
}

func TestConcurrentSecondDispatchIsRejectedWithoutSecondUpstreamCall(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)

	firstStarted := make(chan struct{})
	release := make(chan struct{})
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("first")
		close(firstStarted)
		<-release
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedResponse("done", nil)}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = collect(t, d)
	}()
	<-firstStarted

	if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrDispatchConflict) {
		t.Fatalf("concurrent Begin = %v; want ErrDispatchConflict", err)
	}
	if sender.callCount() != 1 {
		t.Fatalf("provider calls = %d; want 1", sender.callCount())
	}
	close(release)
	<-done
}

func TestStopUnknownCallDoesNotClaimAnything(t *testing.T) {
	svc, _, sender := newServiceHarness(t, testConfig(), nil)
	stop := svc.Stop(context.Background(), testCall(t))
	if stop.Result != StopUnknown {
		t.Fatalf("Stop = %q; want unknown", stop.Result)
	}
	if stop.Knowledge != knowledgeAllUnknown() {
		t.Fatalf("knowledge = %+v; want four-axis unknown", stop.Knowledge)
	}
	if sender.callCount() != 0 {
		t.Fatalf("provider calls = %d; want 0", sender.callCount())
	}
}

func TestAbandonReleasesTheSlotWithoutSending(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	first, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	first.Abandon()
	if sender.callCount() != 0 {
		t.Fatalf("provider calls after Abandon = %d; want 0", sender.callCount())
	}
	second, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin after Abandon = %v; want a released slot", err)
	}
	second.Abandon()
}

func TestServiceWithoutStoreOrConfigFailsClosed(t *testing.T) {
	svc := NewService(nil, nil, nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	if _, err := svc.Begin(context.Background(), req); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("Begin without store = %v; want ErrStoreUnavailable", err)
	}

	store := newFakeStore()
	store.put(req)
	unconfigured := NewService(store, nil, nil)
	if _, err := unconfigured.Begin(context.Background(), req); !errors.Is(err, ErrConfiguration) {
		t.Fatalf("Begin without configuration = %v; want ErrConfiguration", err)
	}
}

func TestConcurrentStopAndCompletionDoesNotRewriteHistory(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)

	// The provider completes immediately; a Stop racing with the completion
	// either wins before the provider result (interrupted) or loses to a
	// completed stream. Either way it must never report a completed call as
	// stopped.
	var wg sync.WaitGroup
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onDelta("done")
		return &deepseek.StreamResult{Status: deepseek.StreamCompleted, Response: completedResponse("done", nil)}
	}
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	wg.Add(2)
	var stopResult StopResult
	go func() {
		defer wg.Done()
		stopResult = svc.Stop(context.Background(), req.Call)
	}()
	go func() {
		defer wg.Done()
		_ = collect(t, d)
	}()
	wg.Wait()

	switch stopResult.Result {
	case StopRequested, StopAlreadyFinished:
	default:
		t.Fatalf("Stop = %q; want stop_requested or already_finished", stopResult.Result)
	}
	if stopResult.Result == StopAlreadyFinished && stopResult.Knowledge.Content == knowledgeInterrupted {
		t.Fatal("a completed call was reported with interrupted content")
	}
}

// TestDispatchProjectsToolCallFragmentsWithoutExecuting covers AC1 at the
// model-chain seam: interleaved provider tool-call fragments are projected as
// VERA-owned events with index/tool_call_id/name/arguments, while the Router
// neither assembles a completed call nor executes anything.
func TestDispatchProjectsToolCallFragmentsWithoutExecuting(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(_ context.Context, _ []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		if err := onDelta("Let me look."); err != nil {
			return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: err}
		}
		// Interleaved indices and argument halves, exactly as the provider sends
		// them; the Router must keep the fragments raw.
		fragments := []deepseek.ToolCallDelta{
			{Index: 0, ID: "call_a", Type: deepseek.ToolTypeFunction, Name: "read_file"},
			{Index: 1, ID: "call_b", Type: deepseek.ToolTypeFunction, Name: "read_file"},
			{Index: 0, Arguments: `{"path":"a`},
			{Index: 1, Arguments: `{"path":"b`},
			{Index: 0, Arguments: `.txt"}`},
			{Index: 1, Arguments: `.txt"}`},
		}
		for _, fragment := range fragments {
			if err := onToolCall(fragment); err != nil {
				return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: err}
			}
		}
		return &deepseek.StreamResult{
			Status: deepseek.StreamCompleted,
			Response: completedToolCallResponse("Let me look.",
				deepseek.ToolCall{ID: "call_a", Type: deepseek.ToolTypeFunction, Function: deepseek.FunctionCall{Name: "read_file", Arguments: `{"path":"a.txt"}`}},
				deepseek.ToolCall{ID: "call_b", Type: deepseek.ToolTypeFunction, Function: deepseek.FunctionCall{Name: "read_file", Arguments: `{"path":"b.txt"}`}},
			),
		}
	}

	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)

	wantTypes := []string{
		EventCallStarted, EventContentDelta,
		EventToolCallDelta, EventToolCallDelta, EventToolCallDelta,
		EventToolCallDelta, EventToolCallDelta, EventToolCallDelta,
		EventCallCompleted,
	}
	gotTypes := eventTypes(events)
	if len(gotTypes) != len(wantTypes) {
		t.Fatalf("event types = %v; want %v", gotTypes, wantTypes)
	}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Fatalf("event types = %v; want %v", gotTypes, wantTypes)
		}
	}

	var toolEvents []Event
	for _, ev := range events {
		if ev.Type == EventToolCallDelta {
			toolEvents = append(toolEvents, ev)
		}
	}
	if len(toolEvents) != 6 {
		t.Fatalf("tool_call.delta events = %d; want 6", len(toolEvents))
	}
	wantIndex := []int{0, 1, 0, 1, 0, 1}
	wantArgs := []string{"", "", `{"path":"a`, `{"path":"b`, `.txt"}`, `.txt"}`}
	for i := range toolEvents {
		if toolEvents[i].ToolCallIndex != wantIndex[i] || toolEvents[i].ToolCallArguments != wantArgs[i] {
			t.Fatalf("tool event[%d] = index %d args %q; want index %d args %q",
				i, toolEvents[i].ToolCallIndex, toolEvents[i].ToolCallArguments, wantIndex[i], wantArgs[i])
		}
		if toolEvents[i].Knowledge != (Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeOpen, Cost: knowledgeUnknown}) {
			t.Fatalf("tool event[%d] knowledge = %+v", i, toolEvents[i].Knowledge)
		}
	}
	if toolEvents[0].ToolCallID != "call_a" || toolEvents[0].ToolCallName != "read_file" {
		t.Fatalf("first tool event = %+v; want call_a/read_file", toolEvents[0])
	}
	if toolEvents[1].ToolCallID != "call_b" {
		t.Fatalf("second tool event id = %q; want call_b", toolEvents[1].ToolCallID)
	}

	// The wire shape names the frozen fragment fields and carries no execution
	// result: the Router never runs a tool or claims one succeeded.
	for i, ev := range toolEvents {
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal tool event[%d]: %v", i, err)
		}
		var shape struct {
			Type     string `json:"type"`
			ToolCall struct {
				Index      int    `json:"index"`
				ToolCallID string `json:"tool_call_id"`
				Name       string `json:"name"`
				Arguments  string `json:"arguments"`
			} `json:"tool_call"`
		}
		if err := json.Unmarshal(data, &shape); err != nil {
			t.Fatalf("tool event[%d] wire is not the frozen shape: %v (raw %s)", i, err, data)
		}
		if shape.Type != "tool_call.delta" || shape.ToolCall.Index != wantIndex[i] || shape.ToolCall.Arguments != wantArgs[i] {
			t.Fatalf("tool event[%d] wire = %s", i, data)
		}
		if i >= 2 && strings.Contains(string(data), `"tool_call_id"`) {
			// call ids appear only on the chunks that carried them.
			t.Fatalf("tool event[%d] repeats a call id fragment: %s", i, data)
		}
		if strings.Contains(string(data), "executed") || strings.Contains(string(data), "output") {
			t.Fatalf("tool event[%d] carries a fabricated execution result: %s", i, data)
		}
	}

	terminal := lastEvent(t, events)
	if terminal.Type != EventCallCompleted {
		t.Fatalf("terminal = %q; want completed", terminal.Type)
	}
	if terminal.FinishReason != deepseek.FinishReasonToolCalls {
		t.Fatalf("finish_reason = %q; want tool_calls", terminal.FinishReason)
	}
}

// TestDispatchTruncatedAfterToolCallFragmentsIsInterruptedNotCompleted covers
// the half-arguments case: fragments are projected as they arrived, the stream
// ends truncated, and no completed call is claimed.
func TestDispatchTruncatedAfterToolCallFragmentsIsInterruptedNotCompleted(t *testing.T) {
	svc, store, sender := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	sender.action = func(_ context.Context, _ []byte, _ deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
		_ = onToolCall(deepseek.ToolCallDelta{Index: 0, ID: "call_a", Type: deepseek.ToolTypeFunction, Name: "read_file"})
		_ = onToolCall(deepseek.ToolCallDelta{Index: 0, Arguments: `{"path":"a`})
		return &deepseek.StreamResult{Status: deepseek.StreamTruncated, Err: deepseek.ErrTruncated}
	}

	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	var toolEvents int
	for _, ev := range events {
		if ev.Type == EventToolCallDelta {
			toolEvents++
		}
		if ev.Type == EventCallCompleted {
			t.Fatal("a truncated tool-call stream was projected as completed")
		}
	}
	if toolEvents != 2 {
		t.Fatalf("tool_call.delta events = %d; want the 2 delivered fragments", toolEvents)
	}
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallInterrupted || terminal.Code != codeStreamTruncated {
		t.Fatalf("terminal = (%q,%q); want interrupted/stream_truncated", terminal.Type, terminal.Code)
	}
}

// TestDispatchTextPathEmitsNoToolCallEvents is the M1 regression: a stream with
// no tool calls produces exactly the text projection and no extra event.
func TestDispatchTextPathEmitsNoToolCallEvents(t *testing.T) {
	svc, store, _ := newServiceHarness(t, testConfig(), nil)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	events := collect(t, d)
	wantTypes := []string{EventCallStarted, EventContentDelta, EventCallCompleted}
	gotTypes := eventTypes(events)
	if len(gotTypes) != len(wantTypes) {
		t.Fatalf("event types = %v; want %v", gotTypes, wantTypes)
	}
	for i := range wantTypes {
		if gotTypes[i] != wantTypes[i] {
			t.Fatalf("event types = %v; want %v", gotTypes, wantTypes)
		}
	}
	if wire := marshalEvents(t, events); strings.Contains(wire, `"tool_call"`) {
		t.Fatalf("a text-only stream carried a tool_call projection: %s", wire)
	}
}
