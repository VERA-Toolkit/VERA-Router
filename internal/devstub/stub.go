// SPDX-License-Identifier: Apache-2.0

// Package devstub builds deterministic synthetic Chat Completions responses
// from the types in internal/deepseek.
//
// Everything this package returns is a stub: no provider is contacted, no
// model runs, and no measurement, latency, token usage or cost exists. Its only
// purpose is to prove that the request/response codec and the development
// wiring fit together. A stub response says nothing about provider
// availability, and it must never be used as evidence that a call can be
// served.
package devstub

import (
	"errors"
	"fmt"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// Markers that make a synthetic response obvious on the wire and in a log. They
// intentionally do not reuse the provider model identifier from
// internal/deepseek.
const (
	StubID      = "stub-synthetic-chat-completion"
	StubModel   = "stub-synthetic"
	StubContent = "synthetic stub response: no provider was called"
)

// ErrNilRequest reports a stub request with no decoded Chat Completions input.
var ErrNilRequest = errors.New("devstub: nil request")

// Chat returns a deterministic synthetic response for req.
//
// The response is complete and valid Chat Completions shape (assistant message,
// finish_reason=stop) so the codec can round-trip it, but every value is fixed:
// created is the Unix epoch, not a real time, and usage is nil because no
// provider token counts exist. req is validated, never relayed: the stub does
// not echo the caller's prompt.
func Chat(req *deepseek.Request) (*deepseek.Response, error) {
	if req == nil {
		return nil, ErrNilRequest
	}
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("devstub: %w", err)
	}
	return &deepseek.Response{
		ID:      StubID,
		Object:  deepseek.ObjectCompletion,
		Created: 0,
		Model:   StubModel,
		Choices: []deepseek.Choice{{
			Index: 0,
			Message: deepseek.Message{
				Role:    deepseek.RoleAssistant,
				Content: StubContent,
			},
			FinishReason: deepseek.FinishReasonStop,
		}},
		Usage: nil,
	}, nil
}
