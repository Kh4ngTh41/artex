package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	actool "github.com/Autumn-27/norma/tool"
)

const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602

	defaultProtocolVersion = "2025-06-18"
	notApprovedText        = "not approved by the ARTEX guard"
)

// rpcRequest keeps the id raw: Claude sends string ids (server/discover) as
// well as numbers, and the response must echo it unchanged.
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// textContent is one MCP content item. Text items always carry "text";
// image items (held mode) carry data and mimeType instead.
type textContent struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

func (c textContent) MarshalJSON() ([]byte, error) {
	if c.Type == "image" {
		return json.Marshal(struct {
			Type     string `json:"type"`
			Data     string `json:"data"`
			MimeType string `json:"mimeType"`
		}{c.Type, c.Data, c.MimeType})
	}
	return json.Marshal(struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}{c.Type, c.Text})
}

type callResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func (r *Registry) serveMCP(w http.ResponseWriter, httpReq *http.Request, e *entry, body []byte) {
	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{Code: codeParseError, Message: "parse error"}})
		return
	}
	if isNotification(req.ID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	if req.Method == "" {
		resp.Error = &rpcError{Code: codeInvalidRequest, Message: "invalid request"}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	switch req.Method {
	case "initialize":
		resp.Result = initializeResult(req.Params)
	case "ping":
		resp.Result = struct{}{}
	case "tools/list":
		resp.Result = map[string]any{"tools": e.listTools()}
	case "tools/call":
		var res callResult
		var rerr *rpcError
		if e.b.Held != nil {
			res, rerr = callHeld(httpReq.Context(), e.b.Held, req.Params)
		} else {
			res, rerr = r.callTool(e, req.Params)
		}
		if rerr != nil {
			resp.Error = rerr
		} else {
			resp.Result = res
		}
	default:
		resp.Error = &rpcError{Code: codeMethodNotFound, Message: "method not found: " + req.Method}
	}
	writeJSON(w, http.StatusOK, resp)
}

func isNotification(id json.RawMessage) bool {
	return len(strings.TrimSpace(string(id))) == 0
}

func initializeResult(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	v := p.ProtocolVersion
	if v == "" {
		v = defaultProtocolVersion
	}
	return map[string]any{
		"protocolVersion": v,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": ServerName, "version": "1"},
	}
}

func (e *entry) listTools() []map[string]any {
	if e.b.Held != nil {
		out := make([]map[string]any, 0, len(e.b.Held.Tools))
		for _, t := range e.b.Held.Tools {
			schema := t.InputSchema
			if len(schema) == 0 {
				schema = map[string]any{"type": "object"}
			}
			out = append(out, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": schema})
		}
		return out
	}
	out := make([]map[string]any, 0, len(e.b.Tools))
	for _, t := range e.b.Tools {
		if t == nil {
			continue
		}
		schema := t.InputSchema()
		if len(schema) == 0 {
			schema = map[string]any{"type": "object"}
		}
		// Same merge as norma's tool.Registry.Schemas.
		desc := t.Description()
		if p := t.Prompt(); p != "" {
			desc += "\n\n" + p
		}
		out = append(out, map[string]any{
			"name":        t.Name(),
			"description": desc,
			"inputSchema": schema,
		})
	}
	return out
}

func errorResult(msg string) callResult {
	return callResult{Content: []textContent{{Type: "text", Text: msg}}, IsError: true}
}

func (r *Registry) callTool(e *entry, params json.RawMessage) (callResult, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return callResult{}, &rpcError{Code: codeInvalidParams, Message: "invalid tools/call params"}
	}
	toolUseID, _ := p.Meta["claudecode/toolUseId"].(string)
	t, known := e.tools[p.Name]
	if !known {
		return errorResult("unknown tool: " + p.Name), nil
	}
	if !r.consumeApproval(e, toolUseID, p.Name, p.Arguments) {
		return errorResult(notApprovedText), nil
	}
	input := rawOrEmpty(p.Arguments)
	return runTool(e, t, toolUseID, input), nil
}

// callHeld hands a tools/call to a held-mode binding and waits for its result.
func callHeld(ctx context.Context, h *Held, params json.RawMessage) (callResult, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      map[string]any  `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return callResult{}, &rpcError{Code: codeInvalidParams, Message: "invalid tools/call params"}
	}
	toolUseID, _ := p.Meta["claudecode/toolUseId"].(string)
	known := false
	for _, t := range h.Tools {
		if t.Name == p.Name {
			known = true
			break
		}
	}
	if !known || h.Call == nil {
		return errorResult("unknown tool: " + p.Name), nil
	}
	res := h.Call(ctx, p.Name, json.RawMessage(rawOrEmpty(p.Arguments)), toolUseID)
	out := callResult{IsError: res.IsError, Content: make([]textContent, 0, len(res.Content))}
	for _, c := range res.Content {
		if c.Type == "image" {
			out.Content = append(out.Content, textContent{Type: "image", Data: c.Data, MimeType: c.MimeType})
			continue
		}
		out.Content = append(out.Content, textContent{Type: "text", Text: c.Text})
	}
	if len(out.Content) == 0 {
		// MCP clients expect at least one content item.
		out.Content = []textContent{{Type: "text"}}
	}
	return out, nil
}

// runTool executes t, recovering panics as tool errors. Errors and panics go
// through the same cap and frame as ordinary output, as in norma's harness.
func runTool(e *entry, t actool.CoreTool, toolUseID string, input []byte) callResult {
	tc := &actool.ToolContext{ToolUseID: toolUseID, WorkingDir: e.b.WorkDir, OutputDir: e.b.OutputDir, Env: e.b.Env}
	res := invoke(e, t, tc, input)
	// Same choke point as norma's harness: cap, then frame tool-derived text.
	text := actool.CaptureOnce(tc, res.Flatten())
	if e.b.Untrusted {
		framed, ferr := frameUntrusted(text)
		if ferr != nil {
			return errorResult("Error: cannot frame tool output as untrusted: " + ferr.Error())
		}
		text = framed
	}
	out := callResult{Content: []textContent{{Type: "text", Text: text}}, IsError: res.IsError}
	// Result.Extra is the host's privileged channel (e.g. Skill instructions);
	// norma does not frame it, so it rides along unframed.
	for _, m := range res.Extra {
		if s := m.Text(); s != "" {
			out.Content = append(out.Content, textContent{Type: "text", Text: s})
		}
	}
	return out
}

func invoke(e *entry, t actool.CoreTool, tc *actool.ToolContext, input []byte) (res actool.Result) {
	defer func() {
		if v := recover(); v != nil {
			res = actool.Errorf(fmt.Sprintf("Error: tool %s panicked: %v", t.Name(), v))
		}
	}()
	res, err := t.Call(e.b.Ctx, json.RawMessage(input), tc)
	if err != nil {
		return actool.Errorf("Error: " + err.Error())
	}
	return res
}
