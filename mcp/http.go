// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strings"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

type httpClient struct {
	target resolvedTarget
	client *http.Client
	token  string
	nextID int
}

func newHTTPClient(target resolvedTarget, secrets SecretResolver, roots *x509.CertPool,
	allowLoopbackPlaintext bool) (*httpClient, error) {
	token := ""
	if target.TokenCredentialRef != "" {
		value, ok := resolveSecret(secrets, target.TokenCredentialRef)
		if !ok || value == "" {
			return nil, fmt.Errorf("%w: declared bearer credential ref not resolved", errCredentialMissing)
		}
		token = value
	} else if !(allowLoopbackPlaintext && target.endpoint.Scheme == "http" && isLoopbackHost(target.endpoint.Hostname())) {
		return nil, fmt.Errorf("%w: bearer credential ref is required", errCredentialMissing)
	}
	tlsConfig := &tls.Config{
		RootCAs:    roots,
		MinVersion: tls.VersionTLS12,
	}
	transport := &http.Transport{
		TLSClientConfig:        tlsConfig,
		Proxy:                  nil,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 64 << 10,
	}
	return &httpClient{
		target: target,
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		token: token,
	}, nil
}

func (c *httpClient) call(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, *rpcError, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c.nextID++
	id := fmt.Sprintf("http-%d", c.nextID)
	payload, err := encodeRPCRequest(id, method, params)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.target.Endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, errProtocol
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", contracts.MCPProtocolVersion)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, nil, classifyHTTPError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, nil, errAuthFailed
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, errProtocol
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, nil, errProtocol
	}
	body, err := readAllLimited(resp.Body, contracts.MCPMaxMessageBytes)
	if err != nil {
		if errors.Is(err, errMessageTooLarge) {
			return nil, nil, errMessageTooLarge
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errDisconnected
	}
	switch mediaType {
	case "application/json":
		return parseRPCResponse(body, id)
	case "text/event-stream":
		return parseSSE(body, id)
	default:
		return nil, nil, errProtocol
	}
}

func (c *httpClient) close() error {
	c.client.CloseIdleConnections()
	return nil
}

// tlsInvalidDetails lists the TLS/x509 verification failures that classify as
// errTLSInvalid, in check order. detail is the bounded suffix attached to the
// sentinel; no error text or certificate data from the peer is echoed.
var tlsInvalidDetails = []struct {
	matches func(error) bool
	detail  string
}{
	{func(err error) bool { var target *tls.CertificateVerificationError; return errors.As(err, &target) }, "certificate verification"},
	{func(err error) bool { var target x509.UnknownAuthorityError; return errors.As(err, &target) }, "unknown authority"},
	{func(err error) bool { var target x509.HostnameError; return errors.As(err, &target) }, "hostname mismatch"},
	{func(err error) bool { var target x509.CertificateInvalidError; return errors.As(err, &target) }, "certificate invalid"},
	{func(err error) bool { var target tls.RecordHeaderError; return errors.As(err, &target) }, "record header"},
}

// classifyHTTPError maps one transport-level HTTP client failure to its
// sentinel error before the shared outcome classification runs. A cancelled or
// expired request context is the classified cause; TLS verification failures
// are errTLSInvalid with a bounded detail; a dial failure is
// errServerUnavailable; any other transport failure is errDisconnected.
func classifyHTTPError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	for _, row := range tlsInvalidDetails {
		if row.matches(err) {
			return fmt.Errorf("%w: %s", errTLSInvalid, row.detail)
		}
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return fmt.Errorf("%w: dial failed", errServerUnavailable)
	}
	return fmt.Errorf("%w: transport failure", errDisconnected)
}

func readAllLimited(r io.Reader, limit int) ([]byte, error) {
	var buf bytes.Buffer
	tmp := make([]byte, 32<<10)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			if buf.Len()+n > limit {
				return nil, errMessageTooLarge
			}
			buf.Write(tmp[:n])
		}
		if errors.Is(err, io.EOF) {
			return buf.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// parseSSE scans a bounded text/event-stream body for the JSON-RPC response
// matching wantID. Notification events are skipped; other events must be
// valid JSON-RPC messages.
func parseSSE(body []byte, wantID string) (json.RawMessage, *rpcError, error) {
	lines := strings.Split(string(body), "\n")
	var data []string
	flush := func() (json.RawMessage, *rpcError, bool, error) {
		if len(data) == 0 {
			return nil, nil, false, nil
		}
		event := strings.TrimSpace(strings.Join(data, "\n"))
		data = nil
		if event == "" {
			return nil, nil, false, nil
		}
		if len(event) > contracts.MCPMaxMessageBytes {
			return nil, nil, false, errMessageTooLarge
		}
		var env rpcResponse
		if err := decodeJSONObject([]byte(event), &env); err != nil {
			return nil, nil, false, err
		}
		if len(env.ID) == 0 || string(env.ID) == "null" {
			return nil, nil, false, nil
		}
		result, rpcErr, err := parseRPCResponse([]byte(event), wantID)
		if err != nil {
			return nil, nil, false, err
		}
		return result, rpcErr, true, nil
	}
	for _, rawLine := range lines {
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" {
			result, rpcErr, done, err := flush()
			if err != nil {
				return nil, nil, err
			}
			if done {
				return result, rpcErr, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			data = append(data, value)
			continue
		}
		if strings.HasPrefix(line, "event:") || strings.HasPrefix(line, "id:") || strings.HasPrefix(line, "retry:") {
			continue
		}
	}
	result, rpcErr, done, err := flush()
	if err != nil {
		return nil, nil, err
	}
	if done {
		return result, rpcErr, nil
	}
	return nil, nil, errDisconnected
}
