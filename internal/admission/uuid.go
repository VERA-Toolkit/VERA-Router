// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrUUID is the error identity for malformed call or receipt identifiers.
// Callers classify with errors.Is.
var ErrUUID = errors.New("admission: invalid uuid")

// newUUIDv4 returns a canonical lowercase hyphenated RFC 4122 UUID v4, using
// the platform CSPRNG for the random bits. It never returns an error on a
// functioning platform; the error is kept so callers can fail closed if the
// system entropy source is unavailable.
func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("admission: read random: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return formatUUID(b), nil
}

func formatUUID(b [16]byte) string {
	var buf [36]byte
	hex.Encode(buf[0:8], b[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], b[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], b[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], b[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], b[10:16])
	return string(buf[:])
}

// validUUIDv4 reports whether s is a canonical lowercase hyphenated UUID v4.
// It rejects uppercase, missing or misplaced hyphens, wrong version/variant
// nibbles, and any non-hex character. The wire contract requires this exact
// canonical form, so a caller-supplied UUID that is merely "UUID-shaped" is
// still rejected.
func validUUIDv4(s string) bool {
	if len(s) != 36 {
		return false
	}
	if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	var b [16]byte
	if !hexInto(b[0:4], s[0:8]) {
		return false
	}
	if !hexInto(b[4:6], s[9:13]) {
		return false
	}
	if !hexInto(b[6:8], s[14:18]) {
		return false
	}
	if !hexInto(b[8:10], s[19:23]) {
		return false
	}
	if !hexInto(b[10:16], s[24:36]) {
		return false
	}
	return b[6]>>4 == 4 && b[8]>>6 == 2 // version 4, variant 10xx
}

// hexInto decodes a lowercase hex string of exactly len(dst) bytes into dst.
func hexInto(dst []byte, s string) bool {
	if len(s) != 2*len(dst) {
		return false
	}
	for i := range dst {
		hi, okHi := hexNibble(s[2*i])
		lo, okLo := hexNibble(s[2*i+1])
		if !okHi || !okLo {
			return false
		}
		dst[i] = hi<<4 | lo
	}
	return true
}

// hexNibble decodes one lowercase hex digit.
func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	default:
		return 0, false
	}
}

// validateUUID returns s unchanged when it is in the canonical lowercase
// hyphenated UUID v4 form and an error otherwise. No coercion is performed:
// the wire only accepts the canonical form.
func validateUUID(s string) (string, error) {
	if !validUUIDv4(s) {
		return "", fmt.Errorf("%w: %q is not a canonical lowercase UUID v4", ErrUUID, s)
	}
	return s, nil
}
