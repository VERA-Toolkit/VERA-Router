// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// Sender is the provider seam. Exactly one production implementation performs
// provider HTTP I/O (HTTPSender); tests inject a deterministic fake so the
// managed chain, its configuration gate and its Stop behavior are repeatable
// without network or credentials.
type Sender interface {
	// Stream sends the given original request bytes verbatim, delivers each
	// assistant content fragment to onDelta, each raw reasoning fragment to
	// onReasoning and each raw tool-call fragment to onToolCall, and returns
	// the decoded result. Reasoning never travels through onDelta. Any callback
	// may be nil; a callback error aborts the read and is reported as
	// StreamFailed.
	Stream(ctx context.Context, originalRequest []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult
}

// Provider transport failure identities. Callers classify with errors.Is.
var (
	ErrProviderTransport   = errors.New("modelchain: provider transport failed")
	ErrProviderStatus      = errors.New("modelchain: provider returned an error status")
	ErrProviderContentType = errors.New("modelchain: provider response is not an event stream")
)

// maxProviderErrorBytes bounds how much of a non-stream provider response body
// is read for classification. The body is provider diagnostics; it is never
// echoed verbatim to the caller.
const maxProviderErrorBytes = 64 << 10

// HTTPSender is the one code path that performs provider HTTP I/O. It sends the
// bytes it is given without re-encoding or re-marshaling them, so the admitted
// original request is preserved.
type HTTPSender struct {
	baseURL string
	apiKey  string
	client  *http.Client
}

// NewHTTPSender returns the production provider sender for the fixed local
// configuration. The client has no timeout of its own: the call context (the
// managed call deadline or a Stop cancel) governs the request.
func NewHTTPSender(cfg Config) *HTTPSender {
	return &HTTPSender{
		baseURL: strings.TrimRight(cfg.BaseURL, "/"),
		apiKey:  cfg.APIKey,
		// A provider redirect is not followed: the credential is sent only to
		// the configured endpoint, never to a redirect target.
		client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

var _ Sender = (*HTTPSender)(nil)

// Stream implements Sender.
func (s *HTTPSender) Stream(ctx context.Context, originalRequest []byte, onDelta deepseek.DeltaFunc, onReasoning deepseek.ReasoningDeltaFunc, onToolCall deepseek.ToolCallFunc) *deepseek.StreamResult {
	if s == nil || s.apiKey == "" {
		return failedStream(fmt.Errorf("%w: sender is not configured", ErrConfiguration))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.baseURL+"/chat/completions", bytes.NewReader(originalRequest))
	if err != nil {
		return failedStream(fmt.Errorf("%w: build request: %w", ErrProviderTransport, err))
	}
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")

	resp, err := s.client.Do(req)
	if err != nil {
		// Keep the underlying cause (for example context.DeadlineExceeded or
		// context.Canceled before response headers arrive) reachable through
		// errors.Is while retaining the transport-failure identity.
		return failedStream(fmt.Errorf("%w: %w", ErrProviderTransport, err))
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProviderErrorBytes))
		return failedStream(providerStatusError(resp.StatusCode, body))
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), "text/event-stream") {
		return failedStream(fmt.Errorf("%w: %q", ErrProviderContentType, ct))
	}
	return deepseek.DecodeStreamWithReasoning(resp.Body, onDelta, onReasoning, onToolCall)
}

// providerStatusError classifies a non-200 provider response without echoing
// the body. When the body is a provider error envelope its own message is used
// because it is the actionable diagnostic; otherwise only the status is kept.
func providerStatusError(status int, body []byte) error {
	if _, err := deepseek.DecodeResponse(body); err != nil && errors.Is(err, deepseek.ErrProvider) {
		return fmt.Errorf("%w: status %d: %v", ErrProviderStatus, status, err)
	}
	return fmt.Errorf("%w: status %d", ErrProviderStatus, status)
}

func failedStream(err error) *deepseek.StreamResult {
	return &deepseek.StreamResult{Status: deepseek.StreamFailed, Err: err}
}
