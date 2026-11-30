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
	ErrProvider       = errors.New("deepseek: provider error")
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
// taken from the OpenAI-compatible shape only and has not been re-checked
// against the provider's current documentation; treat it as the known set,
// not a complete enumeration. Anything outside it is rejected as unsupported,
// never reported as success.
const (
	FinishReasonStop          = "stop"
	FinishReasonLength        = "length"
	FinishReasonToolCalls     = "tool_calls"
	FinishReasonContentFilter = "content_filter"
)

// Object values identifying the two response shapes.
const (
	ObjectCompletion      = "chat.completion"
	ObjectCompletionChunk = "chat.completion.chunk"
)

// Request is a whitelisted Chat Completions request: only fields declared here
// are ever encoded.
type Request struct {
	Model         string         `json:"model"`
	Messages      []Message      `json:"messages"`
	Tools         []Tool         `json:"tools,omitempty"`
	Stream        bool           `json:"stream,omitempty"`
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`
	Thinking      *Thinking      `json:"thinking,omitempty"`
}

// Message is one conversation turn.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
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
	ID       string       `json:"id"`
	Type     string       `json:"type"`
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
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   *Usage   `json:"usage,omitempty"`
}

// Choice is one completion candidate.
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// Usage reports token counts. A nil pointer means usage was not provided.
// Prompt cache hit/miss usage fields are not yet modeled by this package.
type Usage struct {
	PromptTokens        int                  `json:"prompt_tokens"`
	CompletionTokens    int                  `json:"completion_tokens"`
	TotalTokens         int                  `json:"total_tokens"`
	PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details,omitempty"`
}

// PromptTokensDetails reports the provider-documented prompt cache detail.
type PromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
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
	}
	for i := range r.Tools {
		if err := r.Tools[i].Validate(); err != nil {
			return fmt.Errorf("tools[%d]: %w", i, err)
		}
	}
	if r.Thinking != nil {
		if err := r.Thinking.Validate(); err != nil {
			return fmt.Errorf("thinking: %w", err)
		}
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
		return fmt.Errorf("%w: tool type %q", ErrUnsupported, t.Type)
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
	return oneOf(s, FinishReasonStop, FinishReasonLength, FinishReasonToolCalls, FinishReasonContentFilter)
}

func oneOf(s string, allowed ...string) bool {
	for _, a := range allowed {
		if s == a {
			return true
		}
	}
	return false
}
