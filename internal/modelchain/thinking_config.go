// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"strings"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// parseThinkingPolicy reads the trusted capability gate for enabled thinking.
// Absent or "disabled" keeps the baseline: only explicitly disabled requests
// are admitted. "enabled" permits enabled requests whose effort is one of
// low/high/max; the Router validates that effort but never selects or rewrites
// it. Any other value is a configuration error and the value is never echoed.
func parseThinkingPolicy(getenv func(string) string) (allowThinking bool, invalid []string) {
	switch strings.TrimSpace(getenv(EnvThinking)) {
	case "", deepseek.ThinkingTypeDisabled:
		return false, nil
	case deepseek.ThinkingTypeEnabled:
		return true, nil
	default:
		return false, []string{EnvThinking}
	}
}
