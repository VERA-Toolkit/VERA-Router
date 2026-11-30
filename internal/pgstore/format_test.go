// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"errors"
	"testing"
)

func TestConvertFormatVersion(t *testing.T) {
	tests := []struct {
		name    string
		raw     int
		want    FormatVersion
		wantErr bool
	}{
		{name: "current format", raw: 1, want: FormatV1},
		{name: "older format converts but is not accepted", raw: 0, want: FormatVersion(0)},
		{name: "newer format converts but is not accepted", raw: 2, want: FormatVersion(2)},
		{name: "unknown positive format converts but is not accepted", raw: 999, want: FormatVersion(999)},
		{name: "negative format rejected", raw: -1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ConvertFormatVersion(tt.raw)
			if tt.wantErr {
				if !errors.Is(err, ErrFormatMismatch) {
					t.Fatalf("ConvertFormatVersion(%d) error = %v; want ErrFormatMismatch", tt.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ConvertFormatVersion(%d) error = %v; want nil", tt.raw, err)
			}
			if got != tt.want {
				t.Fatalf("ConvertFormatVersion(%d) = %d; want %d", tt.raw, got, tt.want)
			}
		})
	}
}

func TestIsCompatible(t *testing.T) {
	tests := []struct {
		name string
		db   FormatVersion
		want bool
	}{
		{name: "current format accepted", db: FormatV1, want: true},
		{name: "older format rejected", db: FormatVersion(0), want: false},
		{name: "newer format rejected", db: FormatVersion(2), want: false},
		{name: "unknown format rejected", db: FormatVersion(999), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsCompatible(CurrentFormat, tt.db); got != tt.want {
				t.Fatalf("IsCompatible(%d, %d) = %v; want %v", CurrentFormat, tt.db, got, tt.want)
			}
		})
	}
}

func TestCompatibilityMatrix(t *testing.T) {
	c, ok := CompatibilityOf(CurrentFormat)
	if !ok {
		t.Fatalf("CompatibilityOf(%d) = not found; want a compatibility row", CurrentFormat)
	}
	if c.BinaryFormat != FormatV1 || c.MinDBFormat != FormatV1 || c.MaxDBFormat != FormatV1 {
		t.Fatalf("compatibility row = %+v; want binary %d accepting closed range [%d,%d]",
			c, FormatV1, FormatV1, FormatV1)
	}

	if _, ok := CompatibilityOf(FormatVersion(999)); ok {
		t.Fatal("CompatibilityOf(999) = ok; want no row for an unknown binary format")
	}
}
