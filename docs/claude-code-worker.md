# Claude Code worker backend (spec)

Status: implementing on `feat/claude-code-worker`. Off by default.

## 1. Goal

Let the engine execute a claimed intent in a headless Claude Code session
(`claude -p`) instead of a norma `agentcore.Session`. Everything around the
worker stays as it is: the planner, the frontier, `claimNext`, the claim
heartbeat, pause/cancel/kill, `steer_work`, the guard, the recording proxy,
and the dual graph.

Non-goals for v1: the chat page and the main agent (later phase), mid-turn
stdin injection, a UI for the settings (env vars only), the subscription
login path.

## 2. Verified CLI behaviour (P0 spike, Claude Code 2.1.334)

| Fact | Consequence |
|---|---|
| `PreToolUse` command hook returning `permissionDecision: deny` blocks the call; Claude sees the reason and continues. | Guard decisions are relayed through a hook. |
| With the tool **not** in `--allowedTools`, a hook that exits 1, prints garbage, or times out leaves the call denied. With the tool **in** `--allowedTools`, a failing hook lets it run. | Never pass `--allowedTools`. The hook's explicit `allow` is the only grant. This is what makes the hook fail-closed. |
| Hook payload: `session_id`, `cwd`, `hook_event_name`, `tool_name`, `tool_input`, `tool_use_id`, and for subagent calls `agent_id` and `agent_type`. | Subagent tool calls go through the same guard. |
| HTTP MCP server from `--mcp-config` with `headers.Authorization` works under `--strict-mcp-config`. Claude sends `server/discover` (string id), `initialize`, `notifications/initialized`, `tools/list`, `tools/call` (with `params._meta["claudecode/toolUseId"]`). Tools appear as `mcp__<server>__<tool>`. | The bridge speaks plain JSON-RPC over POST, JSON responses. Unknown methods get `-32601`. |
| The `PreToolUse` hook also fires for MCP tools (`tool_name: mcp__artex__record_fact`). | One guard path for built-in and ARTEX tools. |
| `--session-id <uuid>` on an existing session fails ("already in use"); `--resume <uuid>` on a missing one fails ("No conversation found", `error_during_execution`). `--resume` restores full context. | The runner picks the flag by checking whether the transcript exists, and falls back to the other flag on those two errors. |
| Transcripts live under `$CLAUDE_CONFIG_DIR/projects/<cwd-slug>/<session>.jsonl`. | `CLAUDE_CONFIG_DIR` must be persistent; the per-intent `runDir` is already stable. |
| A fresh `CLAUDE_CONFIG_DIR` has no login: the run ends `subtype: success`, **`is_error: true`**, exit 1, "Not logged in". | Classify on `is_error` and the exit code, never on `subtype` alone. Isolation needs an API key in the child env. |
| The child's environment is visible to its Bash tool (`env`). | See §7, risk R1. |
| stream-json `result` carries `subtype`, `is_error`, `stop_reason`, `total_cost_usd`, `num_turns`, `usage`, `session_id`. Subagent events carry `parent_tool_use_id` when `--forward-subagent-text` is set. | Activity and token ledger mapping, §5.4. |
| There is no `--max-turns`; `--max-budget-usd` exists. | Turn cap is replaced by a dollar cap plus the existing wall-clock budget. |

## 3. Configuration (read once at startup, before `ScrubSecretEnv`)

| Env var | Default | Meaning |
|---|---|---|
| `ARTEX_WORKER_BACKEND` | `norma` | `claude-code` switches every worker to this backend. |
| `ARTEX_CC_BIN` | `claude` | Path to the CLI. Pin the version in deployment. |
| `ARTEX_CC_MODEL` | `claude-opus-5-5` | `--model` when the worker's resolved LLM profile is not Anthropic-format or has no key; otherwise that profile's model is used (`docs/advisor-model.md` §5.3). |
| `ARTEX_CC_EFFORT` | `high` | `--effort`. |
| `ARTEX_CC_MAX_BUDGET_USD` | `5` | `--max-budget-usd` per intent run. |
| `ARTEX_CC_CONFIG_DIR` | `<workDir>/claude-code` | `CLAUDE_CONFIG_DIR` for every child. Must be persistent. |
| `ARTEX_CC_API_KEY` | falls back to `ANTHROPIC_API_KEY` | Fallback key, passed to the child as `ANTHROPIC_API_KEY` when the worker's resolved LLM profile is not Anthropic-format or has no key (an Anthropic profile supplies its own key and base URL). Optional: the backend starts without it, and a run with no key from either source fails with a clear error. |
| `ARTEX_CC_SUBAGENTS` | `0` | `1` enables the `Agent` tool and the bundled `--agents` definitions. |
| `ARTEX_CC_HOOK_TIMEOUT_SEC` | `900` | Hook command timeout. Must exceed the guard's human-approval wait. |
| `ARTEX_CC_BRIDGE_URL` | `http://127.0.0.1:8787` | Loopback base URL of this ARTEX server, used by the child for MCP and the hook relay. Set it when `-addr` is not the default. |

`ARTEX_CC_API_KEY` is added to `secretEnv` so the ARTEX process drops it after
startup.

## 4. Components

### 4.1 `agent/claudecode` — process runner (no ARTEX dependencies)

```go
package claudecode

type Config struct {
    Bin             string
    Model           string
    Effort          string
    MaxBudgetUSD    float64
    ConfigDir       string   // becomes CLAUDE_CONFIG_DIR
    Env             []string // extra child env, e.g. ANTHROPIC_API_KEY, proxy vars
    BuiltinTools    []string // --tools
    DisallowedTools []string // --disallowed-tools
    Agents          json.RawMessage // optional --agents JSON; nil = none
}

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

type EventKind string
const (
    EventText       EventKind = "text"
    EventThinking   EventKind = "thinking"
    EventToolUse    EventKind = "tool_use"
    EventToolResult EventKind = "tool_result"
    EventUsage      EventKind = "usage"   // per assistant message usage, cumulative not required
    EventResult     EventKind = "result"
)

type Usage struct{ InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens int }

type Event struct {
    Kind            EventKind
    Text            string          // text/thinking content, tool_result output
    ToolName        string
    ToolUseID       string
    Input           json.RawMessage // tool_use input
    IsError         bool            // tool_result error flag
    ParentToolUseID string          // set for subagent events
    Usage           *Usage
}

type Result struct {
    Subtype    string
    IsError    bool
    StopReason string
    Text       string
    CostUSD    float64
    NumTurns   int
    SessionID  string
    Usage      Usage
    ExitCode   int
    Stderr     string // last 4 KiB
}

var ErrTimeout = errors.New("claudecode: wall-clock budget exceeded")

func SessionUUID(key string) string // UUIDv5 in a fixed ARTEX namespace
func Run(ctx context.Context, cfg Config, spec RunSpec, onEvent func(Event)) (*Result, error)
```

Behaviour of `Run`:

- Writes `mcp.json`, `settings.json` and `system.md` to
  `<ConfigDir>/runs/<uuid>/` with mode 0600, removes them when the run ends.
- Argument order: `-p <Prompt>` first (an empty `--tools ""` would otherwise
  swallow the prompt), then `--output-format stream-json --verbose
  --setting-sources "" --strict-mcp-config --model --effort --max-budget-usd
  --settings --mcp-config --append-system-prompt-file --tools
  --disallowed-tools [--agents --forward-subagent-text]`, then `--session-id`
  or `--resume`. Never `--allowedTools`, never `--dangerously-skip-permissions`.
- Session flag: `--resume <uuid>` if any
  `<ConfigDir>/projects/*/<uuid>.jsonl` exists, else `--session-id <uuid>`.
  If the child fails with "already in use" or "No conversation found" before
  emitting any assistant event, retry once with the other flag.
- stdin is `/dev/null`. The child runs in its own process group
  (`Setpgid`). On ctx cancel or `Timeout`: SIGTERM to the group, SIGKILL after
  `KillGrace`.
- Child env is built from scratch: `PATH`, `HOME`, `LANG`, `TMPDIR` (from the
  parent), `CLAUDE_CONFIG_DIR=<ConfigDir>`, then `cfg.Env`. The parent's
  environment is not inherited.
- Lines that are not JSON are ignored (kept for stderr diagnostics). Unknown
  event types are ignored.
- Returns `(*Result, nil)` when a `result` event arrived, even if
  `IsError`. Returns `ErrTimeout` (with the partial result if any) on timeout,
  `ctx.Err()` on cancel, and an error naming the exit code and stderr tail
  when the process exits without a `result` event.

### 4.2 `mcpbridge` — MCP endpoint, hook endpoint, relay

```go
package mcpbridge

type Binding struct {
    Ctx       context.Context    // run context for tool calls (RunInfo, TargetScope, task ctx)
    Tools     []actool.CoreTool  // exposed as MCP tools, names unchanged
    Hooks     harness.HookRunner // guard + steer; nil = allow everything
    Untrusted bool               // frame tool output as untrusted data
}

type Registry struct{ /* token -> binding, approvals */ }

func NewRegistry() *Registry
func (r *Registry) Register(b Binding) (token string, revoke func())
func (r *Registry) Handler() http.Handler // POST /api/cc-bridge/mcp, POST /api/cc-bridge/hook

const ServerName = "artex" // tools show up in Claude as mcp__artex__<name>

func MCPConfig(baseURL, token string) []byte            // the --mcp-config JSON
func HookSettings(hookCmd []string, timeoutSec int) []byte // the --settings JSON (PreToolUse + PostToolUse, matcher "*")

// RunHookRelay implements `artex cc-hook <url> <token>`: reads the hook payload
// from stdin, POSTs it, writes the response to stdout. Any failure writes a
// deny decision for PreToolUse (and `{}` for other events) and returns 0.
func RunHookRelay(stdin io.Reader, stdout io.Writer, url, token string) int
```

Endpoint rules:

- Both routes accept loopback peers only, require `Authorization: Bearer
  <token>`, and reject revoked or unknown tokens with 401. They are mounted
  outside the JWT middleware.
- **Hook, PreToolUse:** map the tool name (`mcp__artex__X` → `X`; built-ins
  unchanged). Built-ins outside the allowlist `Bash, Read, Write, Edit,
  TodoWrite, Agent` are denied. Then call
  `Hooks.PreToolUse(ctx, name, tool_input)`. Block → `deny` with the message.
  Allow → `allow`, plus `updatedInput` when the hook rewrote the input, and
  record a single-use approval `(tool_use_id, name, sha256(input))` that
  expires after 10 minutes.
- **Hook, PostToolUse:** call `Hooks.PostToolUse` with the tool response,
  answer `{}`.
- **MCP:** `initialize` (echo the client protocol version, capability
  `tools`), `tools/list` (name, description, `InputSchema()`), `tools/call`,
  `ping`. Notifications get 202. Other methods get `-32601`.
- **`tools/call`** requires a matching approval for
  `_meta["claudecode/toolUseId"]`, the same tool name and the same input
  hash; otherwise it returns an MCP error result ("not approved by the ARTEX
  guard"). It consumes the approval, runs `Tool.Call(binding.Ctx, input,
  toolContext)`, and returns the result as text content (`isError` on tool
  error), framed as untrusted when `Untrusted` is set. The guard therefore
  runs exactly once per call, in the hook, and a caller that skips the hook
  (for example the agent's own shell posting to the endpoint) cannot run a
  tool.
- Tool panics are recovered and returned as tool errors.

`cmd/artex`: `artex cc-hook <url> <token>` dispatches to `RunHookRelay`
before the normal flag parsing.

### 4.3 Integration in `agent.Worker`

- `func (w *Worker) SetClaudeCode(cc *ClaudeCodeBackend)`; nil keeps norma.
  `ClaudeCodeBackend` holds the `claudecode.Config`, the `*mcpbridge.Registry`,
  the bridge base URL, and the hook command (`os.Executable()` + `cc-hook`).
- `Worker.execute` builds the tool set, system body, overview and run dir as
  it does today, then branches. The shared preparation moves into one helper
  so both backends see the same intent, assets, constraints and lessons.
- Exposed MCP tools: the assembled worker tool list minus the norma defaults
  Claude already has (`Bash, Read, Write, Edit, LS, Sleep, TodoWrite,
  MultiEdit, Glob, Grep`). ARTEX's `WebFetch` (proxy + redirect gate) is
  exposed over MCP; Claude's built-in `WebFetch` and `WebSearch` are
  disallowed.
- Built-in tools: `Bash, Read, Write, Edit, TodoWrite` (+ `Agent` when
  subagents are on). Child env adds `proxyEnv(proxyAddr, caCert)` and
  `NO_PROXY=127.0.0.1,localhost,::1,api.anthropic.com,.anthropic.com`:
  `proxyEnv` sets `NODE_USE_ENV_PROXY=1`, so without `NO_PROXY` the CLI's own
  API calls (carrying the key) would be recorded by the MITM proxy and the
  loopback bridge calls would be proxied.
- Prompt: system body via `--append-system-prompt-file`; user turn = overview
  on the first run, `Continue.` on a resumed run, the human message when
  present (same rules as today).
- The run registers a `Binding{Ctx: ctx, Tools, Hooks: hooks (steerHooks),
  Untrusted: untrustedBoundaryEnabled()}` and revokes it when the run ends.
  Because `steerHooks.PreToolUse` returns the steer text as a block message,
  `steer_work` keeps working with no extra code.
- Wall clock: `clampMaxDuration(...)` as today, passed as `Timeout`.

### 4.4 Event → Activity mapping

Same kinds as `captureRunSession`, so the UI, worker-trace search and the
approval audit trail keep working: `text`, `thinking`, `tool_use`,
`tool_result`, `usage`, `result`. Tool names keep the `mcp__artex__` prefix
stripped. Subagent events get `[subagent] ` in front of the summary. The
`intercept.WithTrace` audit trace is fed the same way. The final `result`
activity carries the token usage from `Result.Usage`.

### 4.5 Terminal mapping (feeds `runIntent` unchanged)

| Outcome | Return |
|---|---|
| `result`, `is_error=false`, `stop_reason != "refusal"` | `ReasonCompleted`, nil → intent `done` |
| `subtype = error_max_budget_usd` | `ReasonMaxTurns`, nil → `exhausted` |
| `ErrTimeout` | `ReasonTimeout`, nil → `exhausted` |
| `stop_reason = refusal` | error `model refusal (<category>)` → `blocked` |
| ctx cancelled | ctx error (engine handles pause/kill/cancel as today) |
| anything else (`is_error`, no result, exit ≠ 0) | error with the result text or stderr tail → `blocked` |

`WriteCounts` comes from the same `ToolSet.Writes()`.

### 4.6 Server wiring

- Read the config in `New` before `ScrubSecretEnv`. If the backend is
  `claude-code` but no binary is found, log it and stay on norma. A missing
  env key is not fatal: the key can come from the worker's LLM profile per run
  (§3, `docs/advisor-model.md` §5.3).
- One `mcpbridge.Registry`, mounted on the root mux at `/api/cc-bridge/`
  (outside the JWT middleware); the child reaches it at `ARTEX_CC_BRIDGE_URL`.
- Every `Worker` the resolver builds gets `SetClaudeCode(...)` when enabled.

## 5. Tests

- `agent/claudecode`: a fake `claude` (test helper process) that prints canned
  stream-json, checks its argv and env, and simulates: success, `is_error`
  with exit 1, "already in use", "No conversation found", hang (timeout and
  cancel kill the whole group), garbage lines, subagent events.
- `mcpbridge`: JSON-RPC conformance (`server/discover`, `initialize`,
  notifications → 202, `tools/list`, `tools/call`), auth (missing, wrong,
  revoked token, non-loopback), hook allow/deny/unknown built-in,
  `tools/call` without approval, with a mismatched input, and approval
  reuse; relay fail-closed on connection refused, 500 and garbage.
- `agent`: event → Activity mapping and terminal mapping with a fake runner.
- E2E (opt-in, `ARTEX_CC_E2E=1`): real `claude` + Haiku against the bridge
  with an in-memory tool set; asserts a guarded Bash deny and an MCP write.

## 6. Rollout

Off by default. Enable per deployment with `ARTEX_WORKER_BACKEND=claude-code`
and `ARTEX_CC_API_KEY`. Docker images need Node and the pinned CLI; the Dockerfile installs it.

The backend runs `claude`, and so its built-in Bash, inside the panel process,
not in a per-task worker container. With `ARTEX_SANDBOX=required` (the default
since the sandbox runner landed) the server refuses the backend at startup and
logs why; workers stay on norma. Using it needs `ARTEX_SANDBOX=off`, which
gives up the container isolation for every agent, not only Claude Code.
Running the CLI inside the worker container is a possible follow-up.

## 7. Risks and open items

- **R1, key exposure.** The child must hold the API key, and its Bash can read
  its environment. Mitigations: use a dedicated workspace key with a spend
  limit; outbound traffic from Bash goes through the proxy and target gate.
  Open: whether `apiKeyHelper` plus a short-lived key server narrows this.
- **R2, hook latency.** Every tool call spawns the relay. Measure; switch to
  an HTTP hook type if the CLI supports it.
- **R3, refusals.** Exploit-heavy intents may be refused (`cyber`); they end
  `blocked` and the planner can retry with norma.
- **R4, CLI drift.** Pin the version; the fake-binary tests pin the stream
  format we depend on.
- **Open:** subscription login (not shipped), UI settings, chat and main-agent
  backends, mid-turn stdin injection.
