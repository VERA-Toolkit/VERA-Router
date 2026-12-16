// SPDX-License-Identifier: Apache-2.0

// Package deepseek encodes and decodes DeepSeek Chat Completions requests,
// responses, and Server-Sent Events streams. It is an internal codec: it does
// no HTTP I/O, reads no credentials, and exposes no path that could send a
// request to a provider.
package deepseek

// This file is the single adaptation point for provider-specific facts. The
// base URL, model identifier, and provider-specific request fields may only
// appear here.

const (
	// DefaultBaseURL is the provider root for OpenAI-compatible Chat
	// Completions. It is consumed by the authorized send layer that owns HTTP
	// I/O; this package only documents it and never dials it.
	DefaultBaseURL = "https://api.deepseek.com"

	// defaultModel is the model identifier the current adaptation scope
	// encodes requests for. It is unexported because no caller outside this
	// package needs it yet.
	defaultModel = "deepseek-flash"
)

// Explicit thinking switch values. Thinking is disabled unless a trusted host
// explicitly configures and sends enabled; the provider default is never
// relied on.
const (
	ThinkingTypeEnabled  = "enabled"
	ThinkingTypeDisabled = "disabled"
)

// ThinkingDisabled returns the explicit thinking switch that turns the
// provider's default-on thinking mode off.
func ThinkingDisabled() *Thinking {
	return &Thinking{Type: ThinkingTypeDisabled}
}

// ThinkingEnabled returns the explicit thinking switch. The matching effort is
// carried on Request.ReasoningEffort and is required by Request.Validate.
func ThinkingEnabled() *Thinking {
	return &Thinking{Type: ThinkingTypeEnabled}
}

// ValidReasoningEffort reports whether effort is one of the Router's accepted
// reasoning-effort values. It is the single allowlist for both codec and
// trusted configuration validation.
func ValidReasoningEffort(effort string) bool {
	return validReasoningEffort(effort)
}
