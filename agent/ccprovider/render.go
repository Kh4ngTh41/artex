package ccprovider

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/llm"
)

const (
	renderToolInputChars  = 4000
	renderToolResultChars = 16000
)

// fingerprint identifies a message by its structure: role, text, tool_use
// ids and names, tool_result ids. Tool result contents are left out on
// purpose: norma's micro-compaction may clear old results, and the CLI keeps
// its own copy anyway. Thinking blocks are left out (never forwarded).
func fingerprint(m llm.Message) string {
	h := sha256.New()
	h.Write([]byte(m.Role))
	for _, b := range m.Content {
		switch b.Type {
		case llm.BlockText:
			if t := strings.TrimSpace(b.Text); t != "" {
				fmt.Fprintf(h, "\x00t%d:%s", len(t), t)
			}
		case llm.BlockToolUse:
			fmt.Fprintf(h, "\x00u%s\x01%s", b.ID, b.Name)
		case llm.BlockToolResult:
			fmt.Fprintf(h, "\x00r%s", b.ToolUseID)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func fingerprints(msgs []llm.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = fingerprint(m)
	}
	return out
}

func toolResultText(b llm.ContentBlock) string {
	var parts []string
	if b.Text != "" {
		parts = append(parts, b.Text)
	}
	for _, c := range b.Content {
		if c.Type == llm.BlockText && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// userText renders user messages as a prompt: text verbatim, tool results
// labelled (they only appear here when a session is rebuilt).
func userText(msgs []llm.Message) string {
	var parts []string
	for _, m := range msgs {
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockText:
				if t := strings.TrimSpace(b.Text); t != "" {
					parts = append(parts, t)
				}
			case llm.BlockToolResult:
				label := "tool result"
				if b.IsError {
					label = "tool error"
				}
				parts = append(parts, fmt.Sprintf("[%s for %s]\n%s", label, b.ToolUseID, clip(toolResultText(b), renderToolResultChars)))
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// renderHistory renders a conversation as role-tagged text, in the style of
// agent/advisor_tool.go: text verbatim, tool calls as name + input, tool
// results clipped. Thinking is left out.
func renderHistory(msgs []llm.Message) string {
	var sb strings.Builder
	for _, m := range msgs {
		for _, b := range m.Content {
			switch b.Type {
			case llm.BlockText:
				if t := strings.TrimSpace(b.Text); t != "" {
					fmt.Fprintf(&sb, "[%s] %s\n\n", m.Role, t)
				}
			case llm.BlockToolUse:
				fmt.Fprintf(&sb, "[%s tool call %s] %s %s\n\n", m.Role, b.ID, b.Name, clip(string(b.Input), renderToolInputChars))
			case llm.BlockToolResult:
				label := "tool result"
				if b.IsError {
					label = "tool error"
				}
				fmt.Fprintf(&sb, "[%s for %s] %s\n\n", label, b.ToolUseID, clip(strings.TrimSpace(toolResultText(b)), renderToolResultChars))
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

// seedPrompt is the first prompt of a rebuilt session: the history up to the
// last assistant turn as text, then the trailing user messages.
func seedPrompt(msgs []llm.Message) string {
	cut := len(msgs)
	for cut > 0 && msgs[cut-1].Role == llm.RoleUser {
		cut--
	}
	if cut == 0 {
		return userText(msgs)
	}
	var sb strings.Builder
	sb.WriteString("This conversation was restarted. The earlier part is reproduced below as a transcript; ")
	sb.WriteString("tool calls in it already ran and their results are shown. Continue from where it left off.\n\n")
	sb.WriteString("<transcript>\n")
	sb.WriteString(renderHistory(msgs[:cut]))
	sb.WriteString("\n</transcript>\n\n")
	if tail := userText(msgs[cut:]); tail != "" {
		sb.WriteString(tail)
	} else {
		sb.WriteString("Continue.")
	}
	return sb.String()
}
