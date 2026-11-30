// SPDX-License-Identifier: Apache-2.0

package pgstore

import "fmt"

// FormatVersion identifies the on-disk Router persistence format. It is
// persisted in router.schema_migrations alongside each migration version so a
// binary can refuse a database whose format it cannot operate against before
// touching individual tables.
type FormatVersion int

// FormatV1 is the only Router persistence format this binary creates. The
// integer value is persisted and must never be renumbered.
const FormatV1 FormatVersion = 1

// CurrentFormat is the Router persistence format this binary writes and
// requires at startup.
const CurrentFormat = FormatV1

// ConvertFormatVersion is the single conversion point from the raw format
// integer read out of router.schema_migrations into a typed FormatVersion.
// Negative values cannot be valid format identifiers and are rejected.
// Compatibility of a non-negative value is decided by IsCompatible, not by
// this conversion: converting does not imply that the format is accepted.
func ConvertFormatVersion(raw int) (FormatVersion, error) {
	if raw < 0 {
		return 0, fmt.Errorf("%w: negative format %d", ErrFormatMismatch, raw)
	}
	return FormatVersion(raw), nil
}

// FormatCompatibility is one row of the Router persistence compatibility
// matrix. It declares the closed range of database format versions that a
// binary format can operate against.
type FormatCompatibility struct {
	BinaryFormat FormatVersion
	MinDBFormat  FormatVersion
	MaxDBFormat  FormatVersion
}

// compatibilityMatrix maps each binary format to the database format range it
// accepts. Ranges are closed intervals; a database format outside the range is
// refused, never silently upgraded or downgraded.
var compatibilityMatrix = []FormatCompatibility{
	{BinaryFormat: FormatV1, MinDBFormat: FormatV1, MaxDBFormat: FormatV1},
}

// CompatibilityOf returns the database format range accepted by binaryFormat.
func CompatibilityOf(binaryFormat FormatVersion) (FormatCompatibility, bool) {
	for _, c := range compatibilityMatrix {
		if c.BinaryFormat == binaryFormat {
			return c, true
		}
	}
	return FormatCompatibility{}, false
}

// IsCompatible reports whether dbFormat is within the closed range accepted by
// binaryFormat.
func IsCompatible(binaryFormat, dbFormat FormatVersion) bool {
	c, ok := CompatibilityOf(binaryFormat)
	if !ok {
		return false
	}
	return dbFormat >= c.MinDBFormat && dbFormat <= c.MaxDBFormat
}
