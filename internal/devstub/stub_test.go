// SPDX-License-Identifier: Apache-2.0

package devstub

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

func validRequest(prompt string) *deepseek.Request {
	return &deepseek.Request{
		Model:    "test-model",
		Messages: []deepseek.Message{{Role: deepseek.RoleUser, Content: prompt}},
		Thinking: deepseek.ThinkingDisabled(),
	}
}

// TestChatRoundTripsThroughCodec proves only the codec wiring: the synthetic
// response marshals and decodes back into a valid deepseek.Response. It proves
// nothing about provider availability.
func TestChatRoundTripsThroughCodec(t *testing.T) {
	first, err := Chat(validRequest("hello"))
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	second, err := Chat(validRequest("hello"))
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	firstJSON, err := json.Marshal(first)
	if err != nil {
		t.Fatalf("marshal first: %v", err)
	}
	secondJSON, err := json.Marshal(second)
	if err != nil {
		t.Fatalf("marshal second: %v", err)
	}
	if string(firstJSON) != string(secondJSON) {
		t.Fatalf("stub is not deterministic:\n%s\n%s", firstJSON, secondJSON)
	}

	decoded, err := deepseek.DecodeResponse(firstJSON)
	if err != nil {
		t.Fatalf("DecodeResponse of stub: %v", err)
	}
	if decoded.Object != deepseek.ObjectCompletion {
		t.Fatalf("object = %q; want %q", decoded.Object, deepseek.ObjectCompletion)
	}
	if decoded.Model != StubModel {
		t.Fatalf("model = %q; want the stub marker %q", decoded.Model, StubModel)
	}
	if decoded.Usage != nil {
		t.Fatal("usage is set; a stub has no provider token counts")
	}
	if len(decoded.Choices) != 1 {
		t.Fatalf("choices = %d; want 1", len(decoded.Choices))
	}
	if got := decoded.Choices[0].Message.Content; got != StubContent {
		t.Fatalf("content = %q; want %q", got, StubContent)
	}
	if got := decoded.Choices[0].FinishReason; got != deepseek.FinishReasonStop {
		t.Fatalf("finish_reason = %q; want %q", got, deepseek.FinishReasonStop)
	}
	if decoded.Created != 0 {
		t.Fatalf("created = %d; want 0 (the stub has no real timestamp)", decoded.Created)
	}
}

func TestChatDoesNotEchoPrompt(t *testing.T) {
	const prompt = "prompt-that-must-not-be-echoed"
	resp, err := Chat(validRequest(prompt))
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	body, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(body), prompt) {
		t.Fatalf("stub echoed the request prompt: %s", body)
	}
}

func TestChatRejectsInvalidRequest(t *testing.T) {
	if _, err := Chat(nil); !errors.Is(err, ErrNilRequest) {
		t.Fatalf("Chat(nil) = %v; want ErrNilRequest", err)
	}
	if _, err := Chat(&deepseek.Request{}); !errors.Is(err, deepseek.ErrInvalidRequest) {
		t.Fatalf("Chat(empty) = %v; want deepseek.ErrInvalidRequest", err)
	}
	noThinking := &deepseek.Request{
		Model:    "test-model",
		Messages: []deepseek.Message{{Role: deepseek.RoleUser, Content: "hello"}},
	}
	if _, err := Chat(noThinking); !errors.Is(err, deepseek.ErrInvalidRequest) {
		t.Fatalf("Chat(no thinking) = %v; want deepseek.ErrInvalidRequest", err)
	}
}
