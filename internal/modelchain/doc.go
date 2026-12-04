// SPDX-License-Identifier: Apache-2.0

// Package modelchain is the development-only minimal real model chain behind
// the managed-call surface: after a call has been admitted (P1), it sends the
// admitted original request bytes to DeepSeek Chat Completions through the one
// managed Router entry, projects the provider stream as VERA-owned SSE events,
// and provides a minimal Stop that cancels an in-flight upstream request.
//
// It is deliberately partial. It performs no production subject/scope or
// ownership decision, no keyed request fingerprint, no generation/epoch
// control, no observe cursor/ack/terminal-fact persistence and no budget
// ledger. Provider content is projected, never relayed: the provider's raw SSE
// frames, credentials and error envelopes are not forwarded to the caller.
//
// The fixed local configuration is read from environment variables only. A
// missing credential, model or fixed local price rejects the affected action
// before any provider request is sent; a configured value never appears in an
// error, a response or a log line.
package modelchain
