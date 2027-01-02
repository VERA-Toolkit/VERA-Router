// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

const httpTestSecretToken = "synthetic-http-bearer-EXAMPLE"

// nonLoopbackOptInEnv opts in to tests that bind a non-loopback IPv4 address.
// Such binds are visible to the OS firewall (Windows Defender Firewall may
// prompt for the ephemeral test binary), so they are skipped by plain
// `go test ./...` and by the default local gate; run them only for manual or
// dedicated verification with VERA_MCP_NONLOOPBACK=1 set explicitly.
const nonLoopbackOptInEnv = "VERA_MCP_NONLOOPBACK"

func skipNonLoopbackUnlessOptIn(t *testing.T) {
	t.Helper()
	if os.Getenv(nonLoopbackOptInEnv) != "1" {
		t.Skip("set VERA_MCP_NONLOOPBACK=1 to run non-loopback HTTP/TLS tests (binds non-loopback IPv4; OS firewall may prompt)")
	}
}

func nonLoopbackIPv4s(t *testing.T) []string {
	t.Helper()
	skipNonLoopbackUnlessOptIn(t)
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatalf("list interfaces: %v", err)
	}
	var out []string
	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, ip4.String())
		}
	}
	if len(out) == 0 {
		t.Fatalf("no non-loopback IPv4 interface available for the TLS HTTP leg")
	}
	return out
}

func selfSignedCert(t *testing.T, ip string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "vera-router-mcp-fixture"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP(ip), net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("key pair: %v", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(parsed)
	return pair, pool
}

type httpFixture struct {
	token string
	mode  string

	mu                sync.Mutex
	requests          int
	sawProtocolHeader string
	sawAccept         string
	sawAuth           string
}

type httpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func newHTTPFixture(t *testing.T, mode string) (*httpFixture, string, *x509.CertPool) {
	t.Helper()
	fixture := &httpFixture{token: httpTestSecretToken, mode: mode}
	var ln net.Listener
	var err error
	var ip string
	for _, candidate := range nonLoopbackIPv4s(t) {
		ln, err = net.Listen("tcp", net.JoinHostPort(candidate, "0"))
		if err == nil {
			ip = candidate
			break
		}
	}
	if ln == nil {
		t.Fatalf("bind non-loopback TLS fixture: %v", err)
	}
	cert, pool := selfSignedCert(t, ip)
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	server := &http.Server{Handler: fixture}
	go func() { _ = server.Serve(tlsLn) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = tlsLn.Close()
	})
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatalf("fixture host/port: %v", err)
	}
	origin := testEndpoint(testSchemeTLS, net.JoinHostPort(ip, port))
	if strings.Contains(origin, "127.0.0.1") || strings.Contains(origin, "localhost") {
		t.Fatalf("TLS fixture origin is loopback: %s", origin)
	}
	return fixture, origin, pool
}

func (f *httpFixture) record(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	f.sawProtocolHeader = r.Header.Get("MCP-Protocol-Version")
	f.sawAccept = r.Header.Get("Accept")
	f.sawAuth = r.Header.Get("Authorization")
}

func (f *httpFixture) requestCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func writeJSONBody(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *httpFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.record(r)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, contracts.MCPMaxMessageBytes+1))
	if err != nil || len(body) > contracts.MCPMaxMessageBytes {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	var req httpRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	var params struct {
		Meta   helperMeta `json:"_meta"`
		Cursor string     `json:"cursor"`
		Name   string     `json:"name"`
	}
	_ = json.Unmarshal(req.Params, &params)
	if r.Header.Get("MCP-Protocol-Version") != contracts.MCPProtocolVersion || params.Meta.ProtocolVersion != contracts.MCPProtocolVersion {
		writeJSONBody(w, http.StatusBadRequest, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32600, "message": "HeaderMismatch"}})
		return
	}
	if f.mode == "unsupported_version" {
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32022, "message": "Unsupported protocol version", "data": map[string]any{"supported": []string{"2025-11-25"}}}})
		return
	}
	switch req.Method {
	case "server/discover":
		caps := map[string]any{"tools": map[string]any{}}
		if f.mode == "no_tools_capability" {
			caps = map[string]any{}
		}
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
			"resultType": "complete", "supportedVersions": []string{"2026-07-28"}, "capabilities": caps,
			"instructions": "synthetic http fixture",
			"_meta":        map[string]any{"io.modelcontextprotocol/serverInfo": map[string]any{"name": "fixture-http", "version": "1.0.0"}},
		}})
	case "tools/list":
		if params.Cursor == "" {
			writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{
				"resultType": "complete",
				"tools": []any{helperTool("echo"), helperTool("fail_tool"), helperTool("big_response"),
					helperTool("badjson"), helperTool("input_required"), helperTool("rpc_error"),
					helperTool("redirect"), helperTool("slow")},
				"nextCursor": "page-2",
			}})
			return
		}
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"resultType": "complete", "tools": []any{helperTool("noop")}}})
	case "tools/call":
		f.serveTool(w, r, req.ID, params.Name)
	default:
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
	}
}

func (f *httpFixture) serveTool(w http.ResponseWriter, r *http.Request, id json.RawMessage, name string) {
	switch name {
	case "echo":
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, ": ping\n\n")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","method":"notifications/progress","params":{}}`+"\n\n")
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": "echo-sse-ok"}}, "isError": false,
		}})
		_, _ = io.WriteString(w, "data: "+string(resp)+"\n\n")
	case "fail_tool":
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": "failed"}}, "isError": true,
		}})
	case "big_response":
		text := strings.Repeat("x", contracts.MCPMaxMessageBytes+1024)
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{
			"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": text}}, "isError": false,
		}})
	case "badjson":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "{not-json")
	case "input_required":
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"resultType": "input_required"}})
	case "rpc_error":
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32602, "message": "invalid params"}})
	case "redirect":
		w.Header().Set("Location", testEndpoint(testSchemeTLS, "example.invalid/other"))
		w.WriteHeader(http.StatusFound)
	case "slow":
		select {
		case <-r.Context().Done():
			return
		case <-time.After(3 * time.Second):
			writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"resultType": "complete", "content": []any{}, "isError": false}})
		}
	case "noop":
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"resultType": "complete", "content": []any{}, "isError": false}})
	default:
		writeJSONBody(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32602, "message": "unknown tool"}})
	}
}

func httpSecrets(token string) SecretResolverFunc {
	return func(ref string) (string, bool) {
		if ref == "bearer-ref" {
			return token, true
		}
		return "", false
	}
}

func httpConfig(origin string, roots *x509.CertPool, secrets SecretResolver, approved []string) Config {
	return Config{
		Enabled:    true,
		TLSRootCAs: roots,
		Secrets:    secrets,
		Targets: []ServerTarget{{
			ServerID: "httpfixture", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP,
			Endpoint: origin + "/mcp", TokenCredentialRef: "bearer-ref",
		}},
	}
}

func TestHTTPDiscoverAndCallTLS(t *testing.T) {
	fixture, origin, pool := newHTTPFixture(t, "")
	mod, err := New(httpConfig(origin, pool, httpSecrets(httpTestSecretToken), []string{origin}))
	if err != nil {
		t.Fatalf("new http module: %v", err)
	}
	t.Cleanup(func() { _ = mod.Close() })

	disc, err := mod.Discover(context.Background(), contracts.MCPDiscoveryRequest{
		ServerID: "httpfixture", Version: "v1",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{origin}},
	})
	if err != nil {
		t.Fatalf("http discover error: %v", err)
	}
	if err := disc.Validate(); err != nil {
		t.Fatalf("http discover response invalid: %v (%+v)", err, disc)
	}
	if disc.Status != contracts.MCPStatusOK || disc.ServerName != "fixture-http" || len(disc.Tools) != 9 {
		t.Fatalf("http discover = %+v", disc)
	}

	call, err := mod.Call(context.Background(), contracts.MCPCallRequest{
		ServerID: "httpfixture", Version: "v1", ToolName: "echo",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{origin}},
	})
	if err != nil {
		t.Fatalf("http call error: %v", err)
	}
	if err := call.Validate(); err != nil {
		t.Fatalf("http call response invalid: %v (%+v)", err, call)
	}
	if call.Status != contracts.MCPStatusOK || call.IsError || !strings.Contains(string(call.Result), "echo-sse-ok") {
		t.Fatalf("http echo call = %+v", call)
	}
	failed, err := mod.Call(context.Background(), contracts.MCPCallRequest{
		ServerID: "httpfixture", Version: "v1", ToolName: "fail_tool",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{origin}},
	})
	if err != nil {
		t.Fatalf("http fail_tool error: %v", err)
	}
	if failed.Status != contracts.MCPStatusOK || !failed.IsError {
		t.Fatalf("http fail_tool = %+v, want ok/is_error", failed)
	}

	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.requests == 0 {
		t.Fatalf("TLS fixture saw no requests")
	}
	if fixture.sawProtocolHeader != contracts.MCPProtocolVersion {
		t.Fatalf("MCP-Protocol-Version header = %q", fixture.sawProtocolHeader)
	}
	if !strings.Contains(fixture.sawAccept, "application/json") || !strings.Contains(fixture.sawAccept, "text/event-stream") {
		t.Fatalf("Accept header = %q", fixture.sawAccept)
	}
	if fixture.sawAuth != "Bearer "+httpTestSecretToken {
		t.Fatalf("Authorization header was not the expected bearer credential")
	}
}

func TestHTTPDiscoverAndCallRefusals(t *testing.T) {
	ctx := context.Background()
	requestDiscover := func(t *testing.T, mod *Module, origin string) contracts.MCPDiscoveryResponse {
		t.Helper()
		resp, err := mod.Discover(ctx, contracts.MCPDiscoveryRequest{
			ServerID: "httpfixture", Version: "v1",
			Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{origin}},
		})
		if err != nil {
			t.Fatalf("discover error: %v", err)
		}
		if err := resp.Validate(); err != nil {
			t.Fatalf("discover response invalid: %v (%+v)", err, resp)
		}
		return resp
	}

	// Unapproved origin refuses before any network exchange.
	fixture, origin, pool := newHTTPFixture(t, "")
	mod, err := New(httpConfig(origin, pool, httpSecrets(httpTestSecretToken), nil))
	if err != nil {
		t.Fatalf("new module: %v", err)
	}
	resp, err := mod.Discover(ctx, contracts.MCPDiscoveryRequest{
		ServerID: "httpfixture", Version: "v1",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{testEndpoint(testSchemeTLS, "example.invalid:444")}},
	})
	if err != nil {
		t.Fatalf("unapproved discover error: %v", err)
	}
	if resp.Status != contracts.MCPStatusRefused || resp.ErrorCode != contracts.MCPErrorEndpointNotApproved {
		t.Fatalf("unapproved origin discover = %+v", resp)
	}
	if fixture.requestCount() != 0 {
		t.Fatalf("unapproved origin still reached the server")
	}
	_ = mod.Close()

	// Missing bearer credential refuses locally.
	modMissing, err := New(httpConfig(origin, pool, SecretResolverFunc(func(string) (string, bool) { return "", false }), []string{origin}))
	if err != nil {
		t.Fatalf("new missing-credential module: %v", err)
	}
	if got := requestDiscover(t, modMissing, origin); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorCredentialMissing {
		t.Fatalf("missing credential discover = %+v", got)
	}
	_ = modMissing.Close()

	// Untrusted self-signed certificate is refused as tls_invalid.
	modTLS, err := New(httpConfig(origin, nil, httpSecrets(httpTestSecretToken), []string{origin}))
	if err != nil {
		t.Fatalf("new tls module: %v", err)
	}
	if got := requestDiscover(t, modTLS, origin); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorTLSInvalid {
		t.Fatalf("tls invalid discover = %+v", got)
	}
	_ = modTLS.Close()

	// Wrong bearer token is refused as auth_failed.
	modAuth, err := New(httpConfig(origin, pool, httpSecrets("wrong-bearer-token"), []string{origin}))
	if err != nil {
		t.Fatalf("new auth module: %v", err)
	}
	if got := requestDiscover(t, modAuth, origin); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorAuthFailed {
		t.Fatalf("auth failed discover = %+v", got)
	}
	_ = modAuth.Close()

	// Unsupported protocol version and missing tools capability.
	versionFixture, versionOrigin, versionPool := newHTTPFixture(t, "unsupported_version")
	modVersion, err := New(httpConfig(versionOrigin, versionPool, httpSecrets(httpTestSecretToken), []string{versionOrigin}))
	if err != nil {
		t.Fatalf("new version module: %v", err)
	}
	if got := requestDiscover(t, modVersion, versionOrigin); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorUnsupportedProtocolVersion {
		t.Fatalf("unsupported version discover = %+v", got)
	}
	_ = versionFixture.requestCount()

	capFixture, capOrigin, capPool := newHTTPFixture(t, "no_tools_capability")
	modCap, err := New(httpConfig(capOrigin, capPool, httpSecrets(httpTestSecretToken), []string{capOrigin}))
	if err != nil {
		t.Fatalf("new capability module: %v", err)
	}
	if got := requestDiscover(t, modCap, capOrigin); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorUnsupportedCapability {
		t.Fatalf("missing tools capability discover = %+v", got)
	}
	_ = capFixture.requestCount()

	// Tool-call outcome arms on the working TLS fixture.
	modMain, err := New(httpConfig(origin, pool, httpSecrets(httpTestSecretToken), []string{origin}))
	if err != nil {
		t.Fatalf("new main module: %v", err)
	}
	t.Cleanup(func() { _ = modMain.Close() })
	call := func(t *testing.T, mod *Module, tool string, timeoutMillis int, c context.Context) contracts.MCPCallResponse {
		t.Helper()
		got, err := mod.Call(c, contracts.MCPCallRequest{
			ServerID: "httpfixture", Version: "v1", ToolName: tool, TimeoutMillis: timeoutMillis,
			Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{origin}},
		})
		if err != nil {
			t.Fatalf("call %s error: %v", tool, err)
		}
		if err := got.Validate(); err != nil {
			t.Fatalf("call %s response invalid: %v (%+v)", tool, err, got)
		}
		return got
	}
	if got := call(t, modMain, "big_response", 0, ctx); got.Status != contracts.MCPStatusUnknown || got.ErrorCode != contracts.MCPErrorResponseTooLarge {
		t.Fatalf("big response = %+v, want unknown/response_too_large", got)
	}
	if got := call(t, modMain, "badjson", 0, ctx); got.Status != contracts.MCPStatusUnknown || got.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("bad json = %+v, want unknown/protocol_error", got)
	}
	if got := call(t, modMain, "input_required", 0, ctx); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorUnsupportedCapability {
		t.Fatalf("input_required = %+v, want refused/unsupported_capability", got)
	}
	if got := call(t, modMain, "rpc_error", 0, ctx); got.Status != contracts.MCPStatusRefused || got.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("rpc_error = %+v, want refused/protocol_error", got)
	}
	if got := call(t, modMain, "redirect", 0, ctx); got.Status != contracts.MCPStatusUnknown || got.ErrorCode != contracts.MCPErrorProtocolError {
		t.Fatalf("redirect = %+v, want unknown/protocol_error (redirects not followed)", got)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	if got := call(t, modMain, "slow", 0, cancelCtx); got.Status != contracts.MCPStatusCancelled || got.ErrorCode != contracts.MCPErrorCancelled {
		t.Fatalf("slow cancel = %+v, want cancelled/cancelled", got)
	}

	// Unavailable endpoint (closed port) is refused as server_unavailable.
	closedLn, err := net.Listen("tcp", net.JoinHostPort(nonLoopbackIPv4s(t)[0], "0"))
	if err != nil {
		t.Fatalf("listen closed port probe: %v", err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()
	closedOrigin := testEndpoint(testSchemeTLS, closedAddr)
	modDown, err := New(httpConfig(closedOrigin, pool, httpSecrets(httpTestSecretToken), []string{closedOrigin}))
	if err != nil {
		t.Fatalf("new down module: %v", err)
	}
	downResp, err := modDown.Discover(ctx, contracts.MCPDiscoveryRequest{
		ServerID: "httpfixture", Version: "v1",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{closedOrigin}},
	})
	if err != nil {
		t.Fatalf("down discover error: %v", err)
	}
	if downResp.Status != contracts.MCPStatusRefused || downResp.ErrorCode != contracts.MCPErrorServerUnavailable {
		t.Fatalf("down discover = %+v, want refused/server_unavailable", downResp)
	}
	_ = modDown.Close()
}

func newLoopbackPlainFixture(t *testing.T) (*httpFixture, string) {
	t.Helper()
	fixture := &httpFixture{token: ""}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback plain: %v", err)
	}
	server := &http.Server{Handler: fixture}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close(); _ = ln.Close() })
	return fixture, testEndpoint("http", ln.Addr().String())
}

func newLoopbackTLSFixture(t *testing.T) (*httpFixture, string, *x509.CertPool) {
	t.Helper()
	fixture := &httpFixture{token: ""}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback tls: %v", err)
	}
	cert, pool := selfSignedCert(t, "127.0.0.1")
	tlsLn := tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	server := &http.Server{Handler: fixture}
	go func() { _ = server.Serve(tlsLn) }()
	t.Cleanup(func() { _ = server.Close(); _ = tlsLn.Close() })
	return fixture, testEndpoint(testSchemeTLS, ln.Addr().String()), pool
}

func TestHTTPLoopbackPlaintextDevOptIn(t *testing.T) {
	_, origin := newLoopbackPlainFixture(t)
	cfg := Config{
		Enabled: true, AllowLoopbackPlaintext: true,
		Targets: []ServerTarget{{
			ServerID: "loopfixture", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP,
			Endpoint: origin + "/mcp",
		}},
	}
	mod, err := New(cfg)
	if err != nil {
		t.Fatalf("new loopback module: %v", err)
	}
	t.Cleanup(func() { _ = mod.Close() })
	disc, err := mod.Discover(context.Background(), contracts.MCPDiscoveryRequest{
		ServerID: "loopfixture", Version: "v1",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{origin}},
	})
	if err != nil {
		t.Fatalf("loopback discover error: %v", err)
	}
	if err := disc.Validate(); err != nil {
		t.Fatalf("loopback discover response invalid: %v (%+v)", err, disc)
	}
	if disc.Status != contracts.MCPStatusOK || len(disc.Tools) != 9 {
		t.Fatalf("loopback discover = %+v", disc)
	}
	call, err := mod.Call(context.Background(), contracts.MCPCallRequest{
		ServerID: "loopfixture", Version: "v1", ToolName: "echo",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{origin}},
	})
	if err != nil {
		t.Fatalf("loopback call error: %v", err)
	}
	if call.Status != contracts.MCPStatusOK || call.IsError {
		t.Fatalf("loopback call = %+v", call)
	}

	// https loopback is not exempted by AllowLoopbackPlaintext: it still needs a bearer credential ref.
	tlsFixture, tlsOrigin, pool := newLoopbackTLSFixture(t)
	tlsCfg := Config{
		Enabled: true, AllowLoopbackPlaintext: true, TLSRootCAs: pool,
		Targets: []ServerTarget{{
			ServerID: "looptls", Version: "v1", Transport: contracts.MCPTransportStreamableHTTP,
			Endpoint: tlsOrigin + "/mcp",
		}},
	}
	tlsMod, err := New(tlsCfg)
	if err != nil {
		t.Fatalf("new loopback tls module: %v", err)
	}
	t.Cleanup(func() { _ = tlsMod.Close() })
	tlsDisc, err := tlsMod.Discover(context.Background(), contracts.MCPDiscoveryRequest{
		ServerID: "looptls", Version: "v1",
		Constraints: contracts.MCPRoutingConstraints{ApprovedOrigins: []string{tlsOrigin}},
	})
	if err != nil {
		t.Fatalf("https loopback anonymous discover error: %v", err)
	}
	if tlsDisc.Status != contracts.MCPStatusRefused || tlsDisc.ErrorCode != contracts.MCPErrorCredentialMissing {
		t.Fatalf("https loopback anonymous discover = %+v, want refused/credential_missing", tlsDisc)
	}
	if tlsFixture.requestCount() != 0 {
		t.Fatalf("https loopback anonymous request reached the server")
	}
}
