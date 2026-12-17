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
	"time"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// preHeaderBlockingHandler accepts the request and never writes response
// headers until release is closed, so the client fails or is canceled before
// any provider response headers arrive.
func preHeaderBlockingHandler(entered chan struct{}, release <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		<-release
	}
}

func newPreHeaderTestServer(t *testing.T) (string, <-chan struct{}) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	srv := httptest.NewServer(preHeaderBlockingHandler(entered, release))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv.URL, entered
}

func newPreHeaderServiceHarness(t *testing.T) (*Service, *fakeStore, <-chan struct{}) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	svc, store, _ := newHTTPServiceHarness(t, testConfig(), preHeaderBlockingHandler(entered, release))
	// Registered after the harness's srv.Close cleanup, so it runs first.
	t.Cleanup(func() { close(release) })
	return svc, store, entered
}

func waitForSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitForStreamResult(t *testing.T, ch <-chan *deepseek.StreamResult) *deepseek.StreamResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for the HTTPSender result")
		return nil
	}
}

func waitForCollectedEvents(t *testing.T, ch <-chan []Event) []Event {
	t.Helper()
	select {
	case events := <-ch:
		return events
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for dispatch events")
		return nil
	}
}

func assertPreHeaderTransportFailure(t *testing.T, result *deepseek.StreamResult, contextTarget error) {
	t.Helper()
	if result == nil || result.Status != deepseek.StreamFailed {
		t.Fatalf("result = %+v; want StreamFailed", result)
	}
	err := result.Err
	if !errors.Is(err, ErrProviderTransport) {
		t.Fatalf("err = %v; want ErrProviderTransport identity preserved", err)
	}
	if !errors.Is(err, contextTarget) {
		t.Fatalf("err = %v; want cause %v preserved", err, contextTarget)
	}
	other := context.Canceled
	if contextTarget == context.Canceled {
		other = context.DeadlineExceeded
	}
	if errors.Is(err, other) {
		t.Fatalf("err = %v; unexpectedly matched %v", err, other)
	}
	if errors.Is(err, deepseek.ErrStreamRead) || errors.Is(err, deepseek.ErrMalformed) || errors.Is(err, deepseek.ErrUnsupported) {
		t.Fatalf("err = %v; pre-header transport failure carried a decode/stream-read identity", err)
	}
	if strings.Contains(err.Error(), testSecret) {
		t.Fatalf("err = %q; credential leaked", err.Error())
	}
}

func assertNoCompletedAndNoSecret(t *testing.T, events []Event) {
	t.Helper()
	for _, ev := range events {
		if ev.Type == EventCallCompleted {
			t.Fatal("a failed pre-header dispatch was projected as completed")
		}
	}
	if strings.Contains(marshalEvents(t, events), testSecret) {
		t.Fatal("a projected event contains the configured credential")
	}
}

func TestHTTPSenderPreHeaderDeadlinePreservesCauseAndTransportIdentity(t *testing.T) {
	baseURL, entered := newPreHeaderTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sender := NewHTTPSender(Config{BaseURL: baseURL, APIKey: testSecret, Model: "deepseek-flash"})
	done := make(chan *deepseek.StreamResult, 1)
	go func() {
		done <- sender.Stream(ctx, requestBytes(t, nil), nil, nil, nil)
	}()
	waitForSignal(t, entered, "the local provider handler to receive the request")
	result := waitForStreamResult(t, done)
	assertPreHeaderTransportFailure(t, result, context.DeadlineExceeded)
}

func TestHTTPSenderPreHeaderCancelPreservesCauseAndTransportIdentity(t *testing.T) {
	baseURL, entered := newPreHeaderTestServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sender := NewHTTPSender(Config{BaseURL: baseURL, APIKey: testSecret, Model: "deepseek-flash"})
	done := make(chan *deepseek.StreamResult, 1)
	go func() {
		done <- sender.Stream(ctx, requestBytes(t, nil), nil, nil, nil)
	}()
	waitForSignal(t, entered, "the local provider handler to receive the request")
	cancel()
	result := waitForStreamResult(t, done)
	assertPreHeaderTransportFailure(t, result, context.Canceled)
}

func TestDispatchPreHeaderDeadlineThroughHTTPSenderIsDeadlineExceeded(t *testing.T) {
	svc, store, entered := newPreHeaderServiceHarness(t)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	deadline := time.Now().Add(2 * time.Second).UTC()
	req.Deadline = &deadline
	store.put(req)
	d, err := svc.Begin(context.Background(), req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	done := make(chan []Event, 1)
	go func() { done <- collect(t, d) }()
	waitForSignal(t, entered, "the local provider handler to receive the dispatch request")
	events := waitForCollectedEvents(t, done)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallFailed || terminal.Code != codeDeadlineExceeded {
		t.Fatalf("terminal = (%q,%q,%q); want call.failed/deadline_exceeded", terminal.Type, terminal.Code, terminal.Message)
	}
	if terminal.Message != "the call deadline expired" {
		t.Fatalf("message = %q; want the existing deadline message", terminal.Message)
	}
	if terminal.Knowledge.Content == knowledgeEnded || terminal.Knowledge.Cost != knowledgeUnknown || terminal.Usage != nil {
		t.Fatalf("terminal knowledge/usage = %+v/%+v; must not claim completion or settled cost", terminal.Knowledge, terminal.Usage)
	}
	assertNoCompletedAndNoSecret(t, events)
	stop := svc.Stop(context.Background(), req.Call)
	if stop.Result != StopAlreadyFinished || stop.Availability != availabilityUnknown {
		t.Fatalf("Stop = (%q,%q); want already_finished/unknown", stop.Result, stop.Availability)
	}
}

func TestDispatchPreHeaderCancelThroughHTTPSenderIsInterruptedRequestCanceled(t *testing.T) {
	svc, store, entered := newPreHeaderServiceHarness(t)
	req := testStartRequest(t, testCall(t), validRequestBytes(t))
	store.put(req)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d, err := svc.Begin(ctx, req)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	done := make(chan []Event, 1)
	go func() { done <- collect(t, d) }()
	waitForSignal(t, entered, "the local provider handler to receive the dispatch request")
	cancel()
	events := waitForCollectedEvents(t, done)
	terminal := lastEvent(t, events)
	if terminal.Type != EventCallInterrupted || terminal.Reason != "request_canceled" || terminal.Code != "canceled" {
		t.Fatalf("terminal = (%q,%q,%q); want call.interrupted/request_canceled/canceled",
			terminal.Type, terminal.Reason, terminal.Code)
	}
	if terminal.Knowledge.Content != knowledgeInterrupted || terminal.Knowledge.Cost != knowledgeUnknown || terminal.Usage != nil {
		t.Fatalf("terminal knowledge/usage = %+v/%+v; want interrupted content and unknown cost", terminal.Knowledge, terminal.Usage)
	}
	assertNoCompletedAndNoSecret(t, events)
	stop := svc.Stop(context.Background(), req.Call)
	if stop.Result != StopAlreadyFinished || stop.Availability != availabilityUnknown {
		t.Fatalf("Stop = (%q,%q); want already_finished/unknown", stop.Result, stop.Availability)
	}
}

// TestDispatchPreHeaderTransportFailureIsProviderTransportError covers the
// non-context transport failures before response headers arrive: a request
// build failure and a refused connection to a loopback server that is already
// closed. Both are provider_transport_error, not provider_error or
// decode_error, and their messages stay bounded without the configured secret.
func TestDispatchPreHeaderTransportFailureIsProviderTransportError(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	cases := []struct {
		name     string
		baseURL  string
		wantPart string
	}{
		{name: "request build failure", baseURL: "http://[::1", wantPart: "build request"},
		{name: "connection failure before headers", baseURL: closedURL, wantPart: "provider transport failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			cfg.BaseURL = tc.baseURL
			store := newFakeStore()
			svc := NewService(store, fixedConfigLoader(cfg, nil), func(Config) Sender { return NewHTTPSender(cfg) })
			req := testStartRequest(t, testCall(t), validRequestBytes(t))
			store.put(req)
			d, err := svc.Begin(context.Background(), req)
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			events := collect(t, d)
			terminal := lastEvent(t, events)
			if terminal.Type != EventCallFailed || terminal.Code != codeProviderTransportError {
				t.Fatalf("terminal = (%q,%q,%q); want call.failed/provider_transport_error", terminal.Type, terminal.Code, terminal.Message)
			}
			if !strings.Contains(terminal.Message, tc.wantPart) {
				t.Fatalf("message = %q; want it to contain %q", terminal.Message, tc.wantPart)
			}
			if terminal.Knowledge.Content == knowledgeEnded || terminal.Knowledge.Cost != knowledgeUnknown || terminal.Usage != nil {
				t.Fatalf("terminal knowledge/usage = %+v/%+v; must not claim completion or settled cost", terminal.Knowledge, terminal.Usage)
			}
			assertNoCompletedAndNoSecret(t, events)
			stop := svc.Stop(context.Background(), req.Call)
			if stop.Result != StopAlreadyFinished || stop.Availability != availabilityAvailable {
				t.Fatalf("Stop = (%q,%q); want already_finished/available", stop.Result, stop.Availability)
			}
		})
	}
}
