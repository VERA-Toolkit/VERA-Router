// SPDX-License-Identifier: Apache-2.0

// Package router is the VERA-Router library root. The implemented areas are the
// explicit PostgreSQL schema maintenance and startup compatibility check
// (`internal/pgstore`), managed-call v1 start/lookup (`internal/admission`), and
// a development-only entry point (`cmd/vera-router-dev`). No authentication
// source, authorization decision, provider call, cost fact, observe/ack path or
// generation control is implemented yet.
package router
