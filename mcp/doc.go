// SPDX-License-Identifier: Apache-2.0

// Package mcp is the VERA-Router MCP gateway module. It speaks the pinned
// modern MCP protocol revision (2026-07-28) over stdio child processes and
// Streamable HTTP/TLS, exposes only the tools surface, and returns bounded
// neutral outcomes defined in VERA-Core contracts (MCPGateway).
//
// The module is disabled by default: Config.Enabled is false, and a disabled
// module answers every request with a refused/module_disabled outcome so the
// existing router surfaces are unchanged. Credentials are resolved only on
// the router side from non-secret credential references; they are injected
// into a stdio child through declared environment variables (empty inherited
// environment) or an HTTP Authorization header, and never appear in responses,
// errors or logs. Network-level egress enforcement is out of scope here: the
// module enforces caller-side routing constraints (approved origins) and TLS
// verification only.
package mcp
