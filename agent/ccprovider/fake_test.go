//go:build linux

package ccprovider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The test binary doubles as the fake `claude`: with CCP_FAKE in its
// environment (passed through Options.ExtraEnv) TestMain runs fakeClaude.
//
// The fake reads the prompt from stdin and acts on its lines:
//
//	TOOL <name> <json>   one tool_use block per line, in one assistant
//	                     message; then real MCP calls, one at a time, in
//	                     block order; then a final text "got: r1|r2".
//	SAY <text>           end_turn with text.
//	HANG                 start a child `sleep`, record both pids, hang.
//	QUOTA / AUTH         fail like the CLI does on a usage limit / bad key.
//	SELFANSWER           after the tool_use turn, print a tool_result itself
//	                     (the CLI moved on without the bridge).
//
// Anything else: end_turn with "echo: <prompt>". On --resume of an unknown
// session it fails with "No conversation found".
func TestMain(m *testing.M) {
	if os.Getenv("CCP_FAKE") != "" {
		os.Exit(fakeClaude())
	}
	os.Exit(m.Run())
}

type fakeRecord struct {
	Args   []string `json:"args"`
	Env    []string `json:"env"`
	Cwd    string   `json:"cwd"`
	Prompt string   `json:"prompt"`
	System string   `json:"system"`
	MCP    string   `json:"mcp"`
	Pid    int      `json:"pid"`
}

func argVal(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

type fakeOut struct {
	mu    sync.Mutex
	w     *bufio.Writer
	msgN  int
	sid   string
	usage map[string]int
}

func (o *fakeOut) line(v any) {
	b, _ := json.Marshal(v)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.w.Write(b)
	o.w.WriteByte('\n')
	o.w.Flush()
}

func (o *fakeOut) ev(e map[string]any) {
	o.line(map[string]any{"type": "stream_event", "event": e, "parent_tool_use_id": nil, "session_id": o.sid})
}

type fakeBlock struct {
	kind  string // text | tool_use | thinking
	text  string
	id    string
	name  string
	input string
}

// message emits one API message the way CLI 2.1.334 does with
// --include-partial-messages: stream events, one assistant line per block
// (each repeating the same id and usage), message_delta, message_stop.
func (o *fakeOut) message(blocks []fakeBlock, stop string) {
	o.msgN++
	id := fmt.Sprintf("msg_%s_%d", o.sid[:8], o.msgN)
	in, out := 100*o.msgN, 10*o.msgN
	o.ev(map[string]any{"type": "message_start", "message": map[string]any{"id": id, "model": "claude-test", "usage": map[string]any{"input_tokens": in, "cache_read_input_tokens": 5, "cache_creation_input_tokens": 7, "output_tokens": 1}}})
	for i, b := range blocks {
		switch b.kind {
		case "text":
			o.ev(map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "text", "text": ""}})
			half := len(b.text) / 2
			o.ev(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": b.text[:half]}})
			o.ev(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": b.text[half:]}})
		case "thinking":
			o.ev(map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "thinking", "thinking": ""}})
			o.ev(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "thinking_delta", "thinking": b.text}})
		case "tool_use":
			o.ev(map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": b.id, "name": b.name, "input": map[string]any{}}})
			half := len(b.input) / 2
			o.ev(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": b.input[:half]}})
			o.ev(map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": b.input[half:]}})
		}
		o.ev(map[string]any{"type": "content_block_stop", "index": i})
		content := map[string]any{"type": b.kind, "text": b.text}
		if b.kind == "tool_use" {
			content = map[string]any{"type": "tool_use", "id": b.id, "name": b.name, "input": json.RawMessage(b.input)}
		}
		o.line(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "session_id": o.sid, "message": map[string]any{
			"id": id, "role": "assistant", "content": []any{content},
			"usage": map[string]any{"input_tokens": in, "output_tokens": 1, "cache_read_input_tokens": 5, "cache_creation_input_tokens": 7},
		}})
	}
	o.ev(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop}, "usage": map[string]any{"output_tokens": out}})
	o.ev(map[string]any{"type": "message_stop"})
}

func (o *fakeOut) result(isError bool, text string) {
	o.line(map[string]any{"type": "result", "subtype": "success", "is_error": isError, "result": text, "session_id": o.sid, "total_cost_usd": 0.01, "usage": map[string]any{"input_tokens": 1}})
}

type mcpClient struct {
	url, authz string
	n          int
}

func (c *mcpClient) call(method string, params any) (map[string]any, error) {
	c.n++
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.n, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, c.url, bytes.NewReader(body))
	req.Header.Set("Authorization", c.authz)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func fakeClaude() int {
	args := os.Args[1:]
	promptB, _ := io.ReadAll(os.Stdin)
	prompt := string(promptB)
	rec := fakeRecord{Args: args, Env: os.Environ(), Prompt: prompt, Pid: os.Getpid()}
	rec.Cwd, _ = os.Getwd()
	if p, ok := argVal(args, "--system-prompt-file"); ok {
		b, _ := os.ReadFile(p)
		rec.System = string(b)
	}
	if p, ok := argVal(args, "--mcp-config"); ok {
		b, _ := os.ReadFile(p)
		rec.MCP = string(b)
	}
	if path := os.Getenv("CCP_RECORD"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			b, _ := json.Marshal(rec)
			f.Write(append(b, '\n'))
			f.Close()
		}
	}
	sid, isNew := argVal(args, "--session-id")
	if !isNew {
		sid, _ = argVal(args, "--resume")
	}
	o := &fakeOut{w: bufio.NewWriter(os.Stdout), sid: sid}
	o.line(map[string]any{"type": "system", "subtype": "init", "session_id": sid, "tools": []string{}})

	// Sessions live as marker files in the config dir.
	marker := os.Getenv("CLAUDE_CONFIG_DIR") + "/fake-session-" + sid
	if !isNew {
		if _, err := os.Stat(marker); err != nil {
			o.result(true, "No conversation found with session ID: "+sid)
			return 1
		}
	}
	_ = os.WriteFile(marker, []byte("x"), 0o600)

	var tools []fakeBlock
	for _, l := range strings.Split(prompt, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(l, "TOOL "):
			parts := strings.SplitN(l, " ", 3)
			tools = append(tools, fakeBlock{kind: "tool_use", id: fmt.Sprintf("toolu_%d", len(tools)+1), name: "mcp__artex__" + parts[1], input: parts[2]})
		case l == "HANG":
			child := exec.Command("sleep", "300")
			child.Start()
			if path := os.Getenv("CCP_PIDS"); path != "" {
				os.WriteFile(path, []byte(fmt.Sprintf("%d %d", os.Getpid(), child.Process.Pid)), 0o600)
			}
			o.message([]fakeBlock{{kind: "text", text: "thinking about it"}}, "")
			time.Sleep(10 * time.Minute)
			return 0
		case l == "QUOTA":
			o.result(true, "Claude AI usage limit reached|1754000000")
			return 1
		case l == "AUTH":
			o.result(true, "Invalid API key · Please run /login")
			return 1
		case strings.HasPrefix(l, "SAY "):
			o.message([]fakeBlock{{kind: "text", text: strings.TrimPrefix(l, "SAY ")}}, "end_turn")
			o.result(false, strings.TrimPrefix(l, "SAY "))
			return 0
		}
	}
	if len(tools) == 0 {
		text := "echo: " + strings.TrimSpace(prompt)
		o.message([]fakeBlock{{kind: "thinking", text: "hmm"}, {kind: "text", text: text}}, "end_turn")
		o.result(false, text)
		return 0
	}

	blocks := append([]fakeBlock{{kind: "text", text: "Calling tools."}}, tools...)
	o.message(blocks, "tool_use")
	if strings.Contains(prompt, "SELFANSWER") {
		o.line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "MCP error -32001: Request timed out", "is_error": true}}}})
		time.Sleep(10 * time.Minute)
		return 0
	}

	var cfg struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	json.Unmarshal([]byte(rec.MCP), &cfg)
	srv := cfg.MCPServers["artex"]
	c := &mcpClient{url: srv.URL, authz: srv.Headers["Authorization"]}
	if _, err := c.call("initialize", map[string]any{"protocolVersion": "2025-06-18"}); err != nil {
		o.result(true, "mcp init: "+err.Error())
		return 1
	}
	if _, err := c.call("tools/list", map[string]any{}); err != nil {
		o.result(true, "mcp list: "+err.Error())
		return 1
	}
	withMeta := os.Getenv("CCP_NO_META") == ""
	var got []string
	for _, t := range tools {
		params := map[string]any{"name": strings.TrimPrefix(t.name, "mcp__artex__"), "arguments": json.RawMessage(t.input)}
		if withMeta {
			params["_meta"] = map[string]any{"claudecode/toolUseId": t.id}
		}
		// Heartbeats while the call is held, as the real CLI prints them.
		stop := make(chan struct{})
		go func() {
			tk := time.NewTicker(50 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-stop:
					return
				case <-tk.C:
					o.line(map[string]any{"type": "tool_progress", "tool_use_id": t.id})
				}
			}
		}()
		res, err := c.call("tools/call", params)
		close(stop)
		if err != nil {
			o.result(true, "mcp call: "+err.Error())
			return 1
		}
		r, _ := res["result"].(map[string]any)
		var texts []string
		if content, ok := r["content"].([]any); ok {
			for _, it := range content {
				if m, ok := it.(map[string]any); ok {
					if s, _ := m["text"].(string); s != "" {
						texts = append(texts, s)
					}
				}
			}
		}
		txt := strings.Join(texts, "+")
		if r["isError"] == true {
			txt = "ERR:" + txt
		}
		got = append(got, txt)
		o.line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": t.id, "content": txt}}}})
	}
	final := "got: " + strings.Join(got, "|")
	o.message([]fakeBlock{{kind: "text", text: final}}, "end_turn")
	o.result(false, final)
	return 0
}

// pidAlive reports whether pid exists and is not a zombie.
func pidAlive(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	f := strings.Fields(string(b))
	return len(f) > 2 && f[2] != "Z"
}
