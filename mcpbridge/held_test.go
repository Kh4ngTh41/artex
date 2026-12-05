package mcpbridge

import (
	"context"
	"encoding/json"
	"testing"
)

func TestHeldModeListAndCall(t *testing.T) {
	type got struct {
		name, input, id string
	}
	var calls []got
	reg := NewRegistry()
	tok, revoke := reg.Register(Binding{Held: &Held{
		Tools: []HeldTool{
			{Name: "record_fact", Description: "Record a fact.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"k": map[string]any{"type": "string"}}}},
			{Name: "bare", Description: "No schema."},
		},
		Call: func(ctx context.Context, name string, input json.RawMessage, toolUseID string) HeldResult {
			if ctx == nil {
				t.Error("nil ctx")
			}
			calls = append(calls, got{name, string(input), toolUseID})
			return HeldResult{IsError: true, Content: []HeldContent{
				{Type: "text", Text: "done"},
				{Type: "image", Data: "aGk=", MimeType: "image/png"},
			}}
		},
	}})
	defer revoke()
	post := func(body string) map[string]any {
		t.Helper()
		return decode(t, doPost(t, reg, mcpPath, "Bearer "+tok, "127.0.0.1:1", body))
	}

	list := post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %v", tools)
	}
	if n := tools[0].(map[string]any)["name"]; n != "record_fact" {
		t.Fatalf("first tool = %v", n)
	}
	if s := tools[1].(map[string]any)["inputSchema"].(map[string]any)["type"]; s != "object" {
		t.Fatalf("default schema = %v", s)
	}

	res := post(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"record_fact","arguments":{"k":"v"},"_meta":{"claudecode/toolUseId":"toolu_1"}}}`)
	r := res["result"].(map[string]any)
	if r["isError"] != true {
		t.Fatalf("isError = %v", r["isError"])
	}
	content := r["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("content = %v", content)
	}
	if c := content[0].(map[string]any); c["type"] != "text" || c["text"] != "done" {
		t.Fatalf("text item = %v", c)
	}
	if c := content[1].(map[string]any); c["type"] != "image" || c["data"] != "aGk=" || c["mimeType"] != "image/png" {
		t.Fatalf("image item = %v", c)
	}
	if _, has := content[1].(map[string]any)["text"]; has {
		t.Fatalf("image item carries text: %v", content[1])
	}
	if len(calls) != 1 || calls[0] != (got{"record_fact", `{"k":"v"}`, "toolu_1"}) {
		t.Fatalf("calls = %+v", calls)
	}

	// No approval is needed in held mode, null arguments become {}, and an
	// unknown tool never reaches Call.
	post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"bare","arguments":null}}`)
	if len(calls) != 2 || calls[1] != (got{"bare", `{}`, ""}) {
		t.Fatalf("calls = %+v", calls)
	}
	unk := post(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"nope"}}`)
	if unk["result"].(map[string]any)["isError"] != true || len(calls) != 2 {
		t.Fatalf("unknown tool: %v, calls %d", unk, len(calls))
	}
}
