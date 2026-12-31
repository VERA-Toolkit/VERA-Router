// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// FieldDiagnostic is bounded metadata about an unmodeled, non-null provider
// response field. It never carries the field's value: only its path, the byte
// length of the raw JSON value and a SHA-256 digest of that raw value.
type FieldDiagnostic struct {
	Path   string `json:"path"`
	Length int    `json:"length"`
	SHA256 string `json:"sha256"`
}

const (
	// maxFieldDiagnostics bounds how many unknown-field diagnostics one
	// response or stream may report.
	maxFieldDiagnostics = 16
	// maxDiagnosticPathBytes bounds one diagnostic path (JSON key names are
	// provider-controlled).
	maxDiagnosticPathBytes = 256
)

type diagnosticCollector struct {
	seen  map[string]struct{}
	items []FieldDiagnostic
}

func newDiagnosticCollector() *diagnosticCollector {
	return &diagnosticCollector{seen: make(map[string]struct{})}
}

// add records one unknown field. A JSON null carries no semantic value and is
// ignored; every other raw value is reduced to bounded metadata. Raw values are
// never retained.
func (c *diagnosticCollector) add(path string, raw json.RawMessage) {
	value := bytes.TrimSpace(raw)
	if len(value) == 0 || bytes.Equal(value, []byte("null")) {
		return
	}
	sum := sha256.Sum256(value)
	digest := hex.EncodeToString(sum[:])
	c.addItem(FieldDiagnostic{Path: boundDiagnosticPath(path), Length: len(value), SHA256: digest})
}

func (c *diagnosticCollector) addAll(items []FieldDiagnostic) {
	for _, item := range items {
		c.addItem(FieldDiagnostic{
			Path:   boundDiagnosticPath(item.Path),
			Length: item.Length,
			SHA256: item.SHA256,
		})
	}
}

func (c *diagnosticCollector) addItem(item FieldDiagnostic) {
	if len(c.items) >= maxFieldDiagnostics {
		return
	}
	key := item.Path + "\x00" + item.SHA256
	if _, ok := c.seen[key]; ok {
		return
	}
	c.seen[key] = struct{}{}
	c.items = append(c.items, item)
}

func boundDiagnosticPath(path string) string {
	if len(path) <= maxDiagnosticPathBytes {
		return path
	}
	return strings.ToValidUTF8(path[:maxDiagnosticPathBytes-3], "") + "..."
}

// fieldWalker inspects one known field's raw value for nested unknown fields.
// A nil walker means the field is a known leaf.
type fieldWalker func(raw json.RawMessage, path string, c *diagnosticCollector)

// walkKnownObject compares an object's keys with the known schema. Unknown
// non-null values become diagnostics; keys are visited in sorted order so the
// diagnostics are deterministic.
func walkKnownObject(raw json.RawMessage, path string, fields map[string]fieldWalker, c *diagnosticCollector) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return
	}
	keys := make([]string, 0, len(obj))
	for key := range obj {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := obj[key]
		child := diagnosticChildPath(path, key)
		walk, known := fields[key]
		if !known {
			c.add(child, value)
			continue
		}
		if walk != nil {
			walk(value, child, c)
		}
	}
}

// diagnosticChildPath renders one provider-controlled key into a diagnostic
// path. Ordinary identifier keys use dot notation; any other key is escaped as
// a JSON string in bracket notation so dots, brackets, control characters and
// whitespace cannot blur path structure.
func diagnosticChildPath(parent, key string) string {
	if isDiagnosticIdentifier(key) {
		return parent + "." + key
	}
	quoted, err := json.Marshal(key)
	if err != nil {
		quoted = []byte(`"?"`)
	}
	return parent + "[" + string(quoted) + "]"
}

func isDiagnosticIdentifier(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if isLetter || (i > 0 && isDigit) {
			continue
		}
		return false
	}
	return true
}

// walkOpenObject is walkKnownObject for the usage token-breakdown objects.
// Known keys keep their presence-bearing decoding, while unknown vendor
// breakdown keys (for example a new detail token counter) are tolerated and
// never reported as unsupported response fields. Top-level usage keys remain
// strict so provider server-tool usage cannot slip through.
func walkOpenObject(raw json.RawMessage, path string, fields map[string]fieldWalker, c *diagnosticCollector) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return
	}
	for key, value := range obj {
		walk, known := fields[key]
		if !known || walk == nil {
			continue
		}
		walk(value, diagnosticChildPath(path, key), c)
	}
}

func walkKnownArray(raw json.RawMessage, path string, elem fieldWalker, c *diagnosticCollector) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return
	}
	for i, item := range items {
		elem(item, fmt.Sprintf("%s[%d]", path, i), c)
	}
}

func walkResponseChoices(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownArray(raw, path, func(item json.RawMessage, p string, c *diagnosticCollector) {
		walkKnownObject(item, p, responseChoiceSchema, c)
	}, c)
}

func walkStreamChoices(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownArray(raw, path, func(item json.RawMessage, p string, c *diagnosticCollector) {
		walkKnownObject(item, p, streamChoiceSchema, c)
	}, c)
}

func walkResponseMessage(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownObject(raw, path, responseMessageSchema, c)
}

func walkStreamDelta(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownObject(raw, path, streamDeltaSchema, c)
}

func walkResponseToolCalls(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownArray(raw, path, func(item json.RawMessage, p string, c *diagnosticCollector) {
		walkKnownObject(item, p, responseToolCallSchema, c)
	}, c)
}

func walkStreamToolCalls(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownArray(raw, path, func(item json.RawMessage, p string, c *diagnosticCollector) {
		walkKnownObject(item, p, streamToolCallSchema, c)
	}, c)
}

func walkFunction(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownObject(raw, path, functionSchema, c)
}

func walkUsage(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkKnownObject(raw, path, usageSchema, c)
}

func walkPromptDetails(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkOpenObject(raw, path, promptDetailsSchema, c)
}

func walkCompletionDetails(raw json.RawMessage, path string, c *diagnosticCollector) {
	walkOpenObject(raw, path, completionDetailsSchema, c)
}

var functionSchema = map[string]fieldWalker{
	"name": nil, "arguments": nil,
}

var responseToolCallSchema = map[string]fieldWalker{
	"index": nil, "id": nil, "type": nil, "function": walkFunction,
}

var streamToolCallSchema = map[string]fieldWalker{
	"index": nil, "id": nil, "type": nil, "function": walkFunction,
}

var responseMessageSchema = map[string]fieldWalker{
	"role": nil, "content": nil, "reasoning_content": nil, "tool_calls": walkResponseToolCalls,
	"tool_call_id": nil,
}

var streamDeltaSchema = map[string]fieldWalker{
	"role": nil, "content": nil, "reasoning_content": nil, "tool_calls": walkStreamToolCalls,
}

var responseChoiceSchema = map[string]fieldWalker{
	"index": nil, "message": walkResponseMessage, "finish_reason": nil,
}

var streamChoiceSchema = map[string]fieldWalker{
	"index": nil, "delta": walkStreamDelta, "finish_reason": nil,
}

var promptDetailsSchema = map[string]fieldWalker{
	"cached_tokens": nil,
}

var completionDetailsSchema = map[string]fieldWalker{
	"reasoning_tokens": nil,
	"safety_tokens":    nil,
}

var usageSchema = map[string]fieldWalker{
	"prompt_tokens":             nil,
	"completion_tokens":         nil,
	"total_tokens":              nil,
	"prompt_tokens_details":     walkPromptDetails,
	"completion_tokens_details": walkCompletionDetails,
	"prompt_cache_hit_tokens":   nil,
	"prompt_cache_miss_tokens":  nil,
}

var responseSchema = map[string]fieldWalker{
	"id": nil, "object": nil, "created": nil, "model": nil, "system_fingerprint": nil,
	"choices": walkResponseChoices, "usage": walkUsage,
}

var streamChunkSchema = map[string]fieldWalker{
	"id": nil, "object": nil, "created": nil, "model": nil, "system_fingerprint": nil,
	"choices": walkStreamChoices, "usage": walkUsage,
}

func scanResponseDiagnostics(data []byte) []FieldDiagnostic {
	c := newDiagnosticCollector()
	walkKnownObject(data, "$", responseSchema, c)
	return c.items
}

func scanStreamChunkDiagnostics(data []byte) []FieldDiagnostic {
	c := newDiagnosticCollector()
	walkKnownObject(data, "$", streamChunkSchema, c)
	return c.items
}
