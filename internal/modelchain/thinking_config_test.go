// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"errors"
	"strings"
	"testing"
)

func TestLoadConfigThinkingDefaultsToDisabled(t *testing.T) {
	cfg, err := LoadConfig(envFrom(validEnv()))
	if err != nil {
		t.Fatalf("LoadConfig = %v; want nil", err)
	}
	if cfg.AllowThinking {
		t.Fatal("AllowThinking = true; want the baseline default disabled")
	}
}

func TestLoadConfigThinkingPolicyValues(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"", false},
		{"disabled", false},
		{"enabled", true},
		{" enabled ", true},
	}
	for _, tc := range cases {
		t.Run("value_"+tc.raw, func(t *testing.T) {
			env := validEnv()
			if tc.raw != "" {
				env[EnvThinking] = tc.raw
			}
			cfg, err := LoadConfig(envFrom(env))
			if err != nil {
				t.Fatalf("LoadConfig = %v; want nil", err)
			}
			if cfg.AllowThinking != tc.want {
				t.Fatalf("AllowThinking = %v; want %v", cfg.AllowThinking, tc.want)
			}
		})
	}
}

func TestLoadConfigRejectsIllegalThinkingPolicy(t *testing.T) {
	for _, raw := range []string{"auto", "true", "maybe", "ENABLED", "low"} {
		t.Run(raw, func(t *testing.T) {
			env := validEnv()
			env[EnvThinking] = raw
			_, err := LoadConfig(envFrom(env))
			if !errors.Is(err, ErrConfiguration) {
				t.Fatalf("LoadConfig = %v; want ErrConfiguration", err)
			}
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Fatalf("LoadConfig = %v; want *ConfigError", err)
			}
			if strings.Join(cfgErr.Invalid, ",") != EnvThinking {
				t.Fatalf("invalid = %v; want [%s]", cfgErr.Invalid, EnvThinking)
			}
			if len(cfgErr.Missing) != 0 {
				t.Fatalf("missing = %v; want none", cfgErr.Missing)
			}
			if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), testSecret) {
				t.Fatalf("configuration error echoed a configured value: %q", err.Error())
			}
		})
	}
}
