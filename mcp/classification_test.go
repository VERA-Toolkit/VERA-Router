// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

type wantOutcome struct {
	status contracts.MCPStatus
	code   contracts.MCPErrorCode
}

func TestOutcomeForClassificationTable(t *testing.T) {
	shared := func(status contracts.MCPStatus, code contracts.MCPErrorCode) (wantOutcome, wantOutcome) {
		w := wantOutcome{status, code}
		return w, w
	}
	cases := []struct {
		name     string
		err      error
		discover wantOutcome
		call     wantOutcome
	}{}
	add := func(name string, err error, discover, call wantOutcome) {
		cases = append(cases, struct {
			name     string
			err      error
			discover wantOutcome
			call     wantOutcome
		}{name, err, discover, call})
	}
	d, c := shared(contracts.MCPStatusCancelled, contracts.MCPErrorCancelled)
	add("canceled", context.Canceled, d, c)
	d, c = shared(contracts.MCPStatusUnknown, contracts.MCPErrorTimeout)
	add("deadline exceeded", context.DeadlineExceeded, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorCredentialMissing)
	add("credential missing", errCredentialMissing, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorTLSInvalid)
	add("tls invalid", errTLSInvalid, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorAuthFailed)
	add("auth failed", errAuthFailed, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorUnsupportedProtocolVersion)
	add("unsupported version", errUnsupportedVersion, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorUnsupportedCapability)
	add("unsupported capability", errUnsupportedCapability, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorTooManyPages)
	add("too many pages", errTooManyPages, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorTooManyTools)
	add("too many tools", errTooManyTools, d, c)
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorInvalidRequest)
	add("request too large", errRequestTooLarge, d, c)
	add("message too large", errMessageTooLarge,
		wantOutcome{contracts.MCPStatusRefused, contracts.MCPErrorResponseTooLarge},
		wantOutcome{contracts.MCPStatusUnknown, contracts.MCPErrorResponseTooLarge})
	add("protocol", errProtocol,
		wantOutcome{contracts.MCPStatusRefused, contracts.MCPErrorProtocolError},
		wantOutcome{contracts.MCPStatusUnknown, contracts.MCPErrorProtocolError})
	d, c = shared(contracts.MCPStatusRefused, contracts.MCPErrorServerUnavailable)
	add("server unavailable", errServerUnavailable, d, c)
	add("disconnected", errDisconnected,
		wantOutcome{contracts.MCPStatusRefused, contracts.MCPErrorServerUnavailable},
		wantOutcome{contracts.MCPStatusUnknown, contracts.MCPErrorDisconnected})
	add("unclassified", errors.New("synthetic failure"),
		wantOutcome{contracts.MCPStatusRefused, contracts.MCPErrorProtocolError},
		wantOutcome{contracts.MCPStatusUnknown, contracts.MCPErrorProtocolError})
	add("wrapped protocol", fmt.Errorf("frame: %w", errProtocol),
		wantOutcome{contracts.MCPStatusRefused, contracts.MCPErrorProtocolError},
		wantOutcome{contracts.MCPStatusUnknown, contracts.MCPErrorProtocolError})
	add("wrapped disconnected", fmt.Errorf("read: %w", errDisconnected),
		wantOutcome{contracts.MCPStatusRefused, contracts.MCPErrorServerUnavailable},
		wantOutcome{contracts.MCPStatusUnknown, contracts.MCPErrorDisconnected})
	d, c = shared(contracts.MCPStatusUnknown, contracts.MCPErrorTimeout)
	add("wrapped deadline", fmt.Errorf("io: %w", context.DeadlineExceeded), d, c)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, attempt := range []struct {
				isCall bool
				want   wantOutcome
			}{{false, tc.discover}, {true, tc.call}} {
				status, code := outcomeFor(tc.err, attempt.isCall)
				if status != attempt.want.status || code != attempt.want.code {
					t.Fatalf("outcomeFor(%v, isCall=%v) = %q/%q, want %q/%q", tc.err, attempt.isCall, status, code, attempt.want.status, attempt.want.code)
				}
			}
		})
	}
}

func TestClassifyRPCFailure(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	live := context.Background()
	cases := []struct {
		name       string
		ctx        context.Context
		err        error
		rpcErr     *rpcError
		isCall     bool
		wantStatus contracts.MCPStatus
		wantCode   contracts.MCPErrorCode
		wantOK     bool
	}{
		{"success discovery", live, nil, nil, false, "", "", true},
		{"success call", live, nil, nil, true, "", "", true},
		{"unsupported protocol version on discovery", live, nil, &rpcError{Code: rpcUnsupportedProtocolVersionCode}, false, contracts.MCPStatusRefused, contracts.MCPErrorUnsupportedProtocolVersion, false},
		{"unsupported protocol version on call", live, nil, &rpcError{Code: rpcUnsupportedProtocolVersionCode}, true, contracts.MCPStatusRefused, contracts.MCPErrorUnsupportedProtocolVersion, false},
		{"rpc error on discovery", live, nil, &rpcError{Code: -32601}, false, contracts.MCPStatusRefused, contracts.MCPErrorProtocolError, false},
		{"rpc error on call", live, nil, &rpcError{Code: -32602}, true, contracts.MCPStatusRefused, contracts.MCPErrorProtocolError, false},
		{"rpc error precedes transport error", canceled, errDisconnected, &rpcError{Code: -32603}, true, contracts.MCPStatusRefused, contracts.MCPErrorProtocolError, false},
		{"transport error on discovery", live, errDisconnected, nil, false, contracts.MCPStatusRefused, contracts.MCPErrorServerUnavailable, false},
		{"transport error on call", live, errDisconnected, nil, true, contracts.MCPStatusUnknown, contracts.MCPErrorDisconnected, false},
		{"canceled context precedes transport error", canceled, errDisconnected, nil, true, contracts.MCPStatusCancelled, contracts.MCPErrorCancelled, false},
		{"expired context precedes protocol error", expired, errProtocol, nil, false, contracts.MCPStatusUnknown, contracts.MCPErrorTimeout, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, code, ok := classifyRPCFailure(tc.ctx, tc.err, tc.rpcErr, tc.isCall)
			if status != tc.wantStatus || code != tc.wantCode || ok != tc.wantOK {
				t.Fatalf("classifyRPCFailure = %q/%q ok=%v, want %q/%q ok=%v", status, code, ok, tc.wantStatus, tc.wantCode, tc.wantOK)
			}
		})
	}
}

func TestValidInstructionsBound(t *testing.T) {
	limit := contracts.MCPMaxInstructionsBytes
	cases := []struct {
		name         string
		instructions string
		want         bool
	}{
		{"empty", "", true},
		{"plain ascii", "synthetic instructions", true},
		{"at limit", strings.Repeat("x", limit), true},
		{"one byte over limit", strings.Repeat("x", limit+1), false},
		{"multibyte at limit", strings.Repeat("\u00e9", limit/2), true},
		{"multibyte over limit", strings.Repeat("\u00e9", limit/2) + "x", false},
		{"invalid utf8 within limit", string([]byte{0xff, 0xfe}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validInstructions(tc.instructions); got != tc.want {
				t.Fatalf("validInstructions(len=%d) = %v, want %v", len(tc.instructions), got, tc.want)
			}
		})
	}
}

func TestValidateDiscoverResultInstructions(t *testing.T) {
	raw := func(instructions string) json.RawMessage {
		encoded, err := json.Marshal(instructions)
		if err != nil {
			t.Fatalf("marshal instructions: %v", err)
		}
		return json.RawMessage(`{"resultType":"complete","supportedVersions":["` + contracts.MCPProtocolVersion +
			`"],"capabilities":{"tools":{}},"instructions":` + string(encoded) + `}`)
	}
	limit := contracts.MCPMaxInstructionsBytes
	within := strings.Repeat("i", limit)
	info, instructions, err := validateDiscoverResult(raw(within))
	if err != nil || instructions != within || info.Name != "" {
		t.Fatalf("at-limit instructions rejected: info=%+v len=%d err=%v", info, len(instructions), err)
	}
	_, _, err = validateDiscoverResult(raw(strings.Repeat("i", limit+1)))
	if !errors.Is(err, errMessageTooLarge) {
		t.Fatalf("over-limit instructions error = %v, want errMessageTooLarge", err)
	}
	if status, code := outcomeFor(err, false); status != contracts.MCPStatusRefused || code != contracts.MCPErrorResponseTooLarge {
		t.Fatalf("over-limit discovery outcome = %q/%q, want refused/response_too_large", status, code)
	}
}

func TestClassifyHTTPErrorTable(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	live := context.Background()
	cases := []struct {
		name    string
		ctx     context.Context
		err     error
		wantErr error
		wantMsg string
	}{
		{"canceled context wins", canceled, errProtocol, context.Canceled, context.Canceled.Error()},
		{"certificate verification", live, &tls.CertificateVerificationError{Err: errors.New("synthetic")}, errTLSInvalid, errTLSInvalid.Error() + ": certificate verification"},
		{"unknown authority", live, x509.UnknownAuthorityError{}, errTLSInvalid, errTLSInvalid.Error() + ": unknown authority"},
		{"hostname mismatch", live, x509.HostnameError{}, errTLSInvalid, errTLSInvalid.Error() + ": hostname mismatch"},
		{"certificate invalid", live, x509.CertificateInvalidError{}, errTLSInvalid, errTLSInvalid.Error() + ": certificate invalid"},
		{"record header", live, tls.RecordHeaderError{}, errTLSInvalid, errTLSInvalid.Error() + ": record header"},
		{"dial failure", live, &net.OpError{Op: "dial"}, errServerUnavailable, errServerUnavailable.Error() + ": dial failed"},
		{"other transport failure", live, errors.New("synthetic"), errDisconnected, errDisconnected.Error() + ": transport failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyHTTPError(tc.ctx, tc.err)
			if !errors.Is(got, tc.wantErr) || got.Error() != tc.wantMsg {
				t.Fatalf("classifyHTTPError = %v, want %v (%s)", got, tc.wantErr, tc.wantMsg)
			}
		})
	}
}

func TestDecodeJSONObject(t *testing.T) {
	var env rpcResponse
	if err := decodeJSONObject([]byte(" {\"jsonrpc\":\"2.0\",\"id\":1} "), &env); err != nil {
		t.Fatalf("valid object rejected: %v", err)
	}
	if env.JSONRPC != "2.0" {
		t.Fatalf("decoded envelope = %+v", env)
	}
	for _, raw := range []string{"", "   ", "[]", "null", "\"text\"", "{", "{\"a\":1} trailing"} {
		var dst map[string]any
		if err := decodeJSONObject([]byte(raw), &dst); !errors.Is(err, errProtocol) {
			t.Fatalf("decodeJSONObject(%q) = %v, want errProtocol", raw, err)
		}
	}
}
