// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

func TestParseMCPMode(t *testing.T) {
	enabled, err := parseMCPMode("")
	if err != nil || enabled {
		t.Fatalf("default mode = %v, %v; want false, nil", enabled, err)
	}
	enabled, err = parseMCPMode("off")
	if err != nil || enabled {
		t.Fatalf("off mode = %v, %v; want false, nil", enabled, err)
	}
	enabled, err = parseMCPMode("on")
	if err != nil || !enabled {
		t.Fatalf("on mode = %v, %v; want true, nil", enabled, err)
	}
	if _, err := parseMCPMode("yes"); err == nil {
		t.Fatalf("invalid mode accepted")
	}
}
