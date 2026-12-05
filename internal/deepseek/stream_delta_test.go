// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func contentChunk(content string) string {
	return fmt.Sprintf("data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", content)
}

func finishChunk() string {
	return "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
}

func TestDecodeStreamWithDeltaDeliversFragmentsInOrder(t *testing.T) {
	body := contentChunk("Hel") + contentChunk("lo") + finishChunk()
	var deltas []string
	result := DecodeStreamWithDelta(strings.NewReader(body), func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	})
	if result.Status != StreamCompleted {
		t.Fatalf("status = %v (err %v); want completed", result.Status, result.Err)
	}
	if len(deltas) != 2 || deltas[0] != "Hel" || deltas[1] != "lo" {
		t.Fatalf("deltas = %v; want [Hel lo]", deltas)
	}
	if result.Response == nil || len(result.Response.Choices) == 0 || result.Response.Choices[0].Message.Content != "Hello" {
		t.Fatalf("assembled response = %+v", result.Response)
	}
}

func TestDecodeStreamWithDeltaCallbackErrorAbortsAndFails(t *testing.T) {
	body := contentChunk("Hel") + contentChunk("lo") + finishChunk()
	sinkErr := errors.New("event sink failed")
	var deltas []string
	result := DecodeStreamWithDelta(strings.NewReader(body), func(delta string) error {
		deltas = append(deltas, delta)
		return sinkErr
	})
	if result.Status != StreamFailed {
		t.Fatalf("status = %v; want failed", result.Status)
	}
	if !errors.Is(result.Err, sinkErr) {
		t.Fatalf("error = %v; want the callback error", result.Err)
	}
	if len(deltas) != 1 {
		t.Fatalf("deltas = %v; the callback must be called once before aborting", deltas)
	}
}

func TestDecodeStreamWithDeltaTruncatedStillDeliversFragments(t *testing.T) {
	body := contentChunk("partial")
	var deltas []string
	result := DecodeStreamWithDelta(strings.NewReader(body), func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	})
	if result.Status != StreamTruncated {
		t.Fatalf("status = %v; want truncated", result.Status)
	}
	if len(deltas) != 1 || deltas[0] != "partial" {
		t.Fatalf("deltas = %v; want [partial]", deltas)
	}
}

func TestDecodeStreamWithoutCallbackStillWorks(t *testing.T) {
	body := contentChunk("Hello") + finishChunk()
	result := DecodeStream(strings.NewReader(body))
	if result.Status != StreamCompleted {
		t.Fatalf("status = %v (err %v); want completed", result.Status, result.Err)
	}
}

// toolFragmentChunk renders one chunk carrying raw tool-call fragments. Empty
// fields are omitted, mirroring the provider's continuation chunks.
func toolFragmentChunk(choiceIndex, index int, id, name, args string) string {
	tc := map[string]any{"index": index}
	if id != "" {
		tc["id"] = id
	}
	if name != "" || args != "" {
		function := map[string]any{}
		if name != "" {
			function["name"] = name
		}
		function["arguments"] = args
		tc["function"] = function
	}
	chunk := map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-flash",
		"choices": []any{map[string]any{
			"index":         choiceIndex,
			"delta":         map[string]any{"tool_calls": []any{tc}},
			"finish_reason": nil,
		}},
	}
	data, err := json.Marshal(chunk)
	if err != nil {
		panic(err)
	}
	return "data: " + string(data) + "\n\n"
}

func finishToolCallChunk(reason string) string {
	chunk := map[string]any{
		"id":      "chatcmpl-test",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-flash",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": reason,
		}},
	}
	data, err := json.Marshal(chunk)
	if err != nil {
		panic(err)
	}
	return "data: " + string(data) + "\n\ndata: [DONE]\n\n"
}

func TestDecodeStreamWithCallbacksDeliversToolCallFragmentsInOrder(t *testing.T) {
	body := contentChunk("Let me look.") +
		toolFragmentChunk(0, 0, "call_a", "read_file", "") +
		toolFragmentChunk(0, 1, "call_b", "read_file", "") +
		toolFragmentChunk(0, 0, "", "", `{"path":"a`) +
		toolFragmentChunk(0, 1, "", "", `{"path":"b`) +
		toolFragmentChunk(0, 0, "", "", `.txt"}`) +
		toolFragmentChunk(0, 1, "", "", `.txt"}`) +
		finishToolCallChunk("tool_calls")

	var contentDeltas []string
	var fragments []ToolCallDelta
	result := DecodeStreamWithCallbacks(strings.NewReader(body), func(delta string) error {
		contentDeltas = append(contentDeltas, delta)
		return nil
	}, func(fragment ToolCallDelta) error {
		fragments = append(fragments, fragment)
		return nil
	})
	if result.Status != StreamCompleted {
		t.Fatalf("status = %v (err %v); want completed", result.Status, result.Err)
	}
	if len(contentDeltas) != 1 || contentDeltas[0] != "Let me look." {
		t.Fatalf("content deltas = %v", contentDeltas)
	}
	if len(fragments) != 6 {
		t.Fatalf("fragments = %d; want 6", len(fragments))
	}
	wantIndex := []int{0, 1, 0, 1, 0, 1}
	wantIDs := []string{"call_a", "call_b", "", "", "", ""}
	wantArgs := []string{"", "", `{"path":"a`, `{"path":"b`, `.txt"}`, `.txt"}`}
	for i := range fragments {
		if fragments[i].Index != wantIndex[i] {
			t.Fatalf("fragment[%d].index = %d; want %d", i, fragments[i].Index, wantIndex[i])
		}
		if fragments[i].ID != wantIDs[i] {
			t.Fatalf("fragment[%d].id = %q; want %q", i, fragments[i].ID, wantIDs[i])
		}
		if fragments[i].Arguments != wantArgs[i] {
			t.Fatalf("fragment[%d].arguments = %q; want %q", i, fragments[i].Arguments, wantArgs[i])
		}
	}
	if fragments[0].Name != "read_file" || fragments[1].Name != "read_file" {
		t.Fatalf("name fragments = %q,%q", fragments[0].Name, fragments[1].Name)
	}
	// The codec still assembles the response for its own callers, but the
	// callback never waits for completeness: the caller owns that decision.
	calls := result.Response.Choices[0].Message.ToolCalls
	if len(calls) != 2 || calls[0].Function.Arguments != `{"path":"a.txt"}` || calls[1].Function.Arguments != `{"path":"b.txt"}` {
		t.Fatalf("assembled tool calls = %+v", calls)
	}
}

func TestDecodeStreamWithCallbacksToolCallCallbackErrorAbortsAndFails(t *testing.T) {
	body := toolFragmentChunk(0, 0, "call_a", "read_file", "") + finishToolCallChunk("tool_calls")
	sinkErr := errors.New("tool call sink failed")
	var fragments []ToolCallDelta
	result := DecodeStreamWithCallbacks(strings.NewReader(body), nil, func(fragment ToolCallDelta) error {
		fragments = append(fragments, fragment)
		return sinkErr
	})
	if result.Status != StreamFailed {
		t.Fatalf("status = %v; want failed", result.Status)
	}
	if !errors.Is(result.Err, sinkErr) {
		t.Fatalf("error = %v; want the callback error", result.Err)
	}
	if len(fragments) != 1 {
		t.Fatalf("fragments = %v; want the callback called once before aborting", fragments)
	}
}

func TestDecodeStreamWithCallbacksTruncatedStillDeliversFragments(t *testing.T) {
	body := toolFragmentChunk(0, 0, "call_a", "read_file", `{"path":"a`)
	var fragments []ToolCallDelta
	result := DecodeStreamWithCallbacks(strings.NewReader(body), nil, func(fragment ToolCallDelta) error {
		fragments = append(fragments, fragment)
		return nil
	})
	if result.Status != StreamTruncated {
		t.Fatalf("status = %v; want truncated", result.Status)
	}
	if len(fragments) != 1 || fragments[0].Arguments != `{"path":"a` {
		t.Fatalf("fragments = %+v; want the partial fragment", fragments)
	}
}

func TestDecodeStreamRejectsToolCallOnAnotherChoice(t *testing.T) {
	// The VERA projection is single-choice; a tool call on another choice is
	// refused rather than mixed into the one projection.
	body := toolFragmentChunk(1, 0, "call_a", "read_file", "{}") + finishToolCallChunk("tool_calls")
	var fragments []ToolCallDelta
	result := DecodeStreamWithCallbacks(strings.NewReader(body), nil, func(fragment ToolCallDelta) error {
		fragments = append(fragments, fragment)
		return nil
	})
	if result.Status != StreamFailed {
		t.Fatalf("status = %v (err %v); want failed", result.Status, result.Err)
	}
	if !errors.Is(result.Err, ErrUnsupported) {
		t.Fatalf("error = %v; want ErrUnsupported", result.Err)
	}
	if len(fragments) != 0 {
		t.Fatalf("fragments = %v; want none for a refused choice", fragments)
	}
}
