// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// maxStreamLineBytes bounds a single SSE line; longer lines are rejected.
const maxStreamLineBytes = 1 << 20

// maxChoicesPerResponse bounds the choice index an SSE chunk may reference.
// The index drives collection growth, so an unbounded value would let a
// provider force a huge allocation from a tiny payload. This codec never asks
// for more than the default single choice, so this is generous headroom.
const maxChoicesPerResponse = 8

// maxToolCallsPerChoice bounds the tool call index within one choice for the
// same reason as maxChoicesPerResponse.
const maxToolCallsPerChoice = 256

// StreamStatus classifies the terminal outcome of a decoded stream. Completed
// with Response.Usage == nil means the stream finished and reported no usage
// (usage=null); Truncated means it ended without [DONE]; Incomplete means it
// ended with [DONE] but no finish_reason; Failed means a provider error event,
// a local decode failure, or a read failure while consuming the response body.
// DeltaFunc receives one assistant content fragment as it is decoded. It is
// called in stream order while the underlying reader is still being consumed,
// so returning an error aborts the read; the returned StreamResult is then
// StreamFailed with that error. The full assembled Response is only
// authoritative when the status is StreamCompleted.
type DeltaFunc func(delta string) error

// ReasoningDeltaFunc receives one assistant reasoning fragment as it is decoded,
// in stream order, while the underlying reader is still being consumed.
// Returning an error aborts the read and is reported as StreamFailed. Reasoning
// fragments never travel through DeltaFunc or the content delta channel.
type ReasoningDeltaFunc func(delta string) error

// ToolCallDelta is one provider tool-call fragment in stream order. ID, Type,
// Name and Arguments are the raw fragments carried by this chunk; any of them
// may be empty. The codec never parses, completes or executes arguments: a
// caller receives fragments and decides what a complete proposal means.
type ToolCallDelta struct {
	Index     int
	ID        string
	Type      string
	Name      string
	Arguments string
}

// ToolCallFunc receives one provider tool-call fragment in stream order.
// Returning an error aborts the read and is reported as StreamFailed.
type ToolCallFunc func(toolCall ToolCallDelta) error

type StreamStatus int

const (
	StreamCompleted StreamStatus = iota
	StreamTruncated
	StreamIncomplete
	StreamFailed
)

// StreamResult is the outcome of DecodeStream. Response is authoritative only
// when Status is StreamCompleted.
type StreamResult struct {
	Status      StreamStatus
	Response    *Response
	Err         error
	Diagnostics []FieldDiagnostic
}

// DecodeStream reads an SSE stream of Chat Completions chunks and assembles
// them into one Response. Argument fragments are concatenated by tool call
// index without being parsed or executed; a partial JSON fragment never
// becomes a completed call.
//
// DecodeStreamWithDelta is DecodeStream plus a per-fragment content callback.
// DecodeStreamWithCallbacks adds a per-fragment tool-call callback. A non-nil
// callback error aborts the stream and is reported as StreamFailed; the
// callback observes raw fragments, never usage, provider errors or a parsed
// tool argument.
func DecodeStreamWithDelta(r io.Reader, onDelta DeltaFunc) *StreamResult {
	return decodeStream(r, onDelta, nil, nil)
}

// DecodeStreamWithCallbacks is DecodeStreamWithDelta plus a per-fragment
// tool-call callback. Either callback may be nil.
func DecodeStreamWithCallbacks(r io.Reader, onDelta DeltaFunc, onToolCall ToolCallFunc) *StreamResult {
	return decodeStream(r, onDelta, nil, onToolCall)
}

// DecodeStreamWithReasoning is DecodeStreamWithCallbacks plus an independent
// per-fragment reasoning callback. Reasoning fragments are also accumulated into
// Response.Choices[].Message.ReasoningContent; either callback may be nil.
func DecodeStreamWithReasoning(r io.Reader, onDelta DeltaFunc, onReasoning ReasoningDeltaFunc, onToolCall ToolCallFunc) *StreamResult {
	return decodeStream(r, onDelta, onReasoning, onToolCall)
}

// DecodeStream assembles an SSE stream of Chat Completions chunks into one
// response.
func DecodeStream(r io.Reader) *StreamResult {
	return decodeStream(r, nil, nil, nil)
}

func decodeStream(r io.Reader, onDelta DeltaFunc, onReasoning ReasoningDeltaFunc, onToolCall ToolCallFunc) *StreamResult {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxStreamLineBytes)
	a := newAssembler()
	a.onDelta = onDelta
	a.onReasoning = onReasoning
	a.onToolCall = onToolCall
	var data []string

	flush := func() error {
		if len(data) == 0 {
			return nil
		}
		payload := strings.Join(data, "\n")
		data = nil
		return a.feed(payload)
	}

	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if err := flush(); err != nil {
				return a.fail(err)
			}
		case strings.HasPrefix(line, ":"):
			// SSE comment.
		case strings.HasPrefix(line, "data:"):
			v := strings.TrimPrefix(line, "data:")
			v = strings.TrimPrefix(v, " ")
			data = append(data, v)
		case hasSSEField(line):
			// Recognized SSE field without chat payload.
		default:
			return a.fail(fmt.Errorf("%w: malformed SSE line", ErrMalformed))
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return a.fail(fmt.Errorf("%w: SSE line exceeds %d bytes", ErrMalformed, maxStreamLineBytes))
		}
		// The provider's response body could not be read to completion. That is
		// a transport/read failure, never a payload format error; keep the
		// cause so context cancellation and deadline expiry remain visible.
		return a.fail(fmt.Errorf("%w: read stream: %w", ErrStreamRead, err))
	}
	if err := flush(); err != nil {
		return a.fail(err)
	}
	return a.result()
}

func hasSSEField(line string) bool {
	for _, f := range []string{"event:", "id:", "retry:"} {
		if strings.HasPrefix(line, f) {
			return true
		}
	}
	return false
}

type assembler struct {
	id                string
	created           int64
	model             string
	systemFingerprint string
	choices           []*choiceBuilder
	usage             *Usage
	diag              *diagnosticCollector
	done              bool
	failed            error
	onDelta           DeltaFunc
	onReasoning       ReasoningDeltaFunc
	onToolCall        ToolCallFunc
}

type choiceBuilder struct {
	index         int
	role          string
	content       strings.Builder
	reasoning     strings.Builder
	reasoningSeen bool
	tools         []*toolCallBuilder
	finishReason  string
	touched       bool
}

type toolCallBuilder struct {
	index   int
	id      string
	typ     string
	name    string
	args    strings.Builder
	touched bool
}

func newAssembler() *assembler { return &assembler{diag: newDiagnosticCollector()} }

func (a *assembler) fail(err error) *StreamResult {
	a.failed = err
	return a.result()
}

func (a *assembler) result() *StreamResult {
	res := &StreamResult{Response: a.build()}
	res.Diagnostics = res.Response.Diagnostics
	switch {
	case a.failed != nil:
		res.Status = StreamFailed
		res.Err = a.failed
	case a.done:
		if a.hasFinishReason() {
			res.Status = StreamCompleted
		} else {
			res.Status = StreamIncomplete
			res.Err = ErrIncomplete
		}
	default:
		res.Status = StreamTruncated
		res.Err = ErrTruncated
	}
	return res
}

// hasFinishReason reports whether every touched choice received a
// finish_reason. A stream that reaches [DONE] without one is incomplete.
func (a *assembler) hasFinishReason() bool {
	saw := false
	for _, cb := range a.choices {
		if !cb.touched {
			continue
		}
		saw = true
		if cb.finishReason == "" {
			return false
		}
	}
	return saw
}

func (a *assembler) feed(payload string) error {
	if a.done {
		return fmt.Errorf("%w: data after [DONE]", ErrMalformed)
	}
	if payload == "[DONE]" {
		a.done = true
		return nil
	}
	if err := providerError([]byte(payload)); err != nil {
		return err
	}
	var ch streamChunk
	if err := unmarshal([]byte(payload), &ch); err != nil {
		return err
	}
	if ch.Object != ObjectCompletionChunk {
		return fmt.Errorf("%w: object %q", ErrUnsupported, ch.Object)
	}
	a.diag.addAll(scanStreamChunkDiagnostics([]byte(payload)))
	return a.merge(&ch)
}

func (a *assembler) merge(ch *streamChunk) error {
	if a.id == "" {
		a.id = ch.ID
	}
	if a.model == "" {
		a.model = ch.Model
	}
	if a.systemFingerprint == "" {
		a.systemFingerprint = ch.SystemFingerprint
	}
	if a.created == 0 {
		a.created = ch.Created
	}
	if ch.Usage != nil {
		a.usage = ch.Usage
	}
	for _, cc := range ch.Choices {
		cb, err := a.choice(cc.Index)
		if err != nil {
			return err
		}
		if cc.FinishReason != nil && !validFinishReason(*cc.FinishReason) {
			return fmt.Errorf("%w: finish_reason %q", ErrUnsupported, *cc.FinishReason)
		}
		if cc.Delta.Role != "" && cc.Delta.Role != RoleAssistant {
			return fmt.Errorf("%w: delta role %q", ErrUnsupported, cc.Delta.Role)
		}
		cb.touched = true
		if err := mergeField(&cb.role, cc.Delta.Role, "choice role"); err != nil {
			return err
		}
		if cc.Delta.ReasoningContent != nil {
			cb.reasoningSeen = true
			cb.reasoning.WriteString(*cc.Delta.ReasoningContent)
		}
		if cc.Delta.ReasoningContent != nil && *cc.Delta.ReasoningContent != "" && a.onReasoning != nil {
			if err := a.onReasoning(*cc.Delta.ReasoningContent); err != nil {
				return err
			}
		}
		cb.content.WriteString(cc.Delta.Content)
		if cc.Delta.Content != "" && a.onDelta != nil {
			if err := a.onDelta(cc.Delta.Content); err != nil {
				return err
			}
		}
		for _, tc := range cc.Delta.ToolCalls {
			// The VERA projection has no choice dimension: the Router requests
			// exactly one completion candidate. A tool call on any other choice
			// is refused rather than silently merged into the single-choice
			// projection.
			if cc.Index != 0 {
				return fmt.Errorf("%w: tool call on choice index %d in a single-choice projection", ErrUnsupported, cc.Index)
			}
			if err := cb.mergeToolCall(tc); err != nil {
				return err
			}
			if a.onToolCall != nil {
				if err := a.onToolCall(ToolCallDelta{
					Index:     tc.Index,
					ID:        tc.ID,
					Type:      tc.Type,
					Name:      tc.Function.Name,
					Arguments: tc.Function.Arguments,
				}); err != nil {
					return err
				}
			}
		}
		if cc.FinishReason != nil {
			if err := mergeField(&cb.finishReason, *cc.FinishReason, "finish_reason"); err != nil {
				return err
			}
		}
	}
	return nil
}

// mergeField sets dst from val once; a later different value is malformed.
func mergeField(dst *string, val, what string) error {
	if val == "" {
		return nil
	}
	if *dst == "" {
		*dst = val
		return nil
	}
	if *dst != val {
		return fmt.Errorf("%w: %s changed mid-stream", ErrMalformed, what)
	}
	return nil
}

func (a *assembler) choice(idx int) (*choiceBuilder, error) {
	if idx < 0 {
		return nil, fmt.Errorf("%w: negative choice index", ErrMalformed)
	}
	if idx >= maxChoicesPerResponse {
		return nil, fmt.Errorf("%w: choice index %d exceeds limit %d",
			ErrMalformed, idx, maxChoicesPerResponse)
	}
	for len(a.choices) <= idx {
		a.choices = append(a.choices, &choiceBuilder{index: len(a.choices)})
	}
	return a.choices[idx], nil
}

func (cb *choiceBuilder) mergeToolCall(tc streamToolCall) error {
	if tc.Index < 0 {
		return fmt.Errorf("%w: negative tool call index", ErrMalformed)
	}
	if tc.Index >= maxToolCallsPerChoice {
		return fmt.Errorf("%w: tool call index %d exceeds limit %d",
			ErrMalformed, tc.Index, maxToolCallsPerChoice)
	}
	if tc.Type != "" && tc.Type != ToolTypeFunction {
		return fmt.Errorf("%w: tool call type %q", ErrUnsupported, tc.Type)
	}
	for len(cb.tools) <= tc.Index {
		cb.tools = append(cb.tools, &toolCallBuilder{index: len(cb.tools)})
	}
	tb := cb.tools[tc.Index]
	tb.touched = true
	if err := mergeField(&tb.id, tc.ID, "tool call id"); err != nil {
		return err
	}
	if err := mergeField(&tb.typ, tc.Type, "tool call type"); err != nil {
		return err
	}
	if err := mergeField(&tb.name, tc.Function.Name, "tool call name"); err != nil {
		return err
	}
	tb.args.WriteString(tc.Function.Arguments)
	return nil
}

func (a *assembler) build() *Response {
	resp := &Response{
		ID:                a.id,
		Object:            ObjectCompletion,
		Created:           a.created,
		Model:             a.model,
		SystemFingerprint: a.systemFingerprint,
		Usage:             a.usage,
	}
	if len(a.diag.items) > 0 {
		resp.Diagnostics = append([]FieldDiagnostic(nil), a.diag.items...)
	}
	for _, cb := range a.choices {
		if !cb.touched {
			continue
		}
		msg := Message{Role: cb.role, Content: cb.content.String()}
		if cb.reasoningSeen {
			reasoning := cb.reasoning.String()
			msg.ReasoningContent = &reasoning
		}
		for _, tb := range cb.tools {
			if !tb.touched {
				continue
			}
			index := tb.index
			msg.ToolCalls = append(msg.ToolCalls, ToolCall{
				ID:       tb.id,
				Type:     tb.typ,
				Index:    &index,
				Function: FunctionCall{Name: tb.name, Arguments: tb.args.String()},
			})
		}
		resp.Choices = append(resp.Choices, Choice{
			Index:        cb.index,
			Message:      msg,
			FinishReason: cb.finishReason,
		})
	}
	return resp
}

// streamChunk is one SSE data payload.
type streamChunk struct {
	ID                string              `json:"id"`
	Object            string              `json:"object"`
	Created           int64               `json:"created"`
	Model             string              `json:"model"`
	SystemFingerprint string              `json:"system_fingerprint,omitempty"`
	Choices           []streamChunkChoice `json:"choices"`
	Usage             *Usage              `json:"usage"`
}

type streamChunkChoice struct {
	Index        int         `json:"index"`
	Delta        streamDelta `json:"delta"`
	FinishReason *string     `json:"finish_reason"`
}

type streamDelta struct {
	Role             string           `json:"role,omitempty"`
	Content          string           `json:"content,omitempty"`
	ReasoningContent *string          `json:"reasoning_content,omitempty"`
	ToolCalls        []streamToolCall `json:"tool_calls,omitempty"`
}

type streamToolCall struct {
	Index    int            `json:"index"`
	ID       string         `json:"id,omitempty"`
	Type     string         `json:"type,omitempty"`
	Function streamFunction `json:"function,omitempty"`
}

type streamFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}
