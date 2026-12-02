package mcpbridge

import (
	"encoding/json"
	"strings"
)

// MCPConfig returns the --mcp-config JSON pointing Claude at the bridge.
func MCPConfig(baseURL, token string) []byte {
	cfg := map[string]any{
		"mcpServers": map[string]any{
			ServerName: map[string]any{
				"type":    "http",
				"url":     strings.TrimRight(baseURL, "/") + mcpPath,
				"headers": map[string]string{"Authorization": "Bearer " + token},
			},
		},
	}
	out, _ := json.Marshal(cfg)
	return out
}

// HookSettings returns the --settings JSON that runs hookCmd for every
// PreToolUse and PostToolUse event. Keys from extra (e.g. "advisorModel") are
// merged in first; "hooks" is always set last, so no extra key can replace the
// fail-closed guard hook.
func HookSettings(hookCmd []string, timeoutSec int, extra ...map[string]any) []byte {
	quoted := make([]string, len(hookCmd))
	for i, a := range hookCmd {
		quoted[i] = shellQuote(a)
	}
	group := []map[string]any{{
		"matcher": "*",
		"hooks": []map[string]any{{
			"type":    "command",
			"command": strings.Join(quoted, " "),
			"timeout": timeoutSec,
		}},
	}}
	settings := map[string]any{}
	for _, m := range extra {
		for k, v := range m {
			settings[k] = v
		}
	}
	settings["hooks"] = map[string]any{"PreToolUse": group, "PostToolUse": group}
	out, _ := json.Marshal(settings)
	return out
}

// shellQuote quotes s for a POSIX shell; safe words stay bare.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.ContainsRune("-_./:=@%+,", c)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
