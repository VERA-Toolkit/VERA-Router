// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
)

// wireFixtureCall is a fixed valid identity so the pinned wire bytes below are
// deterministic across runs.
var wireFixtureCall = admission.Call{
	Namespace:  "wire-fixture-ns",
	Generation: "00000000-0000-4000-8000-000000000001",
	CallID:     "00000000-0000-4000-8000-000000000002",
}

// rejectingResolverServer builds the model-chain routes with a resolver that
// fails with err.
func rejectingResolverServer(t *testing.T, err error) *httptest.Server {
	t.Helper()
	svc, _, _ := newServiceHarness(t, testConfig(), nil)
	mux := http.NewServeMux()
	Register(mux, svc, func(context.Context, *http.Request) (admission.Identity, error) {
		return admission.Identity{}, err
	})
	return httptest.NewServer(mux)
}

func readWire(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(data)
}

// TestWireEnvelopesAreStable pins the exact bytes, statuses and error codes of
// the model-chain wire. The expected values were captured from the wire before
// the call/error/knowledge envelope definitions were deduplicated against the
// admission wire boundary, so they prove the shared envelope did not change the
// wire: identity, error and four-axis knowledge objects keep their names and
// order, and the stop/rejection envelope keeps its full managed-call shape.
func TestWireEnvelopesAreStable(t *testing.T) {
	unknownKnowledge := `{"p1":"unknown","dispatch":"unknown","content":"unknown","cost":"unknown"}`
	fixtureCallJSON := `{"namespace":"wire-fixture-ns","generation":"00000000-0000-4000-8000-000000000001","call_id":"00000000-0000-4000-8000-000000000002"}`

	t.Run("dispatch content type rejection", func(t *testing.T) {
		svc, _, _ := newServiceHarness(t, testConfig(), nil)
		srv := newModelChainServer(t, svc)
		defer srv.Close()

		resp, err := http.Post(srv.URL+DispatchPath, "text/plain", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("POST dispatch: %v", err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d; want 400", resp.StatusCode)
		}
		want := `{"version":1,"call":null,"result":"error","knowledge":` + unknownKnowledge +
			`,"availability":"unknown","receipt":null,"ack":null,"error":{"code":"invalid_envelope","message":"content type must be application/json"}}`
		if got := readWire(t, resp); got != want {
			t.Fatalf("wire = %s\nwant  = %s", got, want)
		}
	})

	t.Run("identity unauthenticated", func(t *testing.T) {
		srv := rejectingResolverServer(t, admission.ErrUnauthenticated)
		defer srv.Close()

		resp, err := http.Post(srv.URL+DispatchPath, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("POST dispatch: %v", err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d; want 401", resp.StatusCode)
		}
		want := `{"version":1,"call":null,"result":"error","knowledge":` + unknownKnowledge +
			`,"availability":"forbidden","receipt":null,"ack":null,"error":{"code":"unauthenticated","message":"unauthenticated"}}`
		if got := readWire(t, resp); got != want {
			t.Fatalf("wire = %s\nwant  = %s", got, want)
		}
	})

	t.Run("identity source unavailable", func(t *testing.T) {
		srv := rejectingResolverServer(t, errors.New("resolver source down"))
		defer srv.Close()

		resp, err := http.Post(srv.URL+DispatchPath, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatalf("POST dispatch: %v", err)
		}
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d; want 503", resp.StatusCode)
		}
		want := `{"version":1,"call":null,"result":"error","knowledge":` + unknownKnowledge +
			`,"availability":"unknown","receipt":null,"ack":null,"error":{"code":"verification_unavailable","message":"the identity source could not be consulted"}}`
		if got := readWire(t, resp); got != want {
			t.Fatalf("wire = %s\nwant  = %s", got, want)
		}
	})

	t.Run("stop unknown", func(t *testing.T) {
		svc, _, _ := newServiceHarness(t, testConfig(), nil)
		srv := newModelChainServer(t, svc)
		defer srv.Close()

		resp := postJSON(t, srv.URL+StopPath, stopEnvelope(t, wireFixtureCall))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d; want 200", resp.StatusCode)
		}
		want := `{"version":1,"call":` + fixtureCallJSON + `,"result":"unknown","knowledge":` + unknownKnowledge +
			`,"availability":"unknown","receipt":null,"ack":null,"error":null}`
		if got := readWire(t, resp); got != want {
			t.Fatalf("wire = %s\nwant  = %s", got, want)
		}
	})
}

// TestProjectedEventWireIsStable pins the SSE event body. It proves the event
// writer reuses the admission-owned identity, error and knowledge objects
// without reordering or re-valuing them.
func TestProjectedEventWireIsStable(t *testing.T) {
	fixtureCallJSON := `{"namespace":"wire-fixture-ns","generation":"00000000-0000-4000-8000-000000000001","call_id":"00000000-0000-4000-8000-000000000002"}`

	delta := Event{
		Type:      EventContentDelta,
		Call:      wireFixtureCall,
		Delta:     "hi",
		Knowledge: Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeOpen, Cost: knowledgeUnknown},
	}
	got, err := delta.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal delta event: %v", err)
	}
	want := `{"version":1,"type":"content.delta","call":` + fixtureCallJSON +
		`,"delta":"hi","knowledge":{"p1":"committed","dispatch":"started","content":"open","cost":"unknown"}}`
	if string(got) != want {
		t.Fatalf("event wire = %s\nwant        = %s", got, want)
	}

	failed := Event{
		Type:      EventCallFailed,
		Call:      wireFixtureCall,
		Knowledge: Knowledge{P1: knowledgeCommitted, Dispatch: knowledgeStarted, Content: knowledgeUnknown, Cost: knowledgeUnknown},
		Reason:    "provider failed",
		Code:      codeProviderError,
		Message:   "boom",
		Estimate: &Estimate{
			Currency: "USD", Unit: "micro-USD", InputTokens: 1, OutputTokens: 2,
			InputMicroUSD: 3, OutputMicroUSD: 4, TotalMicroUSD: 7, Basis: "fixed-local-price, not a provider bill",
		},
	}
	got, err = failed.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal failed event: %v", err)
	}
	want = `{"version":1,"type":"call.failed","call":` + fixtureCallJSON +
		`,"knowledge":{"p1":"committed","dispatch":"started","content":"unknown","cost":"unknown"}` +
		`,"reason":"provider failed","error":{"code":"provider_error","message":"boom"}` +
		`,"local_price_estimate":{"currency":"USD","unit":"micro-USD","input_tokens":1,"output_tokens":2,` +
		`"input_micro_usd":3,"output_micro_usd":4,"total_micro_usd":7,"basis":"fixed-local-price, not a provider bill","settled":false}}`
	if string(got) != want {
		t.Fatalf("event wire = %s\nwant        = %s", got, want)
	}

	// The new transport code reuses the existing call.failed error object: it
	// changes only the value of error.code and adds no JSON field.
	transport := failed
	transport.Code = codeProviderTransportError
	got, err = transport.MarshalJSON()
	if err != nil {
		t.Fatalf("marshal transport failed event: %v", err)
	}
	want = `{"version":1,"type":"call.failed","call":` + fixtureCallJSON +
		`,"knowledge":{"p1":"committed","dispatch":"started","content":"unknown","cost":"unknown"}` +
		`,"reason":"provider failed","error":{"code":"provider_transport_error","message":"boom"}` +
		`,"local_price_estimate":{"currency":"USD","unit":"micro-USD","input_tokens":1,"output_tokens":2,` +
		`"input_micro_usd":3,"output_micro_usd":4,"total_micro_usd":7,"basis":"fixed-local-price, not a provider bill","settled":false}}`
	if string(got) != want {
		t.Fatalf("event wire = %s\nwant        = %s", got, want)
	}
}
