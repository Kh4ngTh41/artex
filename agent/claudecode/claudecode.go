// Package claudecode runs one headless Claude Code turn (`claude -p`) as a
// child process and decodes its stream-json output into typed events.
//
// The package has no ARTEX dependencies. It owns the process lifecycle only:
// argument construction, the per-run files, the session flag choice
// (--session-id versus --resume), the isolated child environment, and the
// process-group teardown on timeout or cancellation. Guarding tool calls,
// exposing ARTEX tools and mapping events to activities live elsewhere
// (see docs/claude-code-worker.md).
package claudecode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config is the backend-wide configuration shared by every run.
type Config struct {
	Bin             string          // CLI path; "" means "claude" on PATH
	Model           string          // --model; "" omits the flag
	Effort          string          // --effort; "" omits the flag
	MaxBudgetUSD    float64         // --max-budget-usd; 0 omits the flag
	ConfigDir       string          // becomes CLAUDE_CONFIG_DIR; must be persistent
	Env             []string        // extra child env, e.g. ANTHROPIC_API_KEY, proxy vars
	BuiltinTools    []string        // --tools; nil omits the flag, empty passes --tools ""
	DisallowedTools []string        // --disallowed-tools; empty omits the flag
	Agents          json.RawMessage // optional --agents JSON; nil = none
}

// RunSpec describes one turn of one session.
type RunSpec struct {
	SessionKey   string        // stable key, e.g. agent.WorkerSessionID(...)
	WorkDir      string        // child cwd (must be stable per session)
	SystemAppend string        // written to a file, passed via --append-system-prompt-file
	Prompt       string        // the user turn
	MCPConfig    []byte        // JSON, written to a file for --mcp-config
	Settings     []byte        // JSON, written to a file for --settings
	Timeout      time.Duration // wall clock; 0 = none
	KillGrace    time.Duration // SIGTERM -> SIGKILL delay; 0 = 5s
}

// EventKind classifies an Event.
type EventKind string

// Event kinds emitted by Run.
const (
	EventText       EventKind = "text"
	EventThinking   EventKind = "thinking"
	EventToolUse    EventKind = "tool_use"
	EventToolResult EventKind = "tool_result"
	EventUsage      EventKind = "usage" // usage of one API call, once per message id
	EventResult     EventKind = "result"
)

// Usage is a token count. CacheWriteTokens maps cache_creation_input_tokens
// and CacheReadTokens maps cache_read_input_tokens.
type Usage struct{ InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens int }

// ModelUsage is one model's share of a run, from result.modelUsage. It is the
// only place an advisor model's tokens appear (they are not in result.usage).
type ModelUsage struct {
	Usage
	CostUSD float64
}

// Event is one decoded stream-json item, delivered to the onEvent callback in
// stream order.
type Event struct {
	Kind            EventKind
	Text            string          // text/thinking content, tool_result output
	ToolName        string          // tool_use
	ToolUseID       string          // tool_use, tool_result
	Input           json.RawMessage // tool_use input
	IsError         bool            // tool_result error flag
	ParentToolUseID string          // set for subagent events
	Usage           *Usage          // usage, result
}

// Result is the outcome of a run. Classify it on IsError, StopReason and
// ExitCode, never on Subtype alone: a run that is not logged in ends with
// Subtype "success", IsError true and exit code 1.
type Result struct {
	Subtype    string
	IsError    bool
	StopReason string
	Text       string
	CostUSD    float64
	NumTurns   int
	SessionID  string
	Usage      Usage
	// ModelUsage is keyed by model id; nil when the CLI did not report it.
	// Run converts it and CostUSD to this invocation's share (see perInvocation).
	ModelUsage map[string]ModelUsage
	ExitCode   int
	Stderr     string // last 4 KiB
}

// ErrTimeout is returned by Run when RunSpec.Timeout elapsed before the child
// exited.
var ErrTimeout = errors.New("claudecode: wall-clock budget exceeded")

// sessionNamespace is the fixed UUIDv5 namespace for ARTEX session keys.
// Changing it orphans every existing transcript.
const sessionNamespace = "2b6f4c1e-8d3a-5f7b-9c2e-a41d6e0b7f35"

const (
	defaultBin       = "claude"
	defaultKillGrace = 5 * time.Second
	stderrTailBytes  = 4 << 10
	// diagKeepBytes bounds the diagnostics kept for retry detection.
	diagKeepBytes = 64 << 10
	// drainWait bounds how long Run waits for the output pipes to close after
	// the child exited (a descendant that escaped the group may hold them).
	drainWait = 2 * time.Second
)

// Markers the CLI prints when the session flag does not match the transcript
// state.
const (
	markerInUse  = "already in use"
	markerNoConv = "No conversation found"
)

// SessionUUID maps a stable session key to a UUIDv5 in a fixed ARTEX
// namespace, so the same key always resumes the same Claude Code session.
func SessionUUID(key string) string {
	ns := parseUUID(sessionNamespace)
	h := sha1.New()
	h.Write(ns[:])
	h.Write([]byte(key))
	var u [16]byte
	copy(u[:], h.Sum(nil))
	u[6] = (u[6] & 0x0f) | 0x50 // version 5
	u[8] = (u[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16])
}

func parseUUID(s string) [16]byte {
	var u [16]byte
	hex := strings.ReplaceAll(s, "-", "")
	for i := range u {
		b, err := strconv.ParseUint(hex[2*i:2*i+2], 16, 8)
		if err != nil {
			panic("claudecode: bad namespace uuid")
		}
		u[i] = byte(b)
	}
	return u
}

// Run executes one turn and streams decoded events to onEvent (which may be
// nil). It returns:
//
//   - (*Result, nil) when a result event arrived, even if Result.IsError;
//   - (partial *Result, ErrTimeout) when RunSpec.Timeout elapsed;
//   - (partial *Result, ctx.Err()) when ctx was cancelled;
//   - (partial *Result, error) naming the exit code and stderr tail when the
//     child exited without a result event.
//
// The session flag is chosen from the transcript state; when the CLI rejects
// it ("already in use" / "No conversation found") before any assistant event,
// Run retries once with the other flag.
func Run(ctx context.Context, cfg Config, spec RunSpec, onEvent func(Event)) (*Result, error) {
	if cfg.ConfigDir == "" {
		return nil, errors.New("claudecode: Config.ConfigDir is required")
	}
	if spec.SessionKey == "" {
		return nil, errors.New("claudecode: RunSpec.SessionKey is required")
	}
	if onEvent == nil {
		onEvent = func(Event) {}
	}
	if spec.KillGrace <= 0 {
		spec.KillGrace = defaultKillGrace
	}
	var deadline time.Time // zero = none; one deadline covers both attempts
	if spec.Timeout > 0 {
		deadline = time.Now().Add(spec.Timeout)
	}
	res, err := runWithDeadline(ctx, cfg, spec, onEvent, deadline)
	if res != nil {
		perInvocation(cfg.ConfigDir, SessionUUID(spec.SessionKey), res)
	}
	return res, err
}

// usageSnapshot is the session-cumulative cost and per-model usage reported by
// the last result line of a session.
type usageSnapshot struct {
	CostUSD    float64               `json:"cost_usd"`
	ModelUsage map[string]ModelUsage `json:"model_usage"`
}

// perInvocation turns the session-cumulative fields of a result line into this
// invocation's share. On --resume the CLI reports total_cost_usd and
// modelUsage summed over the whole session (verified on 2.1.334), while usage
// and num_turns cover the invocation only. The previous totals are kept in
// <ConfigDir>/usage/<session uuid>.json. A total lower than the snapshot (the
// session was started afresh) is taken as is.
func perInvocation(configDir, id string, res *Result) {
	if res.CostUSD == 0 && len(res.ModelUsage) == 0 {
		return
	}
	path := filepath.Join(configDir, "usage", id+".json")
	var prev usageSnapshot
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &prev)
	}
	cur := usageSnapshot{CostUSD: res.CostUSD, ModelUsage: res.ModelUsage}
	if b, err := json.Marshal(cur); err == nil {
		if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
			_ = os.WriteFile(path, b, 0o600)
		}
	}
	if res.CostUSD >= prev.CostUSD {
		res.CostUSD -= prev.CostUSD
	}
	if len(res.ModelUsage) == 0 {
		return
	}
	out := make(map[string]ModelUsage, len(res.ModelUsage))
	for m, u := range res.ModelUsage {
		p, ok := prev.ModelUsage[m]
		if ok && u.InputTokens >= p.InputTokens && u.OutputTokens >= p.OutputTokens &&
			u.CacheReadTokens >= p.CacheReadTokens && u.CacheWriteTokens >= p.CacheWriteTokens && u.CostUSD >= p.CostUSD {
			u = ModelUsage{Usage: Usage{
				InputTokens:      u.InputTokens - p.InputTokens,
				OutputTokens:     u.OutputTokens - p.OutputTokens,
				CacheReadTokens:  u.CacheReadTokens - p.CacheReadTokens,
				CacheWriteTokens: u.CacheWriteTokens - p.CacheWriteTokens,
			}, CostUSD: u.CostUSD - p.CostUSD}
		}
		if u.Usage != (Usage{}) {
			out[m] = u
		}
	}
	res.ModelUsage = out
}

func runWithDeadline(ctx context.Context, cfg Config, spec RunSpec, onEvent func(Event), deadline time.Time) (*Result, error) {
	id := SessionUUID(spec.SessionKey)
	runDir := filepath.Join(cfg.ConfigDir, "runs", id)
	files, err := writeRunFiles(runDir, spec)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(runDir)

	resume := transcriptExists(cfg.ConfigDir, id)
	for attempt := 0; ; attempt++ {
		args := buildArgs(cfg, spec, files, id, resume)
		out := runOnce(ctx, cfg, spec, args, onEvent, deadline)
		if attempt == 0 && out.sessionMismatch() {
			resume = !resume
			continue
		}
		return out.finish(ctx)
	}
}

// runFiles holds the paths of the per-run files; "" means not written.
type runFiles struct{ mcp, settings, system string }

func writeRunFiles(dir string, spec RunSpec) (runFiles, error) {
	var f runFiles
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return f, fmt.Errorf("claudecode: create run dir: %w", err)
	}
	write := func(name string, data []byte) (string, error) {
		p := filepath.Join(dir, name)
		// Remove a stale file first so the mode below always applies.
		_ = os.Remove(p)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return "", fmt.Errorf("claudecode: write %s: %w", name, err)
		}
		return p, nil
	}
	var err error
	if len(spec.MCPConfig) > 0 {
		if f.mcp, err = write("mcp.json", spec.MCPConfig); err != nil {
			os.RemoveAll(dir)
			return f, err
		}
	}
	if len(spec.Settings) > 0 {
		if f.settings, err = write("settings.json", spec.Settings); err != nil {
			os.RemoveAll(dir)
			return f, err
		}
	}
	if spec.SystemAppend != "" {
		if f.system, err = write("system.md", []byte(spec.SystemAppend)); err != nil {
			os.RemoveAll(dir)
			return f, err
		}
	}
	return f, nil
}

// transcriptExists reports whether <configDir>/projects/*/<id>.jsonl exists.
func transcriptExists(configDir, id string) bool {
	m, _ := filepath.Glob(filepath.Join(configDir, "projects", "*", id+".jsonl"))
	return len(m) > 0
}

// buildArgs assembles the argv in the order the spec pins. The prompt comes
// first: an empty `--tools ""` would otherwise swallow it. --allowedTools and
// --dangerously-skip-permissions are never passed; the PreToolUse hook's
// explicit allow is the only grant.
func buildArgs(cfg Config, spec RunSpec, f runFiles, id string, resume bool) []string {
	a := []string{"-p", spec.Prompt,
		"--output-format", "stream-json", "--verbose",
		"--setting-sources", "",
		"--strict-mcp-config",
	}
	if cfg.Model != "" {
		a = append(a, "--model", cfg.Model)
	}
	if cfg.Effort != "" {
		a = append(a, "--effort", cfg.Effort)
	}
	if cfg.MaxBudgetUSD > 0 {
		a = append(a, "--max-budget-usd", strconv.FormatFloat(cfg.MaxBudgetUSD, 'f', -1, 64))
	}
	if f.settings != "" {
		a = append(a, "--settings", f.settings)
	}
	if f.mcp != "" {
		a = append(a, "--mcp-config", f.mcp)
	}
	if f.system != "" {
		a = append(a, "--append-system-prompt-file", f.system)
	}
	if cfg.BuiltinTools != nil {
		a = append(a, "--tools", strings.Join(cfg.BuiltinTools, ","))
	}
	if len(cfg.DisallowedTools) > 0 {
		a = append(a, "--disallowed-tools", strings.Join(cfg.DisallowedTools, ","))
	}
	if cfg.Agents != nil {
		a = append(a, "--agents", string(cfg.Agents), "--forward-subagent-text")
	}
	if resume {
		a = append(a, "--resume", id)
	} else {
		a = append(a, "--session-id", id)
	}
	return a
}

// childEnv builds the child environment from scratch. The parent's
// environment is not inherited beyond PATH, HOME, LANG and TMPDIR.
func childEnv(cfg Config) []string {
	var env []string
	for _, k := range []string{"PATH", "HOME", "LANG", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, "CLAUDE_CONFIG_DIR="+cfg.ConfigDir)
	return append(env, cfg.Env...)
}

// attempt is the outcome of one child process.
type attempt struct {
	result       *Result // non-nil once a result event arrived
	sawAssistant bool
	exitCode     int
	waitErr      error
	startErr     error
	timedOut     bool
	cancelled    bool
	diag         tailBuffer // stderr plus non-JSON stdout lines
}

// sessionMismatch reports whether the CLI rejected the session flag before
// doing any work, so the other flag should be tried.
func (o *attempt) sessionMismatch() bool {
	if o.startErr != nil || o.timedOut || o.cancelled || o.sawAssistant {
		return false
	}
	if o.result != nil && !o.result.IsError {
		return false
	}
	text := o.diag.String()
	if o.result != nil {
		text += "\n" + o.result.Text
	}
	return strings.Contains(text, markerInUse) || strings.Contains(text, markerNoConv)
}

func (o *attempt) finish(ctx context.Context) (*Result, error) {
	if o.startErr != nil {
		return nil, o.startErr
	}
	res := o.result
	if res == nil {
		res = &Result{}
	}
	res.ExitCode = o.exitCode
	res.Stderr = o.diag.Tail(stderrTailBytes)
	switch {
	case o.cancelled:
		return res, ctx.Err()
	case o.timedOut:
		return res, ErrTimeout
	case o.result != nil:
		return res, nil
	default:
		msg := fmt.Sprintf("claudecode: exited with code %d without a result", o.exitCode)
		if o.waitErr != nil && o.exitCode < 0 {
			msg += " (" + o.waitErr.Error() + ")"
		}
		if t := strings.TrimSpace(res.Stderr); t != "" {
			msg += ": " + t
		}
		return res, errors.New(msg)
	}
}

func runOnce(ctx context.Context, cfg Config, spec RunSpec, args []string, onEvent func(Event), deadline time.Time) *attempt {
	o := &attempt{exitCode: -1}
	if err := ctx.Err(); err != nil {
		o.cancelled = true
		return o
	}
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		o.timedOut = true
		return o
	}

	bin := cfg.Bin
	if bin == "" {
		bin = defaultBin
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = spec.WorkDir
	cmd.Env = childEnv(cfg)
	setProcessGroup(cmd)

	devnull, err := os.Open(os.DevNull)
	if err != nil {
		o.startErr = fmt.Errorf("claudecode: open %s: %w", os.DevNull, err)
		return o
	}
	defer devnull.Close()
	cmd.Stdin = devnull

	// Plain pipes (not StdoutPipe) so Wait does not block on a descendant
	// that still holds the write end.
	outR, outW, err := os.Pipe()
	if err != nil {
		o.startErr = fmt.Errorf("claudecode: pipe: %w", err)
		return o
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		outR.Close()
		outW.Close()
		o.startErr = fmt.Errorf("claudecode: pipe: %w", err)
		return o
	}
	cmd.Stdout, cmd.Stderr = outW, errW
	if err := cmd.Start(); err != nil {
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		o.startErr = fmt.Errorf("claudecode: start %s: %w", bin, err)
		return o
	}
	outW.Close()
	errW.Close()

	var mu sync.Mutex // guards o.diag
	var readers sync.WaitGroup
	readers.Add(2)
	go func() {
		defer readers.Done()
		buf := make([]byte, 4096)
		for {
			n, err := errR.Read(buf)
			if n > 0 {
				mu.Lock()
				o.diag.Write(buf[:n])
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		defer readers.Done()
		d := decoder{onEvent: onEvent, attempt: o}
		r := bufio.NewReaderSize(outR, 64<<10)
		for {
			line, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 && !d.handle(line) {
				mu.Lock()
				o.diag.Write(line)
				if line[len(line)-1] != '\n' {
					o.diag.Write([]byte{'\n'})
				}
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	// Watchdog: on cancel or deadline, SIGTERM the group, SIGKILL after grace.
	exited := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		var timer <-chan time.Time
		if !deadline.IsZero() {
			t := time.NewTimer(time.Until(deadline))
			defer t.Stop()
			timer = t.C
		}
		select {
		case <-exited:
			return
		case <-ctx.Done():
			mu.Lock()
			o.cancelled = true
			mu.Unlock()
		case <-timer:
			mu.Lock()
			o.timedOut = true
			mu.Unlock()
		}
		terminateGroup(cmd)
		g := time.NewTimer(spec.KillGrace)
		defer g.Stop()
		select {
		case <-exited:
		case <-g.C:
			killGroup(cmd)
		}
	}()

	o.waitErr = cmd.Wait()
	close(exited)
	<-watchDone
	if cmd.ProcessState != nil {
		o.exitCode = cmd.ProcessState.ExitCode()
	}
	// The leader is gone; reap any descendants left in its group so they
	// release the pipes and do not outlive the run.
	killGroup(cmd)

	drained := make(chan struct{})
	go func() { readers.Wait(); close(drained) }()
	select {
	case <-drained:
	case <-time.After(drainWait):
		// A descendant escaped the group and holds a pipe; stop reading.
		outR.Close()
		errR.Close()
		<-drained
	}
	outR.Close()
	errR.Close()
	return o
}

// decoder turns stream-json lines into events.
type decoder struct {
	onEvent func(Event)
	attempt *attempt
	// usageSeen holds the API message ids whose usage was already emitted: the
	// CLI prints one assistant line per content block, each repeating the usage
	// of the same API call.
	usageSeen map[string]bool
}

type envelope struct {
	Type            string          `json:"type"`
	Subtype         string          `json:"subtype"`
	ParentToolUseID *string         `json:"parent_tool_use_id"`
	Message         json.RawMessage `json:"message"`

	// result fields
	IsError      bool       `json:"is_error"`
	StopReason   string     `json:"stop_reason"`
	Result       string     `json:"result"`
	TotalCostUSD float64    `json:"total_cost_usd"`
	NumTurns     int        `json:"num_turns"`
	SessionID    string     `json:"session_id"`
	Usage        *wireUsage `json:"usage"`
	// modelUsage uses camelCase keys, unlike usage.
	ModelUsage map[string]wireModelUsage `json:"modelUsage"`
}

type wireModelUsage struct {
	InputTokens              int     `json:"inputTokens"`
	OutputTokens             int     `json:"outputTokens"`
	CacheReadInputTokens     int     `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int     `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
}

type wireUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
}

func (w *wireUsage) toUsage() Usage {
	return Usage{
		InputTokens:      w.InputTokens,
		OutputTokens:     w.OutputTokens,
		CacheReadTokens:  w.CacheReadInputTokens,
		CacheWriteTokens: w.CacheCreationInputTokens,
	}
}

type wireMessage struct {
	ID      string      `json:"id"`
	Content []wireBlock `json:"content"`
	Usage   *wireUsage  `json:"usage"`
}

type wireBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// handle decodes one line. It returns false when the line is not a JSON
// object (the caller keeps it for diagnostics). Unknown types are ignored.
func (d *decoder) handle(line []byte) bool {
	var env envelope
	if err := json.Unmarshal(line, &env); err != nil || env.Type == "" {
		return false
	}
	parent := ""
	if env.ParentToolUseID != nil {
		parent = *env.ParentToolUseID
	}
	switch env.Type {
	case "assistant":
		var m wireMessage
		if json.Unmarshal(env.Message, &m) != nil {
			return true
		}
		d.attempt.sawAssistant = true
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				d.onEvent(Event{Kind: EventText, Text: b.Text, ParentToolUseID: parent})
			case "thinking":
				d.onEvent(Event{Kind: EventThinking, Text: b.Thinking, ParentToolUseID: parent})
			case "tool_use":
				d.onEvent(Event{Kind: EventToolUse, ToolName: b.Name, ToolUseID: b.ID, Input: b.Input, ParentToolUseID: parent})
			}
		}
		if m.Usage != nil && (m.ID == "" || !d.usageSeen[m.ID]) {
			if m.ID != "" {
				if d.usageSeen == nil {
					d.usageSeen = map[string]bool{}
				}
				d.usageSeen[m.ID] = true
			}
			u := m.Usage.toUsage()
			d.onEvent(Event{Kind: EventUsage, Usage: &u, ParentToolUseID: parent})
		}
	case "user":
		var m wireMessage
		if json.Unmarshal(env.Message, &m) != nil {
			return true
		}
		for _, b := range m.Content {
			if b.Type != "tool_result" {
				continue
			}
			d.onEvent(Event{Kind: EventToolResult, ToolUseID: b.ToolUseID, Text: toolResultText(b.Content), IsError: b.IsError, ParentToolUseID: parent})
		}
	case "result":
		res := &Result{
			Subtype:    env.Subtype,
			IsError:    env.IsError,
			StopReason: env.StopReason,
			Text:       env.Result,
			CostUSD:    env.TotalCostUSD,
			NumTurns:   env.NumTurns,
			SessionID:  env.SessionID,
		}
		if env.Usage != nil {
			res.Usage = env.Usage.toUsage()
		}
		for model, mu := range env.ModelUsage {
			if res.ModelUsage == nil {
				res.ModelUsage = make(map[string]ModelUsage, len(env.ModelUsage))
			}
			res.ModelUsage[model] = ModelUsage{
				Usage: Usage{
					InputTokens:      mu.InputTokens,
					OutputTokens:     mu.OutputTokens,
					CacheReadTokens:  mu.CacheReadInputTokens,
					CacheWriteTokens: mu.CacheCreationInputTokens,
				},
				CostUSD: mu.CostUSD,
			}
		}
		d.attempt.result = res
		// A session-flag rejection is retried; do not surface its result.
		if !d.attempt.sawAssistant && res.IsError &&
			(strings.Contains(res.Text, markerInUse) || strings.Contains(res.Text, markerNoConv)) {
			return true
		}
		u := res.Usage
		d.onEvent(Event{Kind: EventResult, Text: res.Text, IsError: res.IsError, Usage: &u})
	}
	return true
}

// toolResultText flattens tool_result content: a plain string, or an array of
// blocks whose text parts are joined with newlines.
func toolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []wireBlock
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return string(raw)
}

// tailBuffer keeps the last diagKeepBytes written to it.
type tailBuffer struct{ b []byte }

func (t *tailBuffer) Write(p []byte) {
	t.b = append(t.b, p...)
	if n := len(t.b) - diagKeepBytes; n > 0 {
		t.b = append(t.b[:0], t.b[n:]...)
	}
}

func (t *tailBuffer) String() string { return string(t.b) }

// Tail returns the last n bytes.
func (t *tailBuffer) Tail(n int) string {
	if len(t.b) <= n {
		return string(t.b)
	}
	return string(t.b[len(t.b)-n:])
}
