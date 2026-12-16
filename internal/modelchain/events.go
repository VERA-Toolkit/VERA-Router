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
// events and carry no provider raw frames or credentials. Tool arguments are
// never assembled into a call here: they appear only as raw fragment strings on
// tool_call.delta.
const (
	EventCallStarted  = "call.started"
	EventContentDelta = "content.delta"
	// EventReasoningDelta carries one raw provider reasoning fragment. It is
	// an internal Router-to-Agent channel only: reasoning never rides on
	// content.delta and never appears in public Client events.
	EventReasoningDelta = "reasoning.delta"
	// EventToolCallDelta carries one provider tool-call fragment. It is a raw
	// fragment of the provider stream, projected without being parsed,
	// completed or executed; the caller decides what a complete proposal means.
	EventToolCallDelta   = "tool_call.delta"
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
	// codeUnsupportedResponseField is a bounded local failure: the provider
	// response carried non-null fields this Router does not model. It is never
	// reported as success, never a decode_error and never a fabricated
	// provider_error.
	codeUnsupportedResponseField = "unsupported_response_field"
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
// known about the upstream call and never imply settlement. The wire shape is
// the admission package's managed-call v1 knowledge object, reused here so the
// two entry points cannot drift.
type Knowledge = admission.KnowledgeJSON

func knowledgeAllUnknown() Knowledge {
	return admission.KnowledgeAllUnknown()
}

// Event is one projected model-chain event. It is encoded as one SSE frame by
// the handler; the JSON body is VERA-owned and never the provider payload.
type Event struct {
	Type string
	Call admission.Call
	// Delta carries one content fragment for EventContentDelta and one raw
	// reasoning fragment for EventReasoningDelta. The event type keeps the
	// two channels strictly disjoint.
	Delta string
	// ToolCallIndex, ToolCallID, ToolCallName and ToolCallArguments carry one
	// provider tool-call fragment for EventToolCallDelta. ID, name and
	// arguments are fragments as the provider sent them: an empty field means
	// this chunk carried no fragment for it. The Router never assembles a
	// complete tool call, never parses arguments and never executes a tool.
	ToolCallIndex     int
	ToolCallID        string
	ToolCallName      string
	ToolCallArguments string
	FinishReason      string
	Usage             *deepseek.Usage
	Knowledge         Knowledge
	Reason            string
	Code              string
	Message           string
	Estimate          *Estimate
	// ReasoningContent is the full final provider reasoning on call.completed
	// when thinking is enabled and the provider returned non-empty reasoning.
	// It is omitted on every other event and is never populated while thinking
	// is disabled.
	ReasoningContent  string
	RequestedModel    string
	ServedModel       string
	SystemFingerprint string
	// Diagnostics is bounded metadata (path, length, sha256) about response
	// fields this Router does not model. It never carries raw provider values.
	Diagnostics []deepseek.FieldDiagnostic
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
	Version           int                        `json:"version"`
	Type              string                     `json:"type"`
	Call              admission.CallJSON         `json:"call"`
	Delta             string                     `json:"delta,omitempty"`
	ToolCall          *toolCallJSON              `json:"tool_call,omitempty"`
	FinishReason      string                     `json:"finish_reason,omitempty"`
	Usage             *deepseek.Usage            `json:"usage,omitempty"`
	Knowledge         Knowledge                  `json:"knowledge"`
	Reason            string                     `json:"reason,omitempty"`
	Error             *admission.ErrorJSON       `json:"error,omitempty"`
	Estimate          *estimateJSON              `json:"local_price_estimate,omitempty"`
	ReasoningContent  string                     `json:"reasoning_content,omitempty"`
	RequestedModel    string                     `json:"requested_model,omitempty"`
	ServedModel       string                     `json:"served_model,omitempty"`
	SystemFingerprint string                     `json:"system_fingerprint,omitempty"`
	Diagnostics       []deepseek.FieldDiagnostic `json:"diagnostics,omitempty"`
}

// toolCallJSON is the minimal tool-call projection payload, frozen in this
// delta. The fields are provider fragments, not a completed call: index is
// always present, and id/name/arguments appear only when that chunk carried
// them. A consumer aggregates fragments by index and must not treat one
// fragment as a complete proposal.
type toolCallJSON struct {
	Index      int    `json:"index"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	Name       string `json:"name,omitempty"`
	Arguments  string `json:"arguments,omitempty"`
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

// MarshalJSON encodes the event with the version-1 envelope. It never contains
// the configured API key: failures carry only a bounded, single-line class
// message.
func (e Event) MarshalJSON() ([]byte, error) {
	out := eventJSON{
		Version:           1,
		Type:              e.Type,
		Call:              *admission.CallToJSON(e.Call),
		Delta:             e.Delta,
		FinishReason:      e.FinishReason,
		Usage:             e.Usage,
		Knowledge:         e.Knowledge,
		Reason:            e.Reason,
		ReasoningContent:  e.ReasoningContent,
		RequestedModel:    e.RequestedModel,
		ServedModel:       e.ServedModel,
		SystemFingerprint: e.SystemFingerprint,
		Diagnostics:       e.Diagnostics,
	}
	if e.Code != "" || e.Message != "" {
		out.Error = &admission.ErrorJSON{Code: e.Code, Message: e.Message}
	}
	if e.Type == EventToolCallDelta {
		out.ToolCall = &toolCallJSON{
			Index:      e.ToolCallIndex,
			ToolCallID: e.ToolCallID,
			Name:       e.ToolCallName,
			Arguments:  e.ToolCallArguments,
		}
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
