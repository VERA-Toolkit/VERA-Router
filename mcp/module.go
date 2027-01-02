// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

// ErrModuleClosed is returned when the gateway can no longer be consulted
// after Close. Deterministic refusals and outcomes are encoded in responses.
var ErrModuleClosed = errors.New("mcp: module closed")

// SecretResolver resolves a non-secret credential reference to its secret
// value. The value never leaves the router-side transport injection path.
type SecretResolver interface {
	Resolve(ref string) (string, bool)
}

// SecretResolverFunc adapts a function to SecretResolver.
type SecretResolverFunc func(ref string) (string, bool)

// Resolve implements SecretResolver.
func (f SecretResolverFunc) Resolve(ref string) (string, bool) {
	if f == nil {
		return "", false
	}
	return f(ref)
}

// ServerTarget is one reviewed MCP server release configuration injected by
// the composition root. Credential values are never part of this config; only
// non-secret references are stored.
type ServerTarget struct {
	ServerID string
	Version  string

	// Transport is stdio or streamable_http.
	Transport contracts.MCPTransportKind

	// stdio fields: absolute command, arguments (never secrets) and the
	// declared credential environment mapping env-var-name -> credential_ref.
	Command       string
	Args          []string
	CredentialEnv map[string]string

	// streamable HTTP fields: absolute endpoint URL and the credential_ref for
	// the static bearer token.
	Endpoint           string
	TokenCredentialRef string
}

// Config configures a Module. Enabled is the default-off feature flag; a
// disabled module refuses every request with module_disabled.
type Config struct {
	Enabled                bool
	Targets                []ServerTarget
	Secrets                SecretResolver
	TLSRootCAs             *x509.CertPool
	AllowLoopbackPlaintext bool
	MaxConcurrentCalls     int
}

type resolvedTarget struct {
	ServerTarget
	endpoint *url.URL
	origin   string
}

// Module implements contracts.MCPGateway. It is safe for concurrent use.
type Module struct {
	enabled                bool
	targets                map[string]resolvedTarget
	secrets                SecretResolver
	rootCAs                *x509.CertPool
	allowLoopbackPlaintext bool
	sem                    chan struct{}
	closed                 atomic.Bool
	closeOnce              sync.Once
}

var _ contracts.MCPGateway = (*Module)(nil)

func targetKey(serverID, version string) string { return serverID + "\x00" + version }

// New validates the configuration and builds a module. It performs no network
// or process side effects. When Enabled is false the module is a failing-closed
// stub that refuses every request.
func New(cfg Config) (*Module, error) {
	maxCalls := cfg.MaxConcurrentCalls
	if maxCalls == 0 {
		maxCalls = contracts.MCPMaxConcurrentCalls
	}
	if maxCalls < 0 || maxCalls > contracts.MCPMaxConcurrentCalls {
		return nil, fmt.Errorf("mcp: MaxConcurrentCalls must be within 1..%d", contracts.MCPMaxConcurrentCalls)
	}
	m := &Module{
		enabled:                cfg.Enabled,
		targets:                make(map[string]resolvedTarget, len(cfg.Targets)),
		secrets:                cfg.Secrets,
		rootCAs:                cfg.TLSRootCAs,
		allowLoopbackPlaintext: cfg.AllowLoopbackPlaintext,
		sem:                    make(chan struct{}, maxCalls),
	}
	for _, target := range cfg.Targets {
		resolved, err := resolveTarget(target, cfg.AllowLoopbackPlaintext)
		if err != nil {
			return nil, err
		}
		key := targetKey(target.ServerID, target.Version)
		if _, exists := m.targets[key]; exists {
			return nil, fmt.Errorf("mcp: duplicate target %q", target.ServerID+"/"+target.Version)
		}
		m.targets[key] = resolved
	}
	return m, nil
}

func resolveTarget(target ServerTarget, allowLoopbackPlaintext bool) (resolvedTarget, error) {
	out := resolvedTarget{ServerTarget: target}
	if strings.TrimSpace(target.ServerID) == "" || strings.TrimSpace(target.Version) == "" {
		return out, errors.New("mcp: target server_id and version are required")
	}
	if !target.Transport.Valid() {
		return out, fmt.Errorf("mcp: target %q/%q has unknown transport", target.ServerID, target.Version)
	}
	switch target.Transport {
	case contracts.MCPTransportStdio:
		if strings.TrimSpace(target.Command) == "" {
			return out, fmt.Errorf("mcp: stdio target %q/%q requires a command", target.ServerID, target.Version)
		}
		for envName := range target.CredentialEnv {
			if !validEnvName(envName) {
				return out, fmt.Errorf("mcp: target %q/%q has invalid credential env name", target.ServerID, target.Version)
			}
		}
	case contracts.MCPTransportStreamableHTTP:
		u, err := url.Parse(target.Endpoint)
		if err != nil || !u.IsAbs() || u.Host == "" || u.User != nil {
			return out, fmt.Errorf("mcp: http target %q/%q requires an absolute endpoint URL", target.ServerID, target.Version)
		}
		loopback := isLoopbackHost(u.Hostname())
		switch u.Scheme {
		case "https":
		case "http":
			if !(allowLoopbackPlaintext && loopback) {
				return out, fmt.Errorf("mcp: http target %q/%q must use https", target.ServerID, target.Version)
			}
		default:
			return out, fmt.Errorf("mcp: http target %q/%q has unsupported scheme", target.ServerID, target.Version)
		}
		out.endpoint = u
		out.origin = u.Scheme + "://" + u.Host
	}
	return out, nil
}

func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type rpcClient interface {
	call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, *rpcError, error)
	close() error
}

// Discover runs server/discover and the bounded tools/list pagination for one
// pinned server release.
func (m *Module) Discover(ctx context.Context, req contracts.MCPDiscoveryRequest) (contracts.MCPDiscoveryResponse, error) {
	resp := contracts.MCPDiscoveryResponse{ServerID: req.ServerID, Version: req.Version}
	if m.closed.Load() {
		return contracts.MCPDiscoveryResponse{}, ErrModuleClosed
	}
	target, refusal, ok := m.precheckDiscovery(req, resp)
	if !ok {
		return refusal, nil
	}
	discCtx, cancel := context.WithTimeout(ctx, contracts.MCPDefaultCallTimeout())
	defer cancel()
	release, refusal, ok := m.acquireDiscoverySlot(discCtx, resp)
	if !ok {
		return refusal, nil
	}
	defer release()
	client, status, code := m.openClient(discCtx, target, req.Constraints)
	if client == nil {
		return refusalDiscoveryStatus(resp, status, code), nil
	}
	defer client.close()
	refusal, ok = fillDiscoverServer(discCtx, client, &resp)
	if !ok {
		return refusal, nil
	}
	tools, refusal, ok := listDiscoveredTools(discCtx, client, resp)
	if !ok {
		return refusal, nil
	}
	resp.Status = contracts.MCPStatusOK
	resp.Tools = tools
	if err := resp.Validate(); err != nil {
		return refusalDiscovery(resp, contracts.MCPErrorProtocolError), nil
	}
	return resp, nil
}

// precheckDiscovery validates the request and resolves the pinned target
// before any network work.
func (m *Module) precheckDiscovery(req contracts.MCPDiscoveryRequest, resp contracts.MCPDiscoveryResponse) (resolvedTarget, contracts.MCPDiscoveryResponse, bool) {
	if err := req.Validate(); err != nil {
		return resolvedTarget{}, refusalDiscovery(resp, contracts.MCPErrorInvalidRequest), false
	}
	if !m.enabled {
		return resolvedTarget{}, refusalDiscovery(resp, contracts.MCPErrorModuleDisabled), false
	}
	target, ok := m.targets[targetKey(req.ServerID, req.Version)]
	if !ok {
		return resolvedTarget{}, refusalDiscovery(resp, contracts.MCPErrorServerUnknown), false
	}
	return target, contracts.MCPDiscoveryResponse{}, true
}

// acquireDiscoverySlot takes one discovery concurrency slot, returning its
// release function on success.
func (m *Module) acquireDiscoverySlot(ctx context.Context, resp contracts.MCPDiscoveryResponse) (func(), contracts.MCPDiscoveryResponse, bool) {
	select {
	case m.sem <- struct{}{}:
		return func() { <-m.sem }, contracts.MCPDiscoveryResponse{}, true
	case <-ctx.Done():
		status, code := outcomeFor(ctx.Err(), false)
		return nil, refusalDiscoveryStatus(resp, status, code), false
	}
}

// fillDiscoverServer runs server/discover and fills the response metadata.
func fillDiscoverServer(ctx context.Context, client rpcClient, resp *contracts.MCPDiscoveryResponse) (contracts.MCPDiscoveryResponse, bool) {
	params, err := discoverParams()
	if err != nil {
		return refusalDiscovery(*resp, contracts.MCPErrorProtocolError), false
	}
	raw, rpcErr, err := client.call(ctx, "server/discover", params)
	if status, code, ok := classifyRPCFailure(ctx, err, rpcErr, false); !ok {
		return refusalDiscoveryStatus(*resp, status, code), false
	}
	info, instructions, err := validateDiscoverResult(raw)
	if err != nil {
		status, code := outcomeFor(err, false)
		return refusalDiscoveryStatus(*resp, status, code), false
	}
	resp.ProtocolVersion = contracts.MCPProtocolVersion
	resp.ServerName = info.Name
	resp.ServerVersion = info.Version
	resp.Instructions = instructions
	return contracts.MCPDiscoveryResponse{}, true
}

// listDiscoveredTools paginates tools/list with bounded pages, tools and
// repeated-cursor checks.
func listDiscoveredTools(ctx context.Context, client rpcClient, resp contracts.MCPDiscoveryResponse) ([]contracts.MCPToolDescriptor, contracts.MCPDiscoveryResponse, bool) {
	tools := make([]contracts.MCPToolDescriptor, 0)
	seenNames := make(map[string]struct{})
	seenCursors := make(map[string]struct{})
	cursor := ""
	pageCount := 0
	for {
		pageCount++
		if pageCount > contracts.MCPMaxListPages {
			return nil, refusalDiscovery(resp, contracts.MCPErrorTooManyPages), false
		}
		listParamsRaw, err := listParams(cursor)
		if err != nil {
			return nil, refusalDiscovery(resp, contracts.MCPErrorProtocolError), false
		}
		pageRaw, rpcErr, err := client.call(ctx, "tools/list", listParamsRaw)
		if status, code, ok := classifyRPCFailure(ctx, err, rpcErr, false); !ok {
			return nil, refusalDiscoveryStatus(resp, status, code), false
		}
		pageTools, nextCursor, err := parseToolsListPage(pageRaw)
		if err != nil {
			status, code := outcomeFor(err, false)
			return nil, refusalDiscoveryStatus(resp, status, code), false
		}
		for _, tool := range pageTools {
			if _, exists := seenNames[tool.Name]; exists {
				return nil, refusalDiscovery(resp, contracts.MCPErrorProtocolError), false
			}
			seenNames[tool.Name] = struct{}{}
			tools = append(tools, tool)
			if len(tools) > contracts.MCPMaxTools {
				return nil, refusalDiscovery(resp, contracts.MCPErrorTooManyTools), false
			}
		}
		if nextCursor == "" {
			break
		}
		if _, repeated := seenCursors[nextCursor]; repeated {
			return nil, refusalDiscovery(resp, contracts.MCPErrorProtocolError), false
		}
		seenCursors[nextCursor] = struct{}{}
		cursor = nextCursor
	}
	return tools, contracts.MCPDiscoveryResponse{}, true
}

// Call runs one tools/call on a pinned server release within the caller
// constraints and timeout. Unknown outcomes are never converted to success and
// the module never retries automatically.
func (m *Module) Call(ctx context.Context, req contracts.MCPCallRequest) (contracts.MCPCallResponse, error) {
	resp := contracts.MCPCallResponse{ServerID: req.ServerID, Version: req.Version, ToolName: req.ToolName}
	if m.closed.Load() {
		return contracts.MCPCallResponse{}, ErrModuleClosed
	}
	if err := req.Validate(); err != nil {
		return refusalCall(resp, contracts.MCPStatusRefused, contracts.MCPErrorInvalidRequest), nil
	}
	if !m.enabled {
		return refusalCall(resp, contracts.MCPStatusRefused, contracts.MCPErrorModuleDisabled), nil
	}
	target, ok := m.targets[targetKey(req.ServerID, req.Version)]
	if !ok {
		return refusalCall(resp, contracts.MCPStatusRefused, contracts.MCPErrorServerUnknown), nil
	}
	timeout := time.Duration(contracts.MCPDefaultCallTimeoutMillis) * time.Millisecond
	if req.TimeoutMillis > 0 {
		timeout = time.Duration(req.TimeoutMillis) * time.Millisecond
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-callCtx.Done():
		status, code := outcomeFor(callCtx.Err(), true)
		return refusalCall(resp, status, code), nil
	}
	client, status, code := m.openClient(callCtx, target, req.Constraints)
	if client == nil {
		return refusalCall(resp, status, code), nil
	}
	defer client.close()

	params, err := callParams(req.ToolName, req.Arguments)
	if err != nil {
		return refusalCall(resp, contracts.MCPStatusRefused, contracts.MCPErrorProtocolError), nil
	}
	raw, rpcErr, err := client.call(callCtx, "tools/call", params)
	if status, code, ok := classifyRPCFailure(callCtx, err, rpcErr, true); !ok {
		return refusalCall(resp, status, code), nil
	}
	isError, err := parseCallResult(raw)
	if err != nil {
		status, code := outcomeFor(err, true)
		return refusalCall(resp, status, code), nil
	}
	resp.Status = contracts.MCPStatusOK
	resp.Result = raw
	resp.IsError = isError
	if err := resp.Validate(); err != nil {
		return refusalCall(resp, contracts.MCPStatusUnknown, contracts.MCPErrorProtocolError), nil
	}
	return resp, nil
}

func (m *Module) openClient(ctx context.Context, target resolvedTarget, constraints contracts.MCPRoutingConstraints) (rpcClient, contracts.MCPStatus, contracts.MCPErrorCode) {
	switch target.Transport {
	case contracts.MCPTransportStdio:
		client, err := startStdio(ctx, target.ServerTarget, m.secrets)
		if err != nil {
			status, code := outcomeFor(err, false)
			return nil, status, code
		}
		return client, "", ""
	case contracts.MCPTransportStreamableHTTP:
		if !originApproved(target.origin, constraints.ApprovedOrigins) {
			return nil, contracts.MCPStatusRefused, contracts.MCPErrorEndpointNotApproved
		}
		client, err := newHTTPClient(target, m.secrets, m.rootCAs, m.allowLoopbackPlaintext)
		if err != nil {
			status, code := outcomeFor(err, false)
			return nil, status, code
		}
		return client, "", ""
	}
	return nil, contracts.MCPStatusRefused, contracts.MCPErrorInvalidRequest
}

func originApproved(origin string, approved []string) bool {
	for _, candidate := range approved {
		if candidate == origin {
			return true
		}
	}
	return false
}

func refusalDiscovery(resp contracts.MCPDiscoveryResponse, code contracts.MCPErrorCode) contracts.MCPDiscoveryResponse {
	return refusalDiscoveryStatus(resp, contracts.MCPStatusRefused, code)
}

func refusalDiscoveryStatus(resp contracts.MCPDiscoveryResponse, status contracts.MCPStatus, code contracts.MCPErrorCode) contracts.MCPDiscoveryResponse {
	resp.Status = status
	resp.ErrorCode = code
	resp.ErrorMessage = ""
	resp.ProtocolVersion = ""
	resp.ServerName = ""
	resp.ServerVersion = ""
	resp.Instructions = ""
	resp.Tools = nil
	return resp
}

func refusalCall(resp contracts.MCPCallResponse, status contracts.MCPStatus, code contracts.MCPErrorCode) contracts.MCPCallResponse {
	resp.Status = status
	resp.ErrorCode = code
	resp.ErrorMessage = ""
	resp.Result = nil
	resp.IsError = false
	return resp
}

// outcome is one (status, error code) classification pair of the MCP response
// vocabulary.
type outcome struct {
	status contracts.MCPStatus
	code   contracts.MCPErrorCode
}

// errorOutcome maps one sentinel error to the response outcome. discover is
// the outcome for discovery attempts; call, when set, is the call-attempt
// outcome (an empty call status means both attempts share discover).
type errorOutcome struct {
	sentinel error
	discover outcome
	call     outcome
}

// errorOutcomes is the closed error-to-outcome table, matched in order with
// errors.Is. A call failure keeps an unknown status where the wire outcome is
// uncertain (message too large, protocol error, disconnect); discovery reports
// the same condition as a refusal because nothing was exposed yet. An
// unclassified error falls back to fallbackOutcome.
var errorOutcomes = []errorOutcome{
	{context.Canceled, outcome{contracts.MCPStatusCancelled, contracts.MCPErrorCancelled}, outcome{}},
	{context.DeadlineExceeded, outcome{contracts.MCPStatusUnknown, contracts.MCPErrorTimeout}, outcome{}},
	{errCredentialMissing, outcome{contracts.MCPStatusRefused, contracts.MCPErrorCredentialMissing}, outcome{}},
	{errTLSInvalid, outcome{contracts.MCPStatusRefused, contracts.MCPErrorTLSInvalid}, outcome{}},
	{errAuthFailed, outcome{contracts.MCPStatusRefused, contracts.MCPErrorAuthFailed}, outcome{}},
	{errUnsupportedVersion, outcome{contracts.MCPStatusRefused, contracts.MCPErrorUnsupportedProtocolVersion}, outcome{}},
	{errUnsupportedCapability, outcome{contracts.MCPStatusRefused, contracts.MCPErrorUnsupportedCapability}, outcome{}},
	{errTooManyPages, outcome{contracts.MCPStatusRefused, contracts.MCPErrorTooManyPages}, outcome{}},
	{errTooManyTools, outcome{contracts.MCPStatusRefused, contracts.MCPErrorTooManyTools}, outcome{}},
	{errRequestTooLarge, outcome{contracts.MCPStatusRefused, contracts.MCPErrorInvalidRequest}, outcome{}},
	{errMessageTooLarge,
		outcome{contracts.MCPStatusRefused, contracts.MCPErrorResponseTooLarge},
		outcome{contracts.MCPStatusUnknown, contracts.MCPErrorResponseTooLarge}},
	{errProtocol,
		outcome{contracts.MCPStatusRefused, contracts.MCPErrorProtocolError},
		outcome{contracts.MCPStatusUnknown, contracts.MCPErrorProtocolError}},
	{errServerUnavailable, outcome{contracts.MCPStatusRefused, contracts.MCPErrorServerUnavailable}, outcome{}},
	{errDisconnected,
		outcome{contracts.MCPStatusRefused, contracts.MCPErrorServerUnavailable},
		outcome{contracts.MCPStatusUnknown, contracts.MCPErrorDisconnected}},
}

// fallbackOutcome classifies an error outside the closed sentinel set.
var fallbackOutcome = errorOutcome{
	discover: outcome{contracts.MCPStatusRefused, contracts.MCPErrorProtocolError},
	call:     outcome{contracts.MCPStatusUnknown, contracts.MCPErrorProtocolError},
}

// forAttempt returns the outcome for a discovery or call attempt.
func (r errorOutcome) forAttempt(isCall bool) outcome {
	if isCall && r.call.status != "" {
		return r.call
	}
	return r.discover
}

// outcomeFor is the single error-to-outcome classifier of the router MCP
// gateway: every sentinel error from the transports, frame decoders and
// validators maps to exactly one (status, error code) pair per attempt kind.
func outcomeFor(err error, isCall bool) (contracts.MCPStatus, contracts.MCPErrorCode) {
	for _, row := range errorOutcomes {
		if errors.Is(err, row.sentinel) {
			settled := row.forAttempt(isCall)
			return settled.status, settled.code
		}
	}
	settled := fallbackOutcome.forAttempt(isCall)
	return settled.status, settled.code
}

// classifyRPCFailure maps the result of one JSON-RPC attempt to its response
// (status, error code) pair. ok is true only when the attempt produced no
// failure at all. A JSON-RPC error response is a definitive refusal for every
// method; an unsupported protocol version code is the only RPC error code with
// its own classification. When an attempt failed while its context was
// cancelled or expired, the context error is the classified cause.
func classifyRPCFailure(ctx context.Context, err error, rpcErr *rpcError, isCall bool) (contracts.MCPStatus, contracts.MCPErrorCode, bool) {
	if rpcErr != nil {
		if rpcErr.Code == rpcUnsupportedProtocolVersionCode {
			return contracts.MCPStatusRefused, contracts.MCPErrorUnsupportedProtocolVersion, false
		}
		return contracts.MCPStatusRefused, contracts.MCPErrorProtocolError, false
	}
	if err == nil {
		return "", "", true
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		err = ctxErr
	}
	status, code := outcomeFor(err, isCall)
	return status, code, false
}

// Close marks the module closed; later Discover/Call calls return
// ErrModuleClosed. It is idempotent.
func (m *Module) Close() error {
	m.closeOnce.Do(func() { m.closed.Store(true) })
	return nil
}
