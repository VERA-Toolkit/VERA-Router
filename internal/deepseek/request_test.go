// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"errors"
	"testing"
)

func validRequest() *Request {
	return &Request{
		Model:         "deepseek-flash",
		Messages:      []Message{{Role: RoleUser, Content: "hello"}},
		Stream:        true,
		StreamOptions: &StreamOptions{IncludeUsage: true},
		Thinking:      ThinkingDisabled(),
	}
}

func TestDecodeRequestRoundTripsEncodedRequest(t *testing.T) {
	original := validRequest()
	data, err := EncodeRequest(original)
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	decoded, err := DecodeRequest(data)
	if err != nil {
		t.Fatalf("DecodeRequest: %v", err)
	}
	if decoded.Model != original.Model || len(decoded.Messages) != 1 || decoded.Messages[0].Content != "hello" {
		t.Fatalf("decoded = %+v; want the encoded request", decoded)
	}
	if !decoded.Stream || decoded.StreamOptions == nil || !decoded.StreamOptions.IncludeUsage {
		t.Fatalf("decoded streaming flags = (%v,%+v)", decoded.Stream, decoded.StreamOptions)
	}
	if decoded.Thinking == nil || decoded.Thinking.Type != ThinkingTypeDisabled {
		t.Fatalf("decoded thinking = %+v", decoded.Thinking)
	}
}

func TestDecodeRequestRejectsDuplicateNestedKeys(t *testing.T) {
	const body = "{\"model\":\"deepseek-flash\",\"messages\":[{\"role\":\"user\",\"role\":\"assistant\",\"content\":\"hi\"}]}"
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("DecodeRequest = %v; want ErrMalformed for a duplicate nested key", err)
	}
}

func TestDecodeRequestRejectsUnknownFields(t *testing.T) {
	const body = "{\"model\":\"deepseek-flash\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}],\"temperature\":0.7}"
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("DecodeRequest = %v; want ErrMalformed for an unknown field", err)
	}
}

func TestDecodeRequestRejectsTrailingData(t *testing.T) {
	const body = "{\"model\":\"deepseek-flash\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]} {}"
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("DecodeRequest = %v; want ErrMalformed for trailing data", err)
	}
}

func TestDecodeRequestRejectsInvalidRequest(t *testing.T) {
	const body = "{\"model\":\"deepseek-flash\",\"messages\":[]}"
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("DecodeRequest = %v; want ErrInvalidRequest", err)
	}
}

func TestDecodeRequestRejectsDuplicateKeys(t *testing.T) {
	const body = "{\"model\":\"a\",\"model\":\"deepseek-flash\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrMalformed) {
		t.Fatalf("DecodeRequest = %v; want ErrMalformed for a duplicate key", err)
	}
}

func TestDecodeRequestRejectsProviderErrorEnvelope(t *testing.T) {
	const body = "{\"error\":{\"message\":\"invalid credential\",\"type\":\"authentication\"}}"
	if _, err := DecodeRequest([]byte(body)); !errors.Is(err, ErrProvider) {
		t.Fatalf("DecodeRequest = %v; want ErrProvider", err)
	}
}

// TestDecodeRequestDoesNotMutateBytes proves the dispatcher can compare and
// forward the exact original bytes: decoding is read-only.
func TestDecodeRequestDoesNotMutateBytes(t *testing.T) {
	data, err := EncodeRequest(validRequest())
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	before := append([]byte(nil), data...)
	if _, err := DecodeRequest(data); err != nil {
		t.Fatalf("DecodeRequest: %v", err)
	}
	after, _ := json.Marshal(validRequest())
	if string(before) != string(data) {
		t.Fatal("DecodeRequest mutated its input bytes")
	}
	if string(data) != string(after) {
		t.Fatalf("encoded request changed across a decode round-trip: %q vs %q", data, after)
	}
}
