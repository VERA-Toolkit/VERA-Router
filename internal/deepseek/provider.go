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

// Explicit thinking switch values. The switch is a legal option, not a global
// restriction: the current adaptation scope explicitly sends disabled rather
// than relying on the provider default.
const (
	ThinkingTypeEnabled  = "enabled"
	ThinkingTypeDisabled = "disabled"
)

// ThinkingDisabled returns the explicit thinking switch that turns the
// provider's default-on thinking mode off.
func ThinkingDisabled() *Thinking {
	return &Thinking{Type: ThinkingTypeDisabled}
}
