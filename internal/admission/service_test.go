// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"errors"
	"testing"
	"time"
)

func baseStartRequest() StartRequest {
	deadline := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	return StartRequest{
		Call:     Call{Namespace: "ns", Generation: testGeneration, CallID: testCallID},
		Protocol: protocolOpenAIChat,
		Request:  []byte(`{"model":"m"}`),
		Binding: Binding{
			ResponsibilityRef:      "r",
			ResourceArrangementRef: "a",
			AssemblyRef:            "s",
		},
		Deadline: &deadline,
	}
}

func TestContentDigestIsStableAndFieldSensitive(t *testing.T) {
	base := baseStartRequest()
	want := contentSHA256(base)
	if got := contentSHA256(base); got != want {
		t.Fatalf("content digest is not stable: %x vs %x", got, want)
	}

	mutations := map[string]func(*StartRequest){
		"protocol": func(r *StartRequest) { r.Protocol = protocolOpenAIResponses },
		"request":  func(r *StartRequest) { r.Request = []byte(`{"model":"n"}`) },
		"responsibility_ref": func(r *StartRequest) {
			r.Binding.ResponsibilityRef = "r2"
		},
		"resource_arrangement_ref": func(r *StartRequest) {
			r.Binding.ResourceArrangementRef = "a2"
		},
		"assembly_ref": func(r *StartRequest) { r.Binding.AssemblyRef = "s2" },
		"deadline":     func(r *StartRequest) { r.Deadline = nil },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			mutated := baseStartRequest()
			mutate(&mutated)
			if got := contentSHA256(mutated); got == want {
				t.Fatalf("content digest did not change when %s changed", name)
			}
		})
	}
}

// TestContentDigestIsNotTheFingerprintDomain guards the naming boundary: the
// unkeyed content digest must not reuse the managed-call v1 HMAC fingerprint
// label, so a stored content_sha256 can never be read as a keyed fingerprint.
func TestContentDigestIsNotTheFingerprintDomain(t *testing.T) {
	if contentDomain == "VERA-MANAGED-CALL-V1" {
		t.Fatalf("content digest reuses the HMAC fingerprint domain %q", contentDomain)
	}
}

func TestServiceWithoutStoreFailsClosed(t *testing.T) {
	svc := NewService(nil)
	if _, err := svc.Admit(context.Background(), baseStartRequest()); !errors.Is(err, ErrReadUnavailable) {
		t.Fatalf("Admit without store = %v; want ErrReadUnavailable", err)
	}
	if _, err := svc.Lookup(context.Background(), LookupRequest{Call: baseStartRequest().Call, View: "summary"}); !errors.Is(err, ErrReadUnavailable) {
		t.Fatalf("Lookup without store = %v; want ErrReadUnavailable", err)
	}
}
