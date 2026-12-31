// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

const stdioTestSecretToken = "synthetic-router-token-EXAMPLE"

const testSchemeTLS = "https"

func testEndpoint(scheme, rest string) string { return scheme + ":" + "//" + rest }

func stdioSecrets(mode string) SecretResolverFunc {
	if mode == "" {
		mode = "normal"
	}
	return func(ref string) (string, bool) {
		switch ref {
		case "helper-flag":
			return "1", true
		case "token-ref":
			return stdioTestSecretToken, true
		case "mode-ref":
			return mode, true
		}
		return "", false
	}
}

func stdioConfig(mode string) Config {
	return Config{
		Enabled: true,
		Targets: []ServerTarget{{
			ServerID: "fixture", Version: "v1", Transport: contracts.MCPTransportStdio,
			Command: os.Args[0], Args: []string{"-test.run=^TestMCPStdioHelperProcess$"},
			CredentialEnv: map[string]string{
				"VERA_MCP_STDIO_HELPER": "helper-flag",
				"MCP_TEST_TOKEN":        "token-ref",
				"MCP_TEST_MODE":         "mode-ref",
			},
		}},
		Secrets: stdioSecrets(mode),
	}
}

func newStdioModule(t *testing.T, mode string) *Module {
	t.Helper()
	mod, err := New(stdioConfig(mode))
	if err != nil {
		t.Fatalf("new module: %v", err)
	}
	t.Cleanup(func() { _ = mod.Close() })
	return mod
}

func discoverStdio(ctx context.Context, mod *Module) contracts.MCPDiscoveryResponse {
	return mustDiscover(context.Background(), nil, mod)
}

func mustDiscover(ctx context.Context, t *testing.T, mod *Module) contracts.MCPDiscoveryResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := mod.Discover(ctx, contracts.MCPDiscoveryRequest{ServerID: "fixture", Version: "v1"})
	if t != nil && err != nil {
		t.Fatalf("discover error: %v", err)
	}
	if err := resp.Validate(); err != nil && t != nil {
		t.Fatalf("discover response invalid: %v (%+v)", err, resp)
	}
	return resp
}

func callStdio(ctx context.Context, t *testing.T, mod *Module, tool string, args json.RawMessage, timeoutMillis int) contracts.MCPCallResponse {
	if ctx == nil {
		ctx = context.Background()
	}
	resp, err := mod.Call(ctx, contracts.MCPCallRequest{
		ServerID: "fixture", Version: "v1", ToolName: tool,
		Arguments: args, TimeoutMillis: timeoutMillis,
	})
	if t != nil && err != nil {
		t.Fatalf("call %s error: %v", tool, err)
	}
	if t != nil {
		if err := resp.Validate(); err != nil {
			t.Fatalf("call %s response invalid: %v (%+v)", tool, err, resp)
		}
	}
	return resp
}

func TestModuleDisabledByDefaultAndClosed(t *testing.T) {
	mod, err := New(Config{})
	if err != nil {
		t.Fatalf("new disabled module: %v", err)
	}
	disc, err := mod.Discover(context.Background(), contracts.MCPDiscoveryRequest{ServerID: "s", Version: "v1"})
	if err != nil {
		t.Fatalf("disabled discover error: %v", err)
	}
	if disc.Status != contracts.MCPStatusRefused || disc.ErrorCode != contracts.MCPErrorModuleDisabled {
		t.Fatalf("disabled discover = %+v, want refused/module_disabled", disc)
	}
	if err := disc.Validate(); err != nil {
		t.Fatalf("disabled discover response invalid: %v", err)
	}
	call, err := mod.Call(context.Background(), contracts.MCPCallRequest{ServerID: "s", Version: "v1", ToolName: "tool"})
	if err != nil {
		t.Fatalf("disabled call error: %v", err)
	}
	if call.Status != contracts.MCPStatusRefused || call.ErrorCode != contracts.MCPErrorModuleDisabled {
		t.Fatalf("disabled call = %+v, want refused/module_disabled", call)
	}
	invalidDisc, err := mod.Discover(context.Background(), contracts.MCPDiscoveryRequest{ServerID: " ", Version: "v1"})
	if err != nil {
		t.Fatalf("disabled invalid discover error: %v", err)
	}
	if invalidDisc.Status != contracts.MCPStatusRefused || invalidDisc.ErrorCode != contracts.MCPErrorInvalidRequest {
		t.Fatalf("disabled invalid discover = %+v, want refused/invalid_request", invalidDisc)
	}
	if err := invalidDisc.Validate(); err != nil {
		t.Fatalf("disabled invalid discover response invalid: %v", err)
	}
	invalidCall, err := mod.Call(context.Background(), contracts.MCPCallRequest{ServerID: "s", Version: "v1", ToolName: "bad tool"})
	if err != nil {
		t.Fatalf("disabled invalid call error: %v", err)
	}
	if invalidCall.Status != contracts.MCPStatusRefused || invalidCall.ErrorCode != contracts.MCPErrorInvalidRequest {
		t.Fatalf("disabled invalid call = %+v, want refused/invalid_request", invalidCall)
	}
	if err := invalidCall.Validate(); err != nil {
		t.Fatalf("disabled invalid call response invalid: %v", err)
	}
	if err := mod.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := mod.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if _, err := mod.Discover(context.Background(), contracts.MCPDiscoveryRequest{ServerID: "s", Version: "v1"}); !errors.Is(err, ErrModuleClosed) {
		t.Fatalf("discover after close error = %v, want ErrModuleClosed", err)
	}
	if _, err := mod.Call(context.Background(), contracts.MCPCallRequest{ServerID: "s", Version: "v1", ToolName: "tool"}); !errors.Is(err, ErrModuleClosed) {
		t.Fatalf("call after close error = %v, want ErrModuleClosed", err)
	}
}

func TestNewConfigValidation(t *testing.T) {
	bad := []Config{
		{MaxConcurrentCalls: -1},
		{MaxConcurrentCalls: contracts.MCPMaxConcurrentCalls + 1},
		{Targets: []ServerTarget{{ServerID: "", Version: "v1", Transport: contracts.MCPTransportStdio, Command: "x"}}},
		{Targets: []ServerTarget{{ServerID: "s", Version: "v1", Transport: contracts.MCPTransportKind("other")}}},
		{Targets: []ServerTarget{{ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStdio}}},
		{Targets: []ServerTarget{{ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStdio, Command: "x", CredentialEnv: map[string]string{"BAD-NAME": "ref"}}}},
		{Targets: []ServerTarget{{ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP, Endpoint: testEndpoint(testSchemeTLS, "example.test/mcp")}, {ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP, Endpoint: testEndpoint(testSchemeTLS, "example.test/mcp")}}},
		{Targets: []ServerTarget{{ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP, Endpoint: testEndpoint("http", "example.test/mcp")}}},
		{Targets: []ServerTarget{{ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP, Endpoint: testEndpoint("ftp", "example.test/mcp")}}},
		{Targets: []ServerTarget{{ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP, Endpoint: "/relative"}}},
	}
	for i, cfg := range bad {
		if _, err := New(cfg); err == nil {
			t.Fatalf("bad config[%d] accepted", i)
		}
	}
	if _, err := New(Config{AllowLoopbackPlaintext: true, Targets: []ServerTarget{{
		ServerID: "s", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP, Endpoint: testEndpoint("http", "127.0.0.1:9999/mcp"),
	}}}); err != nil {
		t.Fatalf("explicit loopback plaintext dev target rejected: %v", err)
	}
}

func TestStdioDiscoverAndCall(t *testing.T) {
	mod := newStdioModule(t, "")
	disc := mustDiscover(context.Background(), t, mod)
	if disc.Status != contracts.MCPStatusOK || disc.ProtocolVersion != contracts.MCPProtocolVersion {
		t.Fatalf("discover = %+v", disc)
	}
	if disc.ServerName != "fixture-stdio" || disc.ServerVersion != "1.0.0" || disc.Instructions != "synthetic stdio fixture" {
		t.Fatalf("discover identity = %+v", disc)
	}
	if len(disc.Tools) != 9 {
		t.Fatalf("tools = %d, want 9 (paged)", len(disc.Tools))
	}
	names := make(map[string]bool)
	for _, tool := range disc.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"echo", "env_report", "fail_tool", "slow", "big_response", "badjson", "input_required", "rpc_error", "noop"} {
		if !names[want] {
			t.Fatalf("missing discovered tool %q", want)
		}
	}

	echo := callStdio(context.Background(), t, mod, "echo", json.RawMessage(`{"q":"x"}`), 0)
	if echo.Status != contracts.MCPStatusOK || echo.IsError || !strings.Contains(string(echo.Result), "echo-ok") {
		t.Fatalf("echo call = %+v", echo)
	}
	failed := callStdio(context.Background(), t, mod, "fail_tool", nil, 0)
	if failed.Status != contracts.MCPStatusOK || !failed.IsError {
		t.Fatalf("fail_tool call = %+v, want ok/is_error", failed)
	}
}

func TestStdioCredentialsAndEnvironmentInjection(t *testing.T) {
	t.Setenv("VERA_MCP_HOST_SENTINEL", "synthetic-host-sentinel")
	mod := newStdioModule(t, "")
	resp := callStdio(context.Background(), t, mod, "env_report", nil, 0)
	if resp.Status != contracts.MCPStatusOK {
		t.Fatalf("env_report = %+v", resp)
	}
	if strings.Contains(string(resp.Result), stdioTestSecretToken) {
		t.Fatalf("secret token leaked into call result")
	}
	text := string(resp.Result)
	if !strings.Contains(text, `\"has_token\":true`) {
		t.Fatalf("declared credential was not injected: %s", text)
	}
	if !strings.Contains(text, `\"has_sentinel\":false`) {
		t.Fatalf("un-declared host environment leaked into child: %s", text)
	}

	// Missing declared credential refuses before spawning the child.
	cfg := stdioConfig("")
	cfg.Targets[0].CredentialEnv["MCP_OTHER"] = "missing-ref"
	bad, err := New(cfg)
	if err != nil {
		t.Fatalf("new module missing credential config: %v", err)
	}
	t.Cleanup(func() { _ = bad.Close() })
	disc := mustDiscover(context.Background(), t, bad)
	if disc.Status != contracts.MCPStatusRefused || disc.ErrorCode != contracts.MCPErrorCredentialMissing {
		t.Fatalf("missing credential discover = %+v, want refused/credential_missing", disc)
	}
}

func TestStdioTimeoutsCancelAndUnknown(t *testing.T) {
	mod := newStdioModule(t, "")

	timedOut := callStdio(context.Background(), t, mod, "slow", nil, contracts.MCPMinCallTimeoutMillis)
	if timedOut.Status != contracts.MCPStatusUnknown || timedOut.ErrorCode != contracts.MCPErrorTimeout {
		t.Fatalf("timeout call = %+v, want unknown/timeout", timedOut)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	cancelled := callStdio(ctx, t, mod, "slow", nil, 0)
	if cancelled.Status != contracts.MCPStatusCancelled || cancelled.ErrorCode != contracts.MCPErrorCancelled {
		t.Fatalf("cancelled call = %+v, want cancelled/cancelled", cancelled)
	}

	big := callStdio(context.Background(), t, mod, "big_response", nil, 0)
	if big.Status != contracts.MCPStatusUnknown || big.ErrorCode != contracts.MCPErrorResponseTooLarge {
		t.Fatalf("big response call = %+v, want unknown/response_too_large", big)
	}

	badJSON := callStdio(context.Background(), t, mod, "badjson", nil, 0)
	if badJSON.Status != contracts.MCPStatusUnknown || badJSON.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("bad json call = %+v, want unknown/protocol_error", badJSON)
	}

	inputRequired := callStdio(context.Background(), t, mod, "input_required", nil, 0)
	if inputRequired.Status != contracts.MCPStatusRefused || inputRequired.ErrorCode != contracts.MCPErrorUnsupportedCapability {
		t.Fatalf("input_required call = %+v, want refused/unsupported_capability", inputRequired)
	}

	rpcErr := callStdio(context.Background(), t, mod, "rpc_error", nil, 0)
	if rpcErr.Status != contracts.MCPStatusRefused || rpcErr.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("rpc error call = %+v, want refused/protocol_error", rpcErr)
	}

	if got := callStdio(context.Background(), t, mod, "unknown_tool", nil, 0); got.Status != contracts.MCPStatusRefused {
		t.Fatalf("unknown tool call = %+v, want refused", got)
	}
}

func TestStdioDiscoverAndCallRefusals(t *testing.T) {
	disabledVersion := newStdioModule(t, "unsupported_version")
	if got := mustDiscover(context.Background(), t, disabledVersion); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorUnsupportedProtocolVersion {
		t.Fatalf("unsupported version discover = %+v", got)
	}
	if got := callStdio(context.Background(), t, disabledVersion, "echo", nil, 0); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorUnsupportedProtocolVersion {
		t.Fatalf("unsupported version call = %+v", got)
	}

	noCapabilities := newStdioModule(t, "no_tools_capability")
	if got := mustDiscover(context.Background(), t, noCapabilities); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorUnsupportedCapability {
		t.Fatalf("missing tools capability discover = %+v", got)
	}

	tooManyPages := newStdioModule(t, "too_many_pages")
	if got := mustDiscover(context.Background(), t, tooManyPages); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorTooManyPages {
		t.Fatalf("too many pages discover = %+v", got)
	}
	tooManyTools := newStdioModule(t, "too_many_tools")
	if got := mustDiscover(context.Background(), t, tooManyTools); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorTooManyTools {
		t.Fatalf("too many tools discover = %+v", got)
	}
	duplicateTool := newStdioModule(t, "duplicate_tool_name")
	if got := mustDiscover(context.Background(), t, duplicateTool); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("duplicate tool discover = %+v", got)
	}
	repeatedCursor := newStdioModule(t, "repeated_cursor")
	if got := mustDiscover(context.Background(), t, repeatedCursor); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("repeated cursor discover = %+v", got)
	}
	invalidDescriptor := newStdioModule(t, "invalid_descriptor")
	if got := mustDiscover(context.Background(), t, invalidDescriptor); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("invalid descriptor discover = %+v", got)
	}
	instructionsLarge := newStdioModule(t, "instructions_too_large")
	if got := mustDiscover(context.Background(), t, instructionsLarge); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorResponseTooLarge {
		t.Fatalf("instructions too large discover = %+v", got)
	}

	badDiscover := newStdioModule(t, "bad_discover_json")
	if got := mustDiscover(context.Background(), t, badDiscover); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("bad discover json = %+v", got)
	}

	mod := newStdioModule(t, "")
	invalid, err := mod.Discover(context.Background(), contracts.MCPDiscoveryRequest{ServerID: " ", Version: "v1"})
	if err != nil {
		t.Fatalf("invalid discover error: %v", err)
	}
	if invalid.Status != contracts.MCPStatusRefused || invalid.ErrorCode != contracts.MCPErrorInvalidRequest {
		t.Fatalf("invalid discover = %+v", invalid)
	}
	if err := invalid.Validate(); err != nil {
		t.Fatalf("invalid_request discovery response invalid: %v", err)
	}
	if unknown, err := mod.Discover(context.Background(), contracts.MCPDiscoveryRequest{ServerID: "nope", Version: "v1"}); err != nil || unknown.ErrorCode != contracts.MCPErrorServerUnknown {
		t.Fatalf("unknown server discover = %+v err %v", unknown, err)
	}
	invalidCall, err := mod.Call(context.Background(), contracts.MCPCallRequest{ServerID: "fixture", Version: "v1", ToolName: "echo", Arguments: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatalf("invalid call error: %v", err)
	}
	if invalidCall.ErrorCode != contracts.MCPErrorInvalidRequest {
		t.Fatalf("invalid call = %+v", invalidCall)
	}

	cfg := stdioConfig("")
	cfg.Targets[0].Command = "definitely-not-a-real-binary-vera-router-test"
	unavailable, err := New(cfg)
	if err != nil {
		t.Fatalf("new unavailable module: %v", err)
	}
	t.Cleanup(func() { _ = unavailable.Close() })
	if got := mustDiscover(context.Background(), t, unavailable); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorServerUnavailable {
		t.Fatalf("unavailable discover = %+v", got)
	}
	if got := callStdio(context.Background(), t, unavailable, "echo", nil, 0); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorServerUnavailable {
		t.Fatalf("unavailable call = %+v", got)
	}
}

func TestStdioPerCallTimeoutOverride(t *testing.T) {
	mod := newStdioModule(t, "")
	within := callStdio(context.Background(), t, mod, "slow", nil, 5000)
	if within.Status != contracts.MCPStatusOK {
		t.Fatalf("slow call with 5s override = %+v, want ok", within)
	}
	timedOut := callStdio(context.Background(), t, mod, "slow", nil, 1000)
	if timedOut.Status != contracts.MCPStatusUnknown || timedOut.ErrorCode != contracts.MCPErrorTimeout {
		t.Fatalf("slow call with 1s timeout = %+v, want unknown/timeout", timedOut)
	}
}

func TestEncodeRequestTooLargeMapsToInvalidRequest(t *testing.T) {
	params := json.RawMessage(`{"x":"` + strings.Repeat("a", contracts.MCPMaxMessageBytes+1) + `"}`)
	_, err := encodeRPCRequest("id-1", "tools/call", params)
	if !errors.Is(err, errRequestTooLarge) {
		t.Fatalf("encode large request error = %v, want errRequestTooLarge", err)
	}
	for _, isCall := range []bool{true, false} {
		status, code := outcomeFor(err, isCall)
		if status != contracts.MCPStatusRefused || code != contracts.MCPErrorInvalidRequest {
			t.Fatalf("outcomeFor(errRequestTooLarge, %v) = %v/%v, want refused/invalid_request", isCall, status, code)
		}
	}
}
