// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/VERA-Toolkit/VERA-Core/contracts"
)

// Sentinel errors classify transport and protocol failures. They never carry
// credentials or payload bytes in their text.
var (
	errMessageTooLarge       = errors.New("mcp: message exceeds size bound")
	errRequestTooLarge       = errors.New("mcp: request exceeds size bound")
	errProtocol              = errors.New("mcp: protocol error")
	errDisconnected          = errors.New("mcp: connection lost")
	errServerUnavailable     = errors.New("mcp: server unavailable")
	errTLSInvalid            = errors.New("mcp: tls verification failed")
	errAuthFailed            = errors.New("mcp: authentication failed")
	errCredentialMissing     = errors.New("mcp: credential missing")
	errUnsupportedVersion    = errors.New("mcp: unsupported protocol version")
	errUnsupportedCapability = errors.New("mcp: unsupported capability")
	errTooManyPages          = errors.New("mcp: too many list pages")
	errTooManyTools          = errors.New("mcp: too many tools")
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      string          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
	Method  string          `json:"method,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("mcp: rpc error %d: %s", e.Code, e.Message)
}

const rpcUnsupportedProtocolVersionCode = -32022

func rpcMeta() map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion":    contracts.MCPProtocolVersion,
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "vera-router", "version": "1.0.0"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
}

func discoverParams() (json.RawMessage, error) {
	return json.Marshal(map[string]any{"_meta": rpcMeta()})
}

func listParams(cursor string) (json.RawMessage, error) {
	params := map[string]any{"_meta": rpcMeta()}
	if cursor != "" {
		params["cursor"] = cursor
	}
	return json.Marshal(params)
}

func callParams(toolName string, arguments json.RawMessage) (json.RawMessage, error) {
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	return json.Marshal(struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      map[string]any  `json:"_meta"`
	}{Name: toolName, Arguments: arguments, Meta: rpcMeta()})
}

func encodeRPCRequest(id, method string, params json.RawMessage) ([]byte, error) {
	line, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, errProtocol
	}
	if len(line) > contracts.MCPMaxMessageBytes {
		return nil, errRequestTooLarge
	}
	return line, nil
}

// parseRPCResponse validates one JSON-RPC 2.0 response envelope for wantID.
func parseRPCResponse(raw []byte, wantID string) (json.RawMessage, *rpcError, error) {
	if len(raw) > contracts.MCPMaxMessageBytes {
		return nil, nil, errMessageTooLarge
	}
	var env rpcResponse
	if err := decodeJSONObject(raw, &env); err != nil {
		return nil, nil, err
	}
	if env.JSONRPC != "2.0" || env.Method != "" {
		return nil, nil, errProtocol
	}
	if len(env.ID) == 0 || string(env.ID) == "null" {
		return nil, nil, errProtocol
	}
	var id string
	if err := json.Unmarshal(env.ID, &id); err != nil || id != wantID {
		return nil, nil, errProtocol
	}
	if env.Error != nil {
		if env.Result != nil {
			return nil, nil, errProtocol
		}
		return nil, env.Error, nil
	}
	if len(env.Result) == 0 {
		return nil, nil, errProtocol
	}
	return env.Result, nil, nil
}

type discoveryResult struct {
	ResultType        string                     `json:"resultType"`
	SupportedVersions []string                   `json:"supportedVersions"`
	Capabilities      map[string]json.RawMessage `json:"capabilities"`
	Instructions      string                     `json:"instructions"`
	Meta              map[string]json.RawMessage `json:"_meta"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// validateDiscoverResult validates one server/discover result and returns the
// server identity together with the validated instructions. Instructions are
// checked once here through validInstructions; an oversized or malformed value
// is errMessageTooLarge.
func validateDiscoverResult(raw json.RawMessage) (serverInfo, string, error) {
	var info serverInfo
	var res discoveryResult
	if err := decodeJSONObject(raw, &res); err != nil {
		return info, "", err
	}
	if res.ResultType != "complete" {
		return info, "", errProtocol
	}
	if len(res.SupportedVersions) == 0 {
		return info, "", errProtocol
	}
	found := false
	for _, v := range res.SupportedVersions {
		if v == contracts.MCPProtocolVersion {
			found = true
			break
		}
	}
	if !found {
		return info, "", errUnsupportedVersion
	}
	toolsRaw, ok := res.Capabilities["tools"]
	if !ok {
		return info, "", errUnsupportedCapability
	}
	trimmedTools := bytes.TrimSpace(toolsRaw)
	if len(trimmedTools) == 0 || trimmedTools[0] != '{' {
		return info, "", errUnsupportedCapability
	}
	if !validInstructions(res.Instructions) {
		return info, "", errMessageTooLarge
	}
	if rawInfo, ok := res.Meta["io.modelcontextprotocol/serverInfo"]; ok {
		if err := json.Unmarshal(rawInfo, &info); err != nil {
			return serverInfo{}, "", errProtocol
		}
		if len(info.Name) > 128 || len(info.Version) > 64 {
			return serverInfo{}, "", errProtocol
		}
	}
	return info, res.Instructions, nil
}

type rawTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

type toolsListResult struct {
	ResultType string    `json:"resultType"`
	Tools      []rawTool `json:"tools"`
	NextCursor string    `json:"nextCursor"`
}

func parseToolsListPage(raw json.RawMessage) ([]contracts.MCPToolDescriptor, string, error) {
	var res toolsListResult
	if err := decodeJSONObject(raw, &res); err != nil {
		return nil, "", err
	}
	if res.ResultType != "complete" {
		return nil, "", errProtocol
	}
	tools := make([]contracts.MCPToolDescriptor, 0, len(res.Tools))
	for _, t := range res.Tools {
		desc := contracts.MCPToolDescriptor{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}
		if err := desc.Validate(); err != nil {
			return nil, "", fmt.Errorf("%w: invalid tool descriptor", errProtocol)
		}
		tools = append(tools, desc)
	}
	return tools, res.NextCursor, nil
}

type callResult struct {
	ResultType string `json:"resultType"`
	IsError    bool   `json:"isError"`
}

func parseCallResult(raw json.RawMessage) (bool, error) {
	var res callResult
	if err := decodeJSONObject(raw, &res); err != nil {
		return false, err
	}
	switch res.ResultType {
	case "complete":
		return res.IsError, nil
	case "input_required":
		return false, errUnsupportedCapability
	default:
		return false, errProtocol
	}
}

// decodeJSONObject decodes raw as one JSON object into dst. An empty or
// non-object frame, or a malformed one, is errProtocol; callers apply any size
// bound first. Every JSON-RPC and result frame passes through this decoder.
func decodeJSONObject(raw []byte, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errProtocol
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return errProtocol
	}
	return nil
}
