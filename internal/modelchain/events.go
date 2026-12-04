// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/VERA-Toolkit/VERA-Router/internal/admission"
	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// Event types of the VERA-owned projection. They are not the provider's SSE
// events and carry no provider raw frames, credentials or tool arguments.
const (
	EventCallStarted     = "call.started"
	EventContentDelta    = "content.delta"
	EventCallCompleted   = "call.completed"
	EventCallFailed      = "call.failed"
	EventCallInterrupted = "call.interrupted"
)

// Terminal error codes carried by call.failed. They identify the class of
// failure without relaying a provider envelope.
const (
	codeProviderError    = "provider_error"
	codeStreamTruncated  = "stream_truncated"
	codeStreamIncomplete = "stream_incomplete"
	codeDecodeError      = "decode_error"
	codeDeadlineExceeded = "deadline_exceeded"
	codeInternalError    = "internal_error"
)

// Knowledge axis values. They follow the managed-call v1 vocabulary: knowledge
// says what the Router can prove, never what the caller hopes happened.
const (
	knowledgeCommitted   = "committed"
	knowledgeStarted     = "started"
	knowledgeNotStarted  = "not_started"
	knowledgeOpen        = "open"
	knowledgeEnded       = "ended"
	knowledgeInterrupted = "interrupted"
	knowledgePending     = "pending"
	knowledgeUnknown     = "unknown"
)

const (
	availabilityAvailable = "available"
	availabilityUnknown   = "unknown"
)

// Knowledge is the four-axis managed-call knowledge carried by every event and
// stop response. p1 is the admission axis; dispatch/content/cost say what is
// known about the upstream call and never imply settlement.
type Knowledge struct {
	P1       string `json:"p1"`
	Dispatch string `json:"dispatch"`
	Content  string `json:"content"`
	Cost     string `json:"cost"`
}

func knowledgeAllUnknown() Knowledge {
	return Knowledge{P1: knowledgeUnknown, Dispatch: knowledgeUnknown, Content: knowledgeUnknown, Cost: knowledgeUnknown}
}

// Event is one projected model-chain event. It is encoded as one SSE frame by
// the handler; the JSON body is VERA-owned and never the provider payload.
type Event struct {
	Type         string
	Call         admission.Call
	Delta        string
	FinishReason string
	Usage        *deepseek.Usage
	Knowledge    Knowledge
	Reason       string
	Code         string
	Message      string
	Estimate     *Estimate
}

// Estimate is a local, clearly non-settled cost estimate derived from the
// provider's reported usage and the fixed local price. It is not a bill, not a
// reservation and not a confirmed cost fact.
type Estimate struct {
	Currency       string
	Unit           string
	InputTokens    int64
	OutputTokens   int64
	InputMicroUSD  int64
	OutputMicroUSD int64
	TotalMicroUSD  int64
	Basis          string
}

type eventJSON struct {
	Version      int             `json:"version"`
	Type         string          `json:"type"`
	Call         callJSON        `json:"call"`
	Delta        string          `json:"delta,omitempty"`
	FinishReason string          `json:"finish_reason,omitempty"`
	Usage        *deepseek.Usage `json:"usage,omitempty"`
	Knowledge    Knowledge       `json:"knowledge"`
	Reason       string          `json:"reason,omitempty"`
	Error        *errorJSON      `json:"error,omitempty"`
	Estimate     *estimateJSON   `json:"local_price_estimate,omitempty"`
}

type estimateJSON struct {
	Currency       string `json:"currency"`
	Unit           string `json:"unit"`
	InputTokens    int64  `json:"input_tokens"`
	OutputTokens   int64  `json:"output_tokens"`
	InputMicroUSD  int64  `json:"input_micro_usd"`
	OutputMicroUSD int64  `json:"output_micro_usd"`
	TotalMicroUSD  int64  `json:"total_micro_usd"`
	Basis          string `json:"basis"`
	Settled        bool   `json:"settled"`
}

type callJSON struct {
	Namespace  string `json:"namespace"`
	Generation string `json:"generation"`
	CallID     string `json:"call_id"`
}

func callToJSON(c admission.Call) callJSON {
	return callJSON{Namespace: c.Namespace, Generation: c.Generation, CallID: c.CallID}
}

type errorJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// MarshalJSON encodes the event with the version-1 envelope. It never contains
// the configured API key: failures carry only a bounded, single-line class
// message.
func (e Event) MarshalJSON() ([]byte, error) {
	out := eventJSON{
		Version:      1,
		Type:         e.Type,
		Call:         callToJSON(e.Call),
		Delta:        e.Delta,
		FinishReason: e.FinishReason,
		Usage:        e.Usage,
		Knowledge:    e.Knowledge,
		Reason:       e.Reason,
	}
	if e.Code != "" || e.Message != "" {
		out.Error = &errorJSON{Code: e.Code, Message: e.Message}
	}
	if e.Estimate != nil {
		out.Estimate = &estimateJSON{
			Currency:       e.Estimate.Currency,
			Unit:           e.Estimate.Unit,
			InputTokens:    e.Estimate.InputTokens,
			OutputTokens:   e.Estimate.OutputTokens,
			InputMicroUSD:  e.Estimate.InputMicroUSD,
			OutputMicroUSD: e.Estimate.OutputMicroUSD,
			TotalMicroUSD:  e.Estimate.TotalMicroUSD,
			Basis:          e.Estimate.Basis,
			Settled:        false,
		}
	}
	return json.Marshal(out)
}

// estimateUsage derives a fixed-price local estimate from provider usage. It
// returns nil when no usage was reported or the counts are not credible; the
// caller then reports cost as unknown instead of inventing an amount.
func estimateUsage(usage *deepseek.Usage, cfg Config) *Estimate {
	if usage == nil {
		return nil
	}
	in := int64(usage.PromptTokens)
	out := int64(usage.CompletionTokens)
	if in < 0 || out < 0 || in > maxEstimateTokens || out > maxEstimateTokens {
		return nil
	}
	inMicro := in * cfg.PriceInputMicroUSDPerMillion / microUSDPerMillion
	outMicro := out * cfg.PriceOutputMicroUSDPerMillion / microUSDPerMillion
	return &Estimate{
		Currency:       "USD",
		Unit:           "micro-USD",
		InputTokens:    in,
		OutputTokens:   out,
		InputMicroUSD:  inMicro,
		OutputMicroUSD: outMicro,
		TotalMicroUSD:  inMicro + outMicro,
		Basis:          "fixed-local-price, not a provider bill",
	}
}

// providerMessage reduces an arbitrary error to one bounded line. Provider
// errors are diagnostics, never credentials; the message is truncated, not
// classified as success.
func providerMessage(err error) string {
	if err == nil {
		return ""
	}
	s := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, err.Error())
	const maxMessageBytes = 512
	if len(s) > maxMessageBytes {
		s = s[:maxMessageBytes] + "..."
	}
	return s
}

// encodeSSE writes one event as an SSE frame. The event id is not part of this
// minimal slice: no replay/ack semantics are claimed.
func encodeSSE(e Event) ([]byte, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", e.Type, data)), nil
}
