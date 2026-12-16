// SPDX-License-Identifier: Apache-2.0

package modelchain

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/VERA-Toolkit/VERA-Router/internal/deepseek"
)

// Environment variables that carry the fixed local model-chain configuration.
// There is no credentials file, no keyring and no in-repository default: a
// missing or invalid item makes the affected action fail closed before any
// provider I/O.
const (
	EnvAPIKey      = "VERA_ROUTER_DEEPSEEK_API_KEY"
	EnvModel       = "VERA_ROUTER_DEEPSEEK_MODEL"
	EnvBaseURL     = "VERA_ROUTER_DEEPSEEK_BASE_URL"
	EnvPriceInput  = "VERA_ROUTER_PRICE_INPUT_MICRO_USD_PER_MTOKEN"
	EnvPriceOutput = "VERA_ROUTER_PRICE_OUTPUT_MICRO_USD_PER_MTOKEN"
	// EnvThinking is the trusted capability policy: absent or "disabled" means
	// enabled-thinking requests are refused; "enabled" permits enabled requests
	// with a locally legal effort. Disabled requests stay legal for auxiliary
	// calls (title/summary) under both policies.
	EnvThinking = "VERA_ROUTER_DEEPSEEK_THINKING"
)

const (
	// microUSDPerMillion converts a price expressed in micro-USD per one
	// million tokens into an amount for a token count.
	microUSDPerMillion = 1_000_000

	// maxPriceMicroUSDPerMillion bounds a configured fixed local price so a
	// later estimate cannot overflow int64. 1e9 micro-USD per million tokens is
	// 1000 USD per million tokens, far above any real Chat price.
	maxPriceMicroUSDPerMillion = 1_000_000_000

	// maxEstimateTokens bounds the token counts used in a fixed-price estimate.
	// A provider cannot legitimately bill more tokens than this for one call,
	// and the bound keeps the integer estimate arithmetic overflow-free.
	maxEstimateTokens = 1_000_000_000
)

// ErrConfiguration reports that the fixed local model-chain configuration is
// absent or unusable. The affected action is rejected before any provider
// request is sent.
var ErrConfiguration = errors.New("modelchain: configuration unavailable")

// ConfigError names the configuration items that are missing or invalid. It
// never contains a configured value, so a credential cannot leak through an
// error, an HTTP response or a log line.
type ConfigError struct {
	// Missing lists the environment variable names that were absent or empty.
	Missing []string
	// Invalid lists the environment variable names whose values could not be
	// used. The values themselves are never included.
	Invalid []string
}

// Error implements error. Only environment variable names and their invalid
// state are reported.
func (e *ConfigError) Error() string {
	var parts []string
	if len(e.Missing) > 0 {
		parts = append(parts, "missing "+strings.Join(e.Missing, ", "))
	}
	if len(e.Invalid) > 0 {
		parts = append(parts, "invalid "+strings.Join(e.Invalid, ", "))
	}
	if len(parts) == 0 {
		return ErrConfiguration.Error()
	}
	return ErrConfiguration.Error() + ": " + strings.Join(parts, "; ")
}

// Unwrap makes errors.Is(err, ErrConfiguration) true.
func (e *ConfigError) Unwrap() error { return ErrConfiguration }

// Config is the fixed local configuration a provider dispatch needs. BaseURL
// and Model are provider facts kept here rather than spread across packages;
// the API key is a secret and is never logged, echoed or persisted.
type Config struct {
	BaseURL                       string
	Model                         string
	APIKey                        string
	PriceInputMicroUSDPerMillion  int64
	PriceOutputMicroUSDPerMillion int64
	// AllowThinking is the trusted host's capability gate. Its zero value keeps
	// the baseline behavior: only explicitly disabled thinking is dispatchable.
	// When true, enabled requests are admitted only with a legal low/high/max
	// effort carried by the trusted caller's request bytes; disabled auxiliary
	// requests remain legal. The Router never selects or alters the effort.
	AllowThinking bool
}

// LoadConfig reads the fixed local configuration through getenv (normally
// os.Getenv). It returns a fully usable configuration or an error that names
// only the missing/invalid variables; it never returns a partially usable
// configuration. BaseURL defaults to the provider root when unset.
func LoadConfig(getenv func(string) string) (Config, error) {
	if getenv == nil {
		return Config{}, &ConfigError{Missing: []string{EnvAPIKey, EnvModel, EnvPriceInput, EnvPriceOutput}}
	}

	var missing, invalid []string

	key := strings.TrimSpace(getenv(EnvAPIKey))
	if key == "" {
		missing = append(missing, EnvAPIKey)
	}

	model := strings.TrimSpace(getenv(EnvModel))
	if model == "" {
		missing = append(missing, EnvModel)
	}

	baseURL := strings.TrimSpace(getenv(EnvBaseURL))
	if baseURL == "" {
		baseURL = deepseek.DefaultBaseURL
	} else if err := validateBaseURL(baseURL); err != nil {
		invalid = append(invalid, EnvBaseURL)
	}

	inPrice, inState := parsePrice(getenv(EnvPriceInput))
	switch inState {
	case priceMissing:
		missing = append(missing, EnvPriceInput)
	case priceInvalid:
		invalid = append(invalid, EnvPriceInput)
	}
	outPrice, outState := parsePrice(getenv(EnvPriceOutput))
	switch outState {
	case priceMissing:
		missing = append(missing, EnvPriceOutput)
	case priceInvalid:
		invalid = append(invalid, EnvPriceOutput)
	}

	allowThinking, thinkingInvalid := parseThinkingPolicy(getenv)
	invalid = append(invalid, thinkingInvalid...)

	if len(missing) > 0 || len(invalid) > 0 {
		return Config{}, &ConfigError{Missing: missing, Invalid: invalid}
	}
	return Config{
		BaseURL:                       strings.TrimRight(baseURL, "/"),
		Model:                         model,
		APIKey:                        key,
		PriceInputMicroUSDPerMillion:  inPrice,
		PriceOutputMicroUSDPerMillion: outPrice,
		AllowThinking:                 allowThinking,
	}, nil
}

type priceState int

const (
	priceOK priceState = iota
	priceMissing
	priceInvalid
)

// parsePrice parses a positive integer micro-USD-per-million-token price. It
// distinguishes an absent value from an unusable one so the error can name the
// right environment variable, but it never echoes the value.
func parsePrice(raw string) (int64, priceState) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, priceMissing
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v <= 0 || v > maxPriceMicroUSDPerMillion {
		return 0, priceInvalid
	}
	return v, priceOK
}

// validateBaseURL accepts an absolute HTTP(S) provider root without userinfo,
// query or fragment. The provider endpoint is formed by appending the fixed
// Chat Completions path, so a base URL with a path prefix is allowed.
func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("base URL scheme must be http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("base URL has no host")
	}
	if u.User != nil {
		return fmt.Errorf("base URL must not carry userinfo")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("base URL must not carry a query or fragment")
	}
	return nil
}
