package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent/claudecode"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/artex/llmrec"
	"github.com/Autumn-27/artex/mcpbridge"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// ClaudeCodeBackend runs worker intents in a headless Claude Code session
// instead of a norma agentcore session (docs/claude-code-worker.md). The engine,
// claim, guard, proxy and graph tools are unchanged: ARTEX tools reach Claude
// over the MCP bridge, and every tool call (built-in or ARTEX) is decided by the
// guard through the PreToolUse hook relay.
type ClaudeCodeBackend struct {
	Config         claudecode.Config
	Registry       *mcpbridge.Registry
	BridgeURL      string   // e.g. http://127.0.0.1:8787 (the ARTEX listen address, loopback)
	HookCmd        []string // e.g. [/path/to/artex cc-hook]; url and token are appended per run
	HookTimeoutSec int
	Subagents      bool
	// PG receives the run's llm_usage rows (token stats); nil = budget metering only.
	PG *db.DB
	// APIKey is the env fallback key (ARTEX_CC_API_KEY, else ANTHROPIC_API_KEY);
	// "" = none. Config.Env never carries it: claudeRunConfig sets the key per run.
	APIKey string
	// Resolve returns the worker's resolved main and advisor LLM profiles for one
	// run of taskID (docs/advisor-model.md §5.3). nil = env settings only.
	Resolve func(ctx context.Context, taskID int64) ClaudeCodeModels
}

// ClaudeCodeModels is what the server resolved for one Claude Code worker run.
// Main follows the worker's usual precedence (agent binding → task chain →
// global); Advisor is the worker's advisor profile.
type ClaudeCodeModels struct {
	Main      Config
	MainOK    bool
	Advisor   Config
	AdvisorOK bool
}

// defaultAnthropicBaseURL is the endpoint the CLI uses without ANTHROPIC_BASE_URL.
const defaultAnthropicBaseURL = "https://api.anthropic.com"

// claudeRunSettings is the per-run model, key and endpoint choice.
type claudeRunSettings struct {
	cfg          claudecode.Config
	advisorModel string // "" = no advisorModel in --settings
	apiHost      string // host of a non-default ANTHROPIC_BASE_URL; "" = default endpoint
	// advisorIgnored names a bound advisor profile this backend cannot use.
	advisorIgnored string
}

// claudeRunConfig applies the resolved profiles to the backend config for one
// run. An Anthropic-format main profile with a key supplies the model, the key
// and a non-default base URL; otherwise the env settings (ARTEX_CC_MODEL and
// envKey) apply. No key from either source is an error. An Anthropic-format
// advisor profile becomes advisorModel; any other advisor is reported in
// advisorIgnored.
func claudeRunConfig(base claudecode.Config, envKey string, m ClaudeCodeModels) (claudeRunSettings, error) {
	out := claudeRunSettings{cfg: base}
	out.cfg.Env = append([]string(nil), base.Env...)
	key, baseURL := strings.TrimSpace(envKey), ""
	if m.MainOK && m.Main.Format == llm.FormatAnthropic && strings.TrimSpace(m.Main.APIKey) != "" {
		key = strings.TrimSpace(m.Main.APIKey)
		if model := strings.TrimSpace(m.Main.Model); model != "" {
			out.cfg.Model = model
		}
		if u := strings.TrimRight(strings.TrimSpace(m.Main.BaseURL), "/"); u != "" && u != defaultAnthropicBaseURL {
			baseURL = u
		}
	}
	if key == "" {
		return out, errors.New("no Anthropic API key: bind an Anthropic-format LLM profile to the worker agent, or set ARTEX_CC_API_KEY (or ANTHROPIC_API_KEY)")
	}
	out.cfg.Env = append(out.cfg.Env, "ANTHROPIC_API_KEY="+key)
	if baseURL != "" {
		out.cfg.Env = append(out.cfg.Env, "ANTHROPIC_BASE_URL="+baseURL)
		if u, err := url.Parse(baseURL); err == nil {
			out.apiHost = u.Hostname()
		}
	}
	if m.AdvisorOK {
		if m.Advisor.Format == llm.FormatAnthropic && strings.TrimSpace(m.Advisor.Model) != "" {
			out.advisorModel = strings.TrimSpace(m.Advisor.Model)
		} else {
			out.advisorIgnored = m.Advisor.Provider() + " / " + m.Advisor.Model
		}
	}
	return out, nil
}

// SetClaudeCode switches this worker to the Claude Code backend; nil keeps norma.
func (w *Worker) SetClaudeCode(cc *ClaudeCodeBackend) { w.cc = cc }

// claudeBuiltinTools are the Claude Code built-ins a worker may use. Bash, Read,
// Write and Edit mirror the norma worker's default tools; everything else ARTEX
// provides (graph write-back, WebFetch through the proxy, traffic, skills) is
// served over MCP.
var claudeBuiltinTools = []string{"Bash", "Read", "Write", "Edit", "TodoWrite"}

// claudeDisallowedTools are built-ins that would bypass the recording proxy and
// the redirect gate, or that the worker does not need.
var claudeDisallowedTools = []string{"WebFetch", "WebSearch", "NotebookEdit"}

// normaBuiltinNames are norma default tools that Claude Code already has as
// built-ins; they are not re-exported over MCP.
var normaBuiltinNames = map[string]bool{
	"Bash": true, "Read": true, "Write": true, "Edit": true, "LS": true, "Sleep": true,
	"TodoWrite": true, "MultiEdit": true, "Glob": true, "Grep": true,
}

// claudeSubagents is the --agents definition used when subagents are enabled:
// one cheaper helper for reading-heavy fan-out inside the same intent. Its tool
// calls carry agent_id and still go through the guard hook.
const claudeSubagents = `{"recon":{"description":"Reading-heavy helper for this intent: run several read-only probes or parse large outputs and report the findings back. It cannot write to the ARTEX graph.","prompt":"You help the ARTEX worker with one intent. Run only the commands you are asked to run, stay within the target scope, and report concise findings with the evidence. Never write findings yourself.","tools":["Bash","Read"],"model":"haiku"}}`

// claudeRun is everything execute prepared that the Claude Code path needs.
type claudeRun struct {
	name      string
	tsx       *ToolSet
	tools     []actool.CoreTool
	sysBody   string
	overview  string
	runDir    string
	maxDur    time.Duration
	intent    *db.Node
	sessKey   string
	hooks     harness.HookRunner
	emit      func(db.Activity)
	requestID string
	message   string
	taskID    int64
}

// claudeTranscriptPath returns the session transcript if one exists.
func claudeTranscriptPath(configDir, sessionUUID string) string {
	matches, _ := filepath.Glob(filepath.Join(configDir, "projects", "*", sessionUUID+".jsonl"))
	if len(matches) == 0 {
		return ""
	}
	return matches[0]
}

// claudePrompt picks the user turn with the same rules as the norma path: the
// overview on a first run, "Continue." on a resumed run, and the human message
// (once, deduplicated by its marker in the transcript) when present.
func claudePrompt(overview, transcript, requestID, message string) string {
	resumed := transcript != ""
	alreadyRecorded := false
	if resumed && requestID != "" {
		if b, err := os.ReadFile(transcript); err == nil {
			alreadyRecorded = bytes.Contains(b, []byte(workerChatMarker(requestID)))
		}
	}
	input := overview
	if strings.TrimSpace(input) == "" {
		input = "Start executing the intent claimed in system: do only it, produce only facts, assets, findings, stop when done."
	}
	switch {
	case message == "" && resumed:
		input = "Continue."
	case message != "" && alreadyRecorded:
		input = "Continue executing the new intent entered in the previous human conversation. Do not repeat actions already completed."
	case message != "" && resumed:
		input = workerChatMarker(requestID) + "\n[New intent entered via human conversation]\n" + message +
			"\n\nExecute this human input immediately; after completing it, decide from the context whether the original task needs to continue."
	case message != "":
		input += "\n\n" + workerChatMarker(requestID) + "\n[New intent entered via human conversation]\n" + message +
			"\n\nExecute this human input first."
	}
	return input
}

// claudeToolHint tells the model how ARTEX tools are named on this backend.
const claudeToolHint = "\n\nTool naming on this runtime: the ARTEX tools listed in these instructions are available as MCP tools named mcp__artex__<name> (for example mcp__artex__report_finding). Use Bash for shell commands; its HTTP traffic goes through the ARTEX recording proxy. Fetch web pages with mcp__artex__WebFetch, not with any other web tool. A tool call denied by the ARTEX guard returns the reason; adjust instead of retrying the same call."

// executeClaudeCode runs one intent on Claude Code and maps the outcome onto the
// norma terminal reasons, so runIntent settles the intent exactly as before.
func (w *Worker) executeClaudeCode(ctx context.Context, r claudeRun) (harness.TerminalReason, WriteCounts, error) {
	cc := w.cc
	// Expose every assembled tool Claude does not already have as a built-in.
	var exposed []actool.CoreTool
	for _, t := range withWebFetch(ctx, r.tools, w.proxyAddr, w.proxyCACert) {
		if !normaBuiltinNames[t.Name()] {
			exposed = append(exposed, t)
		}
	}
	ctx, auditTrace := intercept.WithTrace(ctx, r.overview, nil)
	defer auditTrace.Finish()

	token, revoke := cc.Registry.Register(mcpbridge.Binding{
		Ctx:       ctx,
		Tools:     exposed,
		Hooks:     r.hooks,
		Untrusted: untrustedBoundaryEnabled(),
		WorkDir:   r.runDir,
		OutputDir: TaskToolOutputDir(w.workDir, r.taskID, r.runDir),
		Env:       proxyEnv(w.proxyAddr, w.proxyCACert),
	})
	defer revoke()

	var models ClaudeCodeModels
	if cc.Resolve != nil {
		models = cc.Resolve(ctx, r.taskID)
	}
	run, err := claudeRunConfig(cc.Config, cc.APIKey, models)
	if err != nil {
		rerr := fmt.Errorf("claude code: %w", err)
		if r.emit != nil {
			intentID := r.intent.ID
			r.emit(db.Activity{Kind: "result", IsError: true, NodeID: &intentID, Worker: r.name,
				Summary: "execution error: " + firstLine(rerr.Error(), 400), Detail: rerr.Error()})
		}
		// No terminal reason, as for an unreadable transcript: the engine blocks
		// the intent without model_error reruns that would fail the same way.
		return "", r.tsx.Writes(), rerr
	}
	if run.advisorIgnored != "" {
		log.Printf("[claude-code] intent %d: advisor profile %s is not Anthropic-format; running without an advisor", r.intent.ID, run.advisorIgnored)
	}
	cfg := run.cfg
	cfg.BuiltinTools = append([]string(nil), claudeBuiltinTools...)
	cfg.DisallowedTools = append([]string(nil), claudeDisallowedTools...)
	if cc.Subagents {
		cfg.BuiltinTools = append(cfg.BuiltinTools, "Agent")
		cfg.Agents = []byte(claudeSubagents)
	}
	// Bash goes through the recording proxy, but the CLI's own API traffic and
	// the loopback MCP/hook calls must not: NO_PROXY keeps the API key out of the
	// traffic store and the bridge reachable.
	cfg.Env = append(cfg.Env, proxyEnv(w.proxyAddr, w.proxyCACert)...)
	if w.proxyAddr != "" {
		noProxy := "127.0.0.1,localhost,::1,api.anthropic.com,.anthropic.com"
		if run.apiHost != "" { // a profile's ANTHROPIC_BASE_URL: keep its key out of the proxy too
			noProxy += "," + run.apiHost
		}
		cfg.Env = append(cfg.Env, "NO_PROXY="+noProxy, "no_proxy="+noProxy)
	}

	hookCmd := append(append([]string(nil), cc.HookCmd...), cc.BridgeURL+"/api/cc-bridge/hook", token)
	sessUUID := claudecode.SessionUUID(r.sessKey)
	var extraSettings map[string]any
	if run.advisorModel != "" {
		extraSettings = map[string]any{"advisorModel": run.advisorModel}
	}
	spec := claudecode.RunSpec{
		SessionKey:   r.sessKey,
		WorkDir:      r.runDir,
		SystemAppend: r.sysBody + claudeToolHint,
		Prompt:       claudePrompt(r.overview, claudeTranscriptPath(cfg.ConfigDir, sessUUID), r.requestID, r.message),
		MCPConfig:    mcpbridge.MCPConfig(cc.BridgeURL, token),
		Settings:     mcpbridge.HookSettings(hookCmd, cc.HookTimeoutSec, extraSettings),
		Timeout:      r.maxDur,
	}

	intentID := r.intent.ID
	m := newClaudeActivityMapper(auditTrace, func(a db.Activity) {
		if r.emit != nil {
			a.NodeID, a.Worker = &intentID, r.name
			r.emit(a)
		}
	})
	started := time.Now()
	res, err := claudecode.Run(ctx, cfg, spec, m.onEvent)
	reason, rerr := claudeOutcome(ctx, res, err)
	m.finish(res, reason, rerr)
	if res != nil {
		status := "ok"
		if rerr != nil {
			status = "error"
		}
		// Meter the run like a norma worker's calls: llm_usage rows + task/intent budget.
		llmrec.RecordExternalModels(transcript.WithSessionID(ctx, r.sessKey), w.cc.PG, "claude-code",
			claudeModelUsage(res, cfg.Model), cfg.Model, res.NumTurns, int(time.Since(started).Milliseconds()), status)
	}
	return reason, r.tsx.Writes(), rerr
}

// claudeOutcome maps a Claude Code run onto (TerminalReason, error) per spec §4.5.
func claudeOutcome(ctx context.Context, res *claudecode.Result, err error) (harness.TerminalReason, error) {
	switch {
	case ctx.Err() != nil:
		return harness.ReasonAbortedTools, ctx.Err()
	case errors.Is(err, claudecode.ErrTimeout):
		return harness.ReasonTimeout, nil
	case err != nil:
		return harness.ReasonModelError, fmt.Errorf("claude code: %w", err)
	case res == nil:
		return harness.ReasonModelError, errors.New("claude code: no result")
	case res.StopReason == "refusal":
		return harness.ReasonCompleted, fmt.Errorf("claude code: model refusal: %s", firstLine(res.Text, 200))
	case res.Subtype == "error_max_budget_usd":
		return harness.ReasonMaxTurns, nil
	case res.IsError || res.ExitCode != 0:
		detail := res.Text
		if strings.TrimSpace(detail) == "" {
			detail = res.Stderr
		}
		return harness.ReasonModelError, fmt.Errorf("claude code: %s (subtype %s, exit %d): %s",
			"run failed", res.Subtype, res.ExitCode, firstLine(detail, 300))
	}
	return harness.ReasonCompleted, nil
}

// claudeActivityMapper turns stream events into the same Activity kinds that
// captureRunSession emits, and feeds the approval audit trace.
type claudeActivityMapper struct {
	trace     *intercept.Trace
	emit      func(db.Activity)
	toolNames map[string]string
	lastText  string
}

func newClaudeActivityMapper(trace *intercept.Trace, emit func(db.Activity)) *claudeActivityMapper {
	return &claudeActivityMapper{trace: trace, emit: emit, toolNames: map[string]string{}}
}

// artexToolName strips the MCP prefix so activity rows name ARTEX tools as the
// norma backend does.
func artexToolName(name string) string {
	return strings.TrimPrefix(name, "mcp__"+mcpbridge.ServerName+"__")
}

func (m *claudeActivityMapper) rec(a db.Activity, sub bool) {
	if sub {
		a.Summary = "[subagent] " + a.Summary
	}
	if a.Kind == "text" || a.Kind == "tool_result" {
		m.trace.Append(db.InterceptContextEntry{Kind: a.Kind, Tool: a.Tool, ToolUseID: a.ToolUseID, Text: a.Detail, IsError: a.IsError})
	}
	m.emit(a)
}

func (m *claudeActivityMapper) onEvent(ev claudecode.Event) {
	sub := ev.ParentToolUseID != ""
	switch ev.Kind {
	case claudecode.EventText, claudecode.EventThinking:
		s := strings.TrimSpace(ev.Text)
		if s == "" {
			return
		}
		if ev.Kind == claudecode.EventText && !sub {
			m.lastText = s
		}
		m.rec(db.Activity{Kind: string(ev.Kind), Summary: firstLine(s, 200), Detail: s}, sub)
	case claudecode.EventToolUse:
		name := artexToolName(ev.ToolName)
		m.toolNames[ev.ToolUseID] = name
		in := string(ev.Input)
		if !sub {
			m.trace.Start(ev.ToolUseID, name, ev.Input)
		}
		m.rec(db.Activity{Kind: "tool_use", Tool: name, ToolUseID: ev.ToolUseID,
			Summary: name + " " + firstLine(in, 200), Detail: in}, sub)
	case claudecode.EventToolResult:
		if !sub {
			m.trace.Complete(ev.ToolUseID, ev.Text, ev.IsError)
		}
		m.rec(db.Activity{Kind: "tool_result", Tool: m.toolNames[ev.ToolUseID], ToolUseID: ev.ToolUseID,
			IsError: ev.IsError, Summary: firstLine(ev.Text, 200), Detail: ev.Text}, sub)
	case claudecode.EventUsage:
		if ev.Usage == nil || sub {
			return
		}
		u := claudeUsage(*ev.Usage)
		m.emit(db.Activity{Kind: "usage", InputTokens: &u.InputTokens, OutputTokens: &u.OutputTokens,
			CacheReadTokens: &u.CacheReadTokens, CacheWriteTokens: &u.CacheWriteTokens})
	}
}

// finish writes the terminal "result" row with the session's token usage.
func (m *claudeActivityMapper) finish(res *claudecode.Result, reason harness.TerminalReason, err error) {
	var usage *llm.Usage
	summary := ""
	if res != nil {
		u := claudeUsage(res.Usage)
		usage = &u
		summary = res.Text
		if res.CostUSD > 0 {
			summary = strings.TrimSpace(summary + "\n\n(cost $" + strconv.FormatFloat(res.CostUSD, 'f', 4, 64) + ")")
		}
	}
	if summary == "" {
		summary = m.lastText
	}
	switch {
	case err != nil:
		summary = "execution error: " + err.Error()
	case reason == harness.ReasonTimeout:
		summary = "run budget (wall clock) exhausted; " + summary
	case reason == harness.ReasonMaxTurns:
		summary = "cost budget exhausted; " + summary
	}
	m.emit(activityWithUsage(db.Activity{Kind: "result", IsError: err != nil,
		Summary: firstLine(summary, 400), Detail: summary}, usage))
}

// claudeModelUsage returns the run's tokens per model: result.modelUsage when
// the CLI reported it (it includes the advisor model, whose tokens are not in
// result.usage), else result.usage under the configured model.
func claudeModelUsage(res *claudecode.Result, model string) map[string]llm.Usage {
	if len(res.ModelUsage) == 0 {
		return map[string]llm.Usage{model: claudeUsage(res.Usage)}
	}
	out := make(map[string]llm.Usage, len(res.ModelUsage))
	for m, mu := range res.ModelUsage {
		out[m] = claudeUsage(mu.Usage)
	}
	return out
}

func claudeUsage(u claudecode.Usage) llm.Usage {
	return llm.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens}
}
