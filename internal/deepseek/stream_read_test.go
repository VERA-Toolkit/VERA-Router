// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// partialReadChunk is a syntactically valid SSE chunk with no finish_reason
// and no [DONE] yet, so a read failure after it models an upstream connection
// dropping mid-body after partial content was already delivered.
const partialReadChunk = `{"id":"chatcmpl-read","object":"chat.completion.chunk","created":1,"model":"deepseek-flash","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}`

func partialThenReadError(cause error) io.Reader {
	return io.MultiReader(strings.NewReader(sse(partialReadChunk)), iotest.ErrReader(cause))
}

func TestDecodeStreamReadFailureIsStreamReadNotMalformed(t *testing.T) {
	cases := []struct {
		name  string
		cause error
	}{
		{"unexpected eof", io.ErrUnexpectedEOF},
		{"custom read error", errors.New("connection reset by peer")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertStreamReadFailure(t, tc.cause)
		})
	}
}

func assertStreamReadFailure(t *testing.T, cause error) {
	t.Helper()
	var deltas []string
	res := DecodeStreamWithDelta(partialThenReadError(cause), func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	})
	if res.Status != StreamFailed {
		t.Fatalf("status = %v; want StreamFailed", res.Status)
	}
	if !errors.Is(res.Err, ErrStreamRead) {
		t.Fatalf("err = %v; want ErrStreamRead", res.Err)
	}
	if errors.Is(res.Err, ErrMalformed) || errors.Is(res.Err, ErrUnsupported) {
		t.Fatalf("err = %v; a read failure was classified as a payload error", res.Err)
	}
	if errors.Is(res.Err, ErrTruncated) || errors.Is(res.Err, ErrIncomplete) {
		t.Fatalf("err = %v; read failure changed truncated/incomplete semantics", res.Err)
	}
	if !errors.Is(res.Err, cause) {
		t.Fatalf("err = %v; cause identity %v was lost", res.Err, cause)
	}
	if len(deltas) != 1 || deltas[0] != "partial" {
		t.Fatalf("deltas = %q; want the already-decoded fragment [partial]", deltas)
	}
	if res.Response == nil || len(res.Response.Choices) != 1 || res.Response.Choices[0].Message.Content != "partial" {
		t.Fatalf("partial response = %+v; want the decoded partial content", res.Response)
	}
}

func TestDecodeStreamReadFailurePreservesContextCause(t *testing.T) {
	wrap := func(cause error) error { return fmt.Errorf("transport: %w", cause) }
	cases := []struct {
		name   string
		cause  error
		target error
	}{
		{"deadline exceeded", context.DeadlineExceeded, context.DeadlineExceeded},
		{"wrapped deadline exceeded", wrap(context.DeadlineExceeded), context.DeadlineExceeded},
		{"canceled", context.Canceled, context.Canceled},
		{"wrapped canceled", wrap(context.Canceled), context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := DecodeStream(partialThenReadError(tc.cause))
			if res.Status != StreamFailed {
				t.Fatalf("status = %v; want StreamFailed", res.Status)
			}
			if !errors.Is(res.Err, ErrStreamRead) || !errors.Is(res.Err, tc.target) {
				t.Fatalf("err = %v; want ErrStreamRead and %v", res.Err, tc.target)
			}
			if errors.Is(res.Err, ErrMalformed) {
				t.Fatalf("err = %v; context read failure classified as malformed", res.Err)
			}
		})
	}
}

func TestDecodeStreamTooLongLineRemainsMalformed(t *testing.T) {
	body := "data: " + strings.Repeat("a", maxStreamLineBytes+1) + "\n\n"
	res := DecodeStream(strings.NewReader(body))
	if res.Status != StreamFailed {
		t.Fatalf("status = %v; want StreamFailed", res.Status)
	}
	if !errors.Is(res.Err, ErrMalformed) {
		t.Fatalf("err = %v; want ErrMalformed", res.Err)
	}
	if errors.Is(res.Err, ErrStreamRead) {
		t.Fatalf("err = %v; an overlong SSE line must not be a reader/transport failure", res.Err)
	}
	if !strings.Contains(res.Err.Error(), "exceeds") {
		t.Fatalf("err = %q; want the line-bound diagnostic", res.Err)
	}
}

func TestDecodeStreamPayloadFailuresRemainNonTransport(t *testing.T) {
	cases := []struct {
		name string
		body string
		want error
	}{
		{"malformed SSE line", "not-an-sse-line\n\n", ErrMalformed},
		{"malformed JSON payload", sse("{"), ErrMalformed},
		{"unsupported chunk object", sse(`{"id":"x","object":"chat.completion","created":1,"model":"deepseek-flash"}`), ErrUnsupported},
		{"data after done", sse("[DONE]", "{}"), ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := DecodeStream(strings.NewReader(tc.body))
			if res.Status != StreamFailed {
				t.Fatalf("status = %v; want StreamFailed", res.Status)
			}
			if !errors.Is(res.Err, tc.want) {
				t.Fatalf("err = %v; want %v", res.Err, tc.want)
			}
			if errors.Is(res.Err, ErrStreamRead) {
				t.Fatalf("err = %v; a payload error became a transport read failure", res.Err)
			}
		})
	}
}
