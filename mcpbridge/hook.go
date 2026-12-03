package mcpbridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const mcpPrefix = "mcp__"

// hookPayload is the subset of the Claude Code hook payload the bridge reads.
type hookPayload struct {
	HookEventName string          `json:"hook_event_name"`
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
	ToolUseID     string          `json:"tool_use_id"`
	ToolResponse  json.RawMessage `json:"tool_response"`
	AgentID       string          `json:"agent_id"`
	AgentType     string          `json:"agent_type"`
}

type preToolUseOutput struct {
	HookEventName            string          `json:"hookEventName"`
	PermissionDecision       string          `json:"permissionDecision"`
	PermissionDecisionReason string          `json:"permissionDecisionReason,omitempty"`
	UpdatedInput             json.RawMessage `json:"updatedInput,omitempty"`
}

type hookResponse struct {
	HookSpecificOutput *preToolUseOutput `json:"hookSpecificOutput,omitempty"`
}

func denyDecision(msg string) hookResponse {
	return hookResponse{HookSpecificOutput: &preToolUseOutput{
		HookEventName:            "PreToolUse",
		PermissionDecision:       "deny",
		PermissionDecisionReason: msg,
	}}
}

// mapToolName resolves a Claude tool name to the name the guard sees. ok is
// false when the tool is not allowed at all.
func (e *entry) mapToolName(claudeName string) (name string, isMCP bool, reason string) {
	if strings.HasPrefix(claudeName, mcpPrefix) {
		x, ok := strings.CutPrefix(claudeName, mcpPrefix+ServerName+"__")
		if !ok {
			return "", true, fmt.Sprintf("tool %q is not provided by ARTEX", claudeName)
		}
		if _, known := e.tools[x]; !known {
			return "", true, fmt.Sprintf("unknown ARTEX tool %q", x)
		}
		return x, true, ""
	}
	if !builtinAllow[claudeName] {
		return "", false, fmt.Sprintf("built-in tool %q is not allowed in ARTEX runs", claudeName)
	}
	return claudeName, false, ""
}

func (r *Registry) serveHook(w http.ResponseWriter, _ *http.Request, e *entry, body []byte) {
	var p hookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		// Unknown event: deny is the safe answer; Claude ignores it for
		// non-PreToolUse events.
		writeJSON(w, http.StatusOK, denyDecision("ARTEX bridge: malformed hook payload"))
		return
	}
	switch p.HookEventName {
	case "PreToolUse":
		writeJSON(w, http.StatusOK, r.preToolUse(e, p))
	case "PostToolUse":
		r.postToolUse(e, p)
		writeJSON(w, http.StatusOK, struct{}{})
	default:
		writeJSON(w, http.StatusOK, struct{}{})
	}
}

func (r *Registry) preToolUse(e *entry, p hookPayload) (resp hookResponse) {
	defer func() {
		if v := recover(); v != nil {
			resp = denyDecision(fmt.Sprintf("ARTEX guard failed: %v", v))
		}
	}()
	name, _, reason := e.mapToolName(p.ToolName)
	if reason != "" {
		return denyDecision(reason)
	}
	if _, ok := canonicalJSON(p.ToolInput); !ok {
		return denyDecision("ARTEX bridge: tool input is not valid JSON")
	}
	// The guard sees the input bytes as Claude sent them; hashing
	// canonicalises separately.
	input := rawOrEmpty(p.ToolInput)
	effective := input
	var updated []byte
	if e.b.Hooks != nil {
		block, msg, upd := e.b.Hooks.PreToolUse(e.b.Ctx, name, input)
		if block {
			if msg == "" {
				msg = "blocked by the ARTEX guard"
			}
			return denyDecision(msg)
		}
		if len(upd) > 0 {
			if !isJSONObject(upd) {
				return denyDecision("ARTEX guard returned an invalid rewritten input")
			}
			updated = upd
			effective = upd
		}
	}
	r.recordApproval(e, p.ToolUseID, name, effective)
	return hookResponse{HookSpecificOutput: &preToolUseOutput{
		HookEventName:      "PreToolUse",
		PermissionDecision: "allow",
		UpdatedInput:       updated,
	}}
}

func (r *Registry) postToolUse(e *entry, p hookPayload) {
	if e.b.Hooks == nil {
		return
	}
	defer func() { _ = recover() }()
	name, _, reason := e.mapToolName(p.ToolName)
	if reason != "" {
		name = p.ToolName
	}
	text, isErr := responseText(p.ToolResponse)
	raw, _ := json.Marshal(text)
	e.b.Hooks.PostToolUse(e.b.Ctx, name, rawOrEmpty(p.ToolInput), raw, isErr)
}

// responseText flattens a tool_response of any shape into text, mirroring
// what norma hands PostToolUse (a JSON string of the flattened output). It
// reports an error flag when the response carries one.
func responseText(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var sb strings.Builder
		for _, b := range blocks {
			if b.Type == "text" {
				sb.WriteString(b.Text)
			}
		}
		return sb.String(), false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return string(raw), false
	}
	isErr := boolField(obj, "is_error") || boolField(obj, "isError")
	var stdout, stderr string
	_, hasOut := obj["stdout"]
	_, hasErr := obj["stderr"]
	if hasOut || hasErr {
		_ = json.Unmarshal(obj["stdout"], &stdout)
		_ = json.Unmarshal(obj["stderr"], &stderr)
		if stderr != "" {
			if stdout != "" {
				stdout += "\n"
			}
			stdout += stderr
		}
		return stdout, isErr
	}
	if c, ok := obj["content"]; ok {
		if t, _ := responseText(c); t != "" {
			return t, isErr
		}
	}
	return string(raw), isErr
}

func boolField(obj map[string]json.RawMessage, k string) bool {
	var b bool
	return json.Unmarshal(obj[k], &b) == nil && b
}

func isJSONObject(b []byte) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(b, &m) == nil && m != nil
}

func rawOrEmpty(b []byte) []byte {
	if t := strings.TrimSpace(string(b)); t == "" || t == "null" {
		return []byte("{}")
	}
	return b
}
