// SPDX-License-Identifier: Apache-2.0

package deepseek

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestEncodeRequestWhitelist(t *testing.T) {
	req := &Request{
		Model:    DefaultModel,
		Messages: []Message{{Role: RoleUser, Content: "hello"}},
		Tools: []Tool{{
			Type:     ToolTypeFunction,
			Function: FunctionDef{Name: "read_file", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
		Stream:        true,
		StreamOptions: &StreamOptions{IncludeUsage: true},
		Thinking:      ThinkingDisabled(),
	}
	b, err := EncodeRequest(req)
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Only whitelisted keys may appear.
	for _, want := range []string{"model", "messages", "tools", "stream", "stream_options", "thinking"} {
		if _, ok := got[want]; !ok {
			t.Errorf("missing whitelisted key %q in %s", want, b)
		}
	}
	for key := range got {
		switch key {
		case "model", "messages", "tools", "stream", "stream_options", "thinking":
		default:
			t.Errorf("unexpected key %q in %s", key, b)
		}
	}
	if !strings.Contains(string(b), `"thinking":{"type":"disabled"}`) {
		t.Errorf("thinking.type=disabled not expressed: %s", b)
	}
	if !strings.Contains(string(b), `"stream_options":{"include_usage":true}`) {
		t.Errorf("stream_options not expressed: %s", b)
	}
}

func TestEncodeRequestRejects(t *testing.T) {
	cases := []struct {
		name string
		req  *Request
		want error
	}{
		{"nil", nil, ErrInvalidRequest},
		{"empty model", &Request{Model: "", Messages: []Message{{Role: RoleUser, Content: "x"}}}, ErrInvalidRequest},
		{"no messages", &Request{Model: DefaultModel}, ErrInvalidRequest},
		{"bad role", &Request{Model: DefaultModel, Messages: []Message{{Role: "ghost", Content: "x"}}}, ErrUnsupported},
		{"tool message no id", &Request{Model: DefaultModel, Messages: []Message{{Role: RoleTool, Content: "x"}}}, ErrInvalidRequest},
		{"bad tool type", &Request{Model: DefaultModel, Messages: []Message{{Role: RoleUser, Content: "x"}}, Tools: []Tool{{Type: "code"}}}, ErrUnsupported},
		{"bad thinking", &Request{Model: DefaultModel, Messages: []Message{{Role: RoleUser, Content: "x"}}, Thinking: &Thinking{Type: "maybe"}}, ErrUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := EncodeRequest(c.req)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}
