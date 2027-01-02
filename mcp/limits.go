// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"unicode/utf8"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

// validInstructions reports whether server instructions satisfy the frozen
// MCP instructions bound: valid UTF-8 of at most contracts.MCPMaxInstructionsBytes
// bytes. This is the single router-side instructions validator: the discovery
// result validator rejects an oversized or malformed value once, and the same
// validated value is carried into the discovery response. The bound itself is
// owned by contracts, whose response validator applies the identical rule at
// the wire boundary.
func validInstructions(instructions string) bool {
	return len(instructions) <= contracts.MCPMaxInstructionsBytes && utf8.ValidString(instructions)
}
