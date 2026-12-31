// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bufio"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestMCPStdioHelperProcess is not a unit test: when the router spawns the
// test binary with VERA_MCP_STDIO_HELPER=1 it acts as an independent real
// protocol stdio server over stdin/stdout (newline-delimited JSON-RPC 2.0,
// protocol revision 2026-07-28).
func TestMCPStdioHelperProcess(t *testing.T) {
	if os.Getenv("VERA_MCP_STDIO_HELPER") != "1" {
		return
	}
	runStdioHelper()
	os.Exit(0)
}

type helperRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type helperMeta struct {
	ProtocolVersion string `json:"io.modelcontextprotocol/protocolVersion"`
}

func runStdioHelper() {
	mode := os.Getenv("MCP_TEST_MODE")
	pages := 0
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64<<10), 8<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req helperRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			writeHelperRaw(`{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"parse error"}}`)
			continue
		}
		if mode == "bad_discover_json" && req.Method == "server/discover" {
			writeHelperRaw("{not-json")
			continue
		}
		if mode == "unsupported_version" {
			writeHelperError(req.ID, -32022, "Unsupported protocol version", map[string]any{"supported": []string{"2025-11-25"}})
			continue
		}
		paramsMeta, _ := json.Marshal(req.Params)
		var params struct {
			Meta   helperMeta      `json:"_meta"`
			Cursor string          `json:"cursor"`
			Name   string          `json:"name"`
			Args   json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &params)
		_ = paramsMeta
		if params.Meta.ProtocolVersion != "2026-07-28" {
			writeHelperError(req.ID, -32022, "Unsupported protocol version", map[string]any{"supported": []string{"2026-07-28"}})
			continue
		}
		switch req.Method {
		case "server/discover":
			caps := map[string]any{"tools": map[string]any{}}
			if mode == "no_tools_capability" {
				caps = map[string]any{}
			}
			instructions := "synthetic stdio fixture"
			if mode == "instructions_too_large" {
				instructions = strings.Repeat("x", 64<<10+1)
			}
			writeHelperResult(req.ID, map[string]any{
				"resultType":        "complete",
				"supportedVersions": []string{"2026-07-28"},
				"capabilities":      caps,
				"instructions":      instructions,
				"_meta": map[string]any{
					"io.modelcontextprotocol/serverInfo": map[string]any{"name": "fixture-stdio", "version": "1.0.0"},
				},
			})
		case "tools/list":
			if mode == "too_many_tools" {
				tools := make([]any, 0, 1025)
				for i := 0; i < 1025; i++ {
					tools = append(tools, map[string]any{"name": "t" + strconv.Itoa(i), "description": "d", "inputSchema": map[string]any{"type": "object"}})
				}
				writeHelperResult(req.ID, map[string]any{"resultType": "complete", "tools": tools})
				continue
			}
			if mode == "duplicate_tool_name" {
				writeHelperResult(req.ID, map[string]any{"resultType": "complete", "tools": []any{helperTool("dup"), helperTool("dup")}})
				continue
			}
			if mode == "repeated_cursor" {
				writeHelperResult(req.ID, map[string]any{"resultType": "complete", "tools": []any{}, "nextCursor": "same"})
				continue
			}
			if mode == "invalid_descriptor" {
				writeHelperResult(req.ID, map[string]any{"resultType": "complete", "tools": []any{map[string]any{"name": "bad name", "description": "x"}}})
				continue
			}
			if mode == "too_many_pages" {
				pages++
				writeHelperResult(req.ID, map[string]any{"resultType": "complete", "tools": []any{}, "nextCursor": "c" + strconv.Itoa(pages)})
				continue
			}
			if params.Cursor == "" {
				writeHelperRaw(`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`)
				writeHelperResult(req.ID, map[string]any{
					"resultType": "complete",
					"tools": []any{
						helperTool("echo"), helperTool("env_report"), helperTool("fail_tool"),
						helperTool("slow"), helperTool("big_response"), helperTool("badjson"),
						helperTool("input_required"), helperTool("rpc_error"),
					},
					"nextCursor": "page-2",
				})
				continue
			}
			writeHelperResult(req.ID, map[string]any{"resultType": "complete", "tools": []any{helperTool("noop")}})
		case "tools/call":
			runHelperTool(req.ID, params.Name)
		default:
			writeHelperError(req.ID, -32601, "method not found", nil)
		}
	}
}

func helperTool(name string) map[string]any {
	return map[string]any{
		"name":        name,
		"description": "synthetic tool " + name,
		"inputSchema": map[string]any{"type": "object"},
	}
}

func runHelperTool(id json.RawMessage, name string) {
	switch name {
	case "echo":
		writeHelperResult(id, map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": "echo-ok"}}, "isError": false})
	case "noop":
		writeHelperResult(id, map[string]any{"resultType": "complete", "content": []any{}, "isError": false})
	case "env_report":
		payload, _ := json.Marshal(map[string]any{
			"has_token":    os.Getenv("MCP_TEST_TOKEN") != "",
			"has_sentinel": os.Getenv("VERA_MCP_HOST_SENTINEL") != "",
			"has_path":     os.Getenv("PATH") != "",
		})
		writeHelperResult(id, map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": string(payload)}}, "isError": false})
	case "fail_tool":
		writeHelperResult(id, map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": "tool failed"}}, "isError": true})
	case "slow":
		time.Sleep(2 * time.Second)
		writeHelperResult(id, map[string]any{"resultType": "complete", "content": []any{}, "isError": false})
	case "big_response":
		text := strings.Repeat("x", 4<<20+1024)
		writeHelperResult(id, map[string]any{"resultType": "complete", "content": []any{map[string]any{"type": "text", "text": text}}, "isError": false})
	case "badjson":
		writeHelperRaw("{not-json")
	case "input_required":
		writeHelperResult(id, map[string]any{"resultType": "input_required"})
	case "rpc_error":
		writeHelperError(id, -32602, "invalid params", nil)
	default:
		writeHelperError(id, -32602, "unknown tool", nil)
	}
}

func writeHelperResult(id json.RawMessage, result any) {
	payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	writeHelperRaw(string(payload))
}

func writeHelperError(id json.RawMessage, code int, message string, data any) {
	errObj := map[string]any{"code": code, "message": message}
	if data != nil {
		errObj["data"] = data
	}
	payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": errObj})
	writeHelperRaw(string(payload))
}

func writeHelperRaw(line string) {
	_, _ = os.Stdout.Write([]byte(line + "\n"))
}
