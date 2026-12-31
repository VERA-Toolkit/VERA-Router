// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Error identities. Callers classify with errors.Is, not error text.
var (
	ErrInvalidRequest = errors.New("deepseek: invalid request")
	ErrMalformed      = errors.New("deepseek: malformed payload")
	ErrUnsupported    = errors.New("deepseek: unsupported value")
	ErrTruncated      = errors.New("deepseek: stream truncated before [DONE]")
	ErrIncomplete     = errors.New("deepseek: stream ended with [DONE] but no finish_reason")
	// ErrStreamRead wraps an underlying reader failure while consuming an SSE
	// response body. It is a transport/read failure, not a malformed payload;
	// the cause is preserved for errors.Is (including context cancellation and
	// deadline expiry).
	ErrStreamRead = errors.New("deepseek: stream read failed")
	ErrProvider   = errors.New("deepseek: provider error")
)

// Message roles.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// ToolTypeFunction is the only tool type this codec supports.
const ToolTypeFunction = "function"

// Finish reasons in the standard OpenAI Chat Completions set. This list is
// taken from the OpenAI-compatible shape plus the two provider values this
// codec knows how to project as an explicit interruption. Anything outside it
// is rejected as unsupported, never reported as success.
const (
	FinishReasonStop                       = "stop"
	FinishReasonLength                     = "length"
	FinishReasonToolCalls                  = "tool_calls"
	FinishReasonContentFilter              = "content_filter"
	FinishReasonInsufficientSystemResource = "insufficient_system_resource"
	FinishReasonAborted                    = "aborted"
)

// Reasoning effort values accepted by this Router. The provider accepts a
// wider set; legality is enforced locally and never delegated to the provider.
const (
	ReasoningEffortLow  = "low"
	ReasoningEffortHigh = "high"
	ReasoningEffortMax  = "max"
)

// Object values identifying the two response shapes.
const (
	ObjectCompletion      = "chat.completion"
	ObjectCompletionChunk = "chat.completion.chunk"
)

// Request is a whitelisted Chat Completions request: only fields declared here
// are ever encoded.
type Request struct {
	Model           string         `json:"model"`
	Messages        []Message      `json:"messages"`
	Tools           []Tool         `json:"tools,omitempty"`
	Stream          bool           `json:"stream,omitempty"`
	StreamOptions   *StreamOptions `json:"stream_options,omitempty"`
	Thinking        *Thinking      `json:"thinking,omitempty"`
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
}

// Message is one conversation turn.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ReasoningContent is the provider's first-class assistant reasoning field,
	// separate from Content and ToolCalls. The pointer preserves field
	// presence: nil means the key was absent (never fabricated), while a
	// non-nil pointer to "" is an explicitly reported empty reasoning string.
	ReasoningContent *string    `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
}

// Tool declares a function tool available to the model.
type Tool struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

// FunctionDef names a function and optionally describes its JSON Schema
// parameters, carried through unparsed.
type FunctionDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// ToolCall is a complete tool invocation proposed by the model.
type ToolCall struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	// Index is the provider's non-stream response tool-call ordering field.
	// It is response-only: Request.Validate rejects it on request history, so
	// the request whitelist still extends only with reasoning_effort and
	// assistant reasoning_content.
	Index    *int         `json:"index,omitempty"`
	Function FunctionCall `json:"function"`
}

// FunctionCall names a function and carries its arguments as an unparsed JSON
// string. This package assembles fragments; it never parses or executes them.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Thinking is the provider-specific explicit thinking switch.
type Thinking struct {
	Type string `json:"type"`
}

// StreamOptions controls streaming extras, currently usage inclusion.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// Response is a non-streaming Chat Completions response.
type Response struct {
	ID                string   `json:"id"`
	Object            string   `json:"object"`
	Created           int64    `json:"created"`
	Model             string   `json:"model"`
	SystemFingerprint string   `json:"system_fingerprint,omitempty"`
	Choices           []Choice `json:"choices"`
	Usage             *Usage   `json:"usage,omitempty"`
	// Diagnostics reports bounded metadata about non-null response fields this
	// codec does not model. It never holds raw provider content and is not part
	// of the encoded response.
	Diagnostics []FieldDiagnostic `json:"-"`
}

// Choice is one completion candidate.
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// Usage reports token counts. Every count is optional: a nil pointer (omitted
// on the wire) means the provider did not report that value (unknown, never
// zero), while a non-nil pointer to zero is an explicit reported zero. A
// reported usage:{} object therefore carries three nil totals, not zeros.
// reasoning_tokens is a completion breakdown and is never added to
// CompletionTokens or TotalTokens.
type Usage struct {
	PromptTokens            *int64                   `json:"prompt_tokens,omitempty"`
	CompletionTokens        *int64                   `json:"completion_tokens,omitempty"`
	TotalTokens             *int64                   `json:"total_tokens,omitempty"`
	PromptTokensDetails     *PromptTokensDetails     `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details,omitempty"`
	PromptCacheHitTokens    *int64                   `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens   *int64                   `json:"prompt_cache_miss_tokens,omitempty"`
}

// PromptTokensDetails reports the provider-documented prompt cache detail.
type PromptTokensDetails struct {
	CachedTokens *int64 `json:"cached_tokens,omitempty"`
}

// CompletionTokensDetails reports the provider's completion token breakdown.
// SafetyTokens is an optional vendor-reported breakdown; like every other
// count, a nil pointer means the provider did not report it and is never
// added to CompletionTokens or TotalTokens.
type CompletionTokensDetails struct {
	ReasoningTokens *int64 `json:"reasoning_tokens,omitempty"`
	SafetyTokens    *int64 `json:"safety_tokens,omitempty"`
}

// ErrorObject is the provider error envelope body.
type ErrorObject struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
}

// Validate checks request invariants and enum values.
func (r *Request) Validate() error {
	if r == nil {
		return fmt.Errorf("%w: nil request", ErrInvalidRequest)
	}
	if r.Model == "" {
		return fmt.Errorf("%w: model is empty", ErrInvalidRequest)
	}
	if len(r.Messages) == 0 {
		return fmt.Errorf("%w: messages is empty", ErrInvalidRequest)
	}
	for i := range r.Messages {
		if err := r.Messages[i].Validate(); err != nil {
			return fmt.Errorf("messages[%d]: %w", i, err)
		}
		for j := range r.Messages[i].ToolCalls {
			if r.Messages[i].ToolCalls[j].Index != nil {
				return fmt.Errorf("%w: messages[%d].tool_calls[%d]: index is a response-only field", ErrInvalidRequest, i, j)
			}
		}
	}
	for i := range r.Tools {
		if err := r.Tools[i].Validate(); err != nil {
			return fmt.Errorf("tools[%d]: %w", i, err)
		}
	}
	if err := r.validateThinking(); err != nil {
		return err
	}
	return nil
}

// validateThinking enforces the locally narrowed thinking/effort contract:
// enabled requires one explicit low/high/max effort; disabled never carries
// effort; effort without a thinking switch is refused. The provider accepts
// more values than this; legality is never delegated to the provider.
func (r *Request) validateThinking() error {
	if r.Thinking == nil {
		return fmt.Errorf("%w: thinking switch is required", ErrInvalidRequest)
	}
	if err := r.Thinking.Validate(); err != nil {
		return fmt.Errorf("thinking: %w", err)
	}
	if r.Thinking.Type == ThinkingTypeDisabled {
		if r.ReasoningEffort != "" {
			return fmt.Errorf("%w: reasoning_effort must not be sent when thinking is disabled", ErrInvalidRequest)
		}
		for i := range r.Messages {
			if r.Messages[i].ReasoningContent != nil {
				return fmt.Errorf("%w: messages[%d]: reasoning_content must not be sent when thinking is disabled", ErrInvalidRequest, i)
			}
		}
		return nil
	}
	if r.ReasoningEffort == "" {
		return fmt.Errorf("%w: thinking enabled requires reasoning_effort", ErrInvalidRequest)
	}
	if !validReasoningEffort(r.ReasoningEffort) {
		return fmt.Errorf("%w: reasoning_effort %q", ErrUnsupported, r.ReasoningEffort)
	}
	return nil
}

// Validate checks a message's role and tool-call pairing.
func (m *Message) Validate() error {
	if !oneOf(m.Role, RoleSystem, RoleUser, RoleAssistant, RoleTool) {
		return fmt.Errorf("%w: role %q", ErrUnsupported, m.Role)
	}
	if m.Role == RoleTool && m.ToolCallID == "" {
		return fmt.Errorf("%w: tool message missing tool_call_id", ErrInvalidRequest)
	}
	if m.ReasoningContent != nil && m.Role != RoleAssistant {
		return fmt.Errorf("%w: reasoning_content is only valid on assistant messages", ErrInvalidRequest)
	}
	for i := range m.ToolCalls {
		if err := m.ToolCalls[i].Validate(); err != nil {
			return fmt.Errorf("tool_calls[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate checks a function tool declaration.
func (t *Tool) Validate() error {
	if t.Type != ToolTypeFunction {
		return fmt.Errorf("%w: tool type %q is not a host function tool", ErrUnsupported, t.Type)
	}
	if t.Function.Name == "" {
		return fmt.Errorf("%w: tool function name empty", ErrInvalidRequest)
	}
	return nil
}

// Validate checks a complete tool call.
func (c *ToolCall) Validate() error {
	if c.ID == "" {
		return fmt.Errorf("%w: tool call id empty", ErrInvalidRequest)
	}
	if c.Type != ToolTypeFunction {
		return fmt.Errorf("%w: tool call type %q", ErrUnsupported, c.Type)
	}
	if c.Function.Name == "" {
		return fmt.Errorf("%w: tool call function name empty", ErrInvalidRequest)
	}
	return nil
}

// Validate checks the thinking switch value.
func (t *Thinking) Validate() error {
	if !oneOf(t.Type, ThinkingTypeEnabled, ThinkingTypeDisabled) {
		return fmt.Errorf("%w: thinking type %q", ErrUnsupported, t.Type)
	}
	return nil
}

// Validate checks a decoded response's shape and enum values.
func (r *Response) Validate() error {
	if r == nil {
		return fmt.Errorf("%w: nil response", ErrMalformed)
	}
	if r.Object != ObjectCompletion {
		return fmt.Errorf("%w: object %q", ErrUnsupported, r.Object)
	}
	if len(r.Choices) == 0 {
		return fmt.Errorf("%w: response has no choices", ErrMalformed)
	}
	for i := range r.Choices {
		if err := r.Choices[i].Validate(); err != nil {
			return fmt.Errorf("choices[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate checks one response choice. finish_reason is a completion-semantic
// enum: an unknown value is rejected, never reported as success.
func (c *Choice) Validate() error {
	if err := c.Message.Validate(); err != nil {
		return err
	}
	if c.Message.Role != RoleAssistant {
		return fmt.Errorf("%w: response role %q", ErrUnsupported, c.Message.Role)
	}
	if !validFinishReason(c.FinishReason) {
		return fmt.Errorf("%w: finish_reason %q", ErrUnsupported, c.FinishReason)
	}
	return nil
}

func validFinishReason(s string) bool {
	return oneOf(s, FinishReasonStop, FinishReasonLength, FinishReasonToolCalls, FinishReasonContentFilter,
		FinishReasonInsufficientSystemResource, FinishReasonAborted)
}

func validReasoningEffort(s string) bool {
	return oneOf(s, ReasoningEffortLow, ReasoningEffortHigh, ReasoningEffortMax)
}

func oneOf(s string, allowed ...string) bool {
	for _, a := range allowed {
		if s == a {
			return true
		}
	}
	return false
}
