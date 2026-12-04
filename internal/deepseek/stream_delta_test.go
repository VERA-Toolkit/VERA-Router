// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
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
