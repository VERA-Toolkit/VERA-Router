// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"errors"
	"strings"
	"testing"
)

func envFrom(m map[string]string) func(string) string {
	return func(key string) string { return m[key] }
}

func validEnv() map[string]string {
	return map[string]string{
		EnvAPIKey:      testSecret,
		EnvModel:       "deepseek-flash",
		EnvPriceInput:  "500000",
		EnvPriceOutput: "2000000",
	}
}

func TestLoadConfigAcceptsCompleteFixedConfiguration(t *testing.T) {
	cfg, err := LoadConfig(envFrom(validEnv()))
	if err != nil {
		t.Fatalf("LoadConfig = %v; want nil", err)
	}
	if cfg.Model != "deepseek-flash" {
		t.Fatalf("model = %q", cfg.Model)
	}
	if cfg.BaseURL != "https://api.deepseek.com" {
		t.Fatalf("base URL = %q; want the provider default", cfg.BaseURL)
	}
	if cfg.PriceInputMicroUSDPerMillion != 500000 || cfg.PriceOutputMicroUSDPerMillion != 2000000 {
		t.Fatalf("prices = (%d,%d)", cfg.PriceInputMicroUSDPerMillion, cfg.PriceOutputMicroUSDPerMillion)
	}
	if cfg.APIKey != testSecret {
		t.Fatal("the configured key was not read")
	}
}

func TestLoadConfigRejectsEachMissingItem(t *testing.T) {
	for _, key := range []string{EnvAPIKey, EnvModel, EnvPriceInput, EnvPriceOutput} {
		t.Run(key, func(t *testing.T) {
			env := validEnv()
			delete(env, key)
			_, err := LoadConfig(envFrom(env))
			if !errors.Is(err, ErrConfiguration) {
				t.Fatalf("LoadConfig = %v; want ErrConfiguration", err)
			}
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Fatalf("LoadConfig = %v; want *ConfigError", err)
			}
			if len(cfgErr.Missing) != 1 || cfgErr.Missing[0] != key {
				t.Fatalf("missing = %v; want [%s]", cfgErr.Missing, key)
			}
			if strings.Contains(err.Error(), testSecret) {
				t.Fatal("the configuration error contains the configured credential")
			}
		})
	}
}

func TestLoadConfigRejectsInvalidPrices(t *testing.T) {
	for _, raw := range []string{"abc", "0", "-1", "999999999999999999999"} {
		t.Run(raw, func(t *testing.T) {
			env := validEnv()
			env[EnvPriceInput] = raw
			_, err := LoadConfig(envFrom(env))
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Fatalf("LoadConfig = %v; want *ConfigError", err)
			}
			if len(cfgErr.Invalid) != 1 || cfgErr.Invalid[0] != EnvPriceInput {
				t.Fatalf("invalid = %v; want [%s]", cfgErr.Invalid, EnvPriceInput)
			}
		})
	}
}

func TestLoadConfigRejectsInvalidBaseURL(t *testing.T) {
	for _, raw := range []string{"ftp://example.com", "example.com", "https://user:pass@example.com", "https://example.com/?q=1", "https://example.com/#frag"} {
		t.Run(raw, func(t *testing.T) {
			env := validEnv()
			env[EnvBaseURL] = raw
			_, err := LoadConfig(envFrom(env))
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Fatalf("LoadConfig = %v; want *ConfigError", err)
			}
			if len(cfgErr.Invalid) != 1 || cfgErr.Invalid[0] != EnvBaseURL {
				t.Fatalf("invalid = %v; want [%s]", cfgErr.Invalid, EnvBaseURL)
			}
		})
	}
}

func TestLoadConfigNilGetenvFailsClosed(t *testing.T) {
	_, err := LoadConfig(nil)
	if !errors.Is(err, ErrConfiguration) {
		t.Fatalf("LoadConfig(nil) = %v; want ErrConfiguration", err)
	}
}
