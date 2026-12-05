# Claude Code as an LLM provider (`claude-code` profile format)

Status: spec (branch `feat/claude-code-worker`).

## 1. Goal

Let every ARTEX agent (planner, worker, mainagent, chat, goals) and every
single-call user (advisor tool, compaction, reviewer) run on a Claude
subscription through the official `claude` CLI, with no Anthropic API key.

It is a new LLM profile **format**, `claude-code`, next to `anthropic`,
`openai`, `ollama` and `bedrock-gateway`. The profile is chosen like any other
(System → LLM, per-agent binding, failover pool). ARTEX's own loop (norma)
stays in charge: it builds the prompt, decides the tools, runs every tool
through its hooks, guard, target gate and sandbox runner, and keeps the
transcript. The CLI is used only as the model: it receives the system prompt,
the conversation and the tool schemas, and returns text and tool calls.

Because tools never run inside the CLI, this path does **not** need
`ARTEX_SANDBOX=off`, unlike the Claude Code worker backend
(`docs/claude-code-worker.md`), which stays as it is.

Out of scope: the CLI's own tools, subagents, skills, plugins and project
context (all disabled); native `advisorModel` (the norma `advisor` tool covers
advice).

## 2. Verified CLI behaviour (spike, Claude Code 2.1.334 in the image)

- `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`) authenticates `claude -p`
  with an isolated `CLAUDE_CONFIG_DIR` and no `ANTHROPIC_API_KEY`;
  `--session-id` / `--resume` keep context across processes.
- Lockdown: `--tools ""` (no built-in tools), `--strict-mcp-config
  --mcp-config <file>`, `--allowedTools <exact mcp names>`, `--system-prompt`
  (replaces Claude Code's prompt), `--setting-sources ""`,
  `--disable-slash-commands`. The init event then lists only the MCP tools, no
  skills, no slash commands; the model reports no CLAUDE.md. (The init event
  still lists agent types, but no Agent/Task tool is callable.)
- An MCP `tools/call` can be held open for minutes: a 330 s call completed with
  `MCP_TOOL_TIMEOUT=1800000`. The CLI emits `tool_progress` heartbeats meanwhile.
- Parallel tool calls: one assistant message carries several `tool_use` blocks
  (stream-json prints one `assistant` line per block, same message id), but the
  CLI invokes the MCP handlers **one at a time, in block order**. With
  `--include-partial-messages`, `stream_event` lines give `message_delta`
  (`stop_reason: tool_use` / `end_turn`) and `message_stop`, which mark the end
  of the turn.
- `result.total_cost_usd` and `modelUsage` are reported for subscription runs
  too (notional cost); on `--resume` they are cumulative (see
  `docs/advisor-model.md` §2).

## 3. Design

### 3.1 Profile and credentials

- `agent.FormatClaudeCode llm.Format = "claude-code"`, wired like
  `FormatBedrockGateway` / `FormatOllama`: config parsing, `NeedsAPIKey`
  (false), provider string, DB validation, the connection test endpoint, UI
  format select (+ i18n in all locales), task resolution's "no key" check.
- Fields used: `model` (e.g. `claude-sonnet-5-5`), `api_key` (optional).
  `base_url`, proxy, custom headers, max-tokens field are ignored (UI hides or
  greys them for this format).
- Credential per profile: `api_key` starting with `sk-ant-oat` →
  `CLAUDE_CODE_OAUTH_TOKEN`; any other non-empty value → `ANTHROPIC_API_KEY`;
  empty → the server's `CLAUDE_CODE_OAUTH_TOKEN` env, captured at startup
  before the scrub. Never both variables in one child. No credential at all →
  the provider returns a clear error on the first call (and the connection test
  says so).
- Host run (`scripts/run-local.sh`): with `ARTEX_CCP_USE_CLI_LOGIN=1`, a
  profile without a key uses the claude CLI login of the server's user instead
  of a token: the child keeps the default config dir (`~/.claude`) and gets no
  credential variable. It wins over the env token and loses to a profile key.
  The lockdown flags still apply (checked: no user CLAUDE.md, settings, MCP or
  tools reach the session).
- `CLAUDE_CODE_OAUTH_TOKEN` joins `secretEnv` (server/env_scrub.go) and the
  sealed-environment test (server/envseal_linux_test.go) in the same change;
  docker-compose passes it through.
- Child env is built from scratch (PATH, HOME, the config dir, the credential,
  `MCP_TOOL_TIMEOUT`, `DISABLE_AUTOUPDATER=1`, `DISABLE_TELEMETRY=1`,
  `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`), never the server's env.
- Config dir: `<data>/claude-code-provider/` (0700), one shared dir; sessions are
  per conversation inside it.

### 3.2 Provider (`agent/ccprovider/` or `agent/claudecode_provider.go`)

Implements `llm.Provider` (`Stream`, `Complete`). Built in
`agent/provider.go` where the wire format is chosen (before `llm.NewProvider`).

Per request:

1. **Identify the conversation.** Key = hash(system text, tool schema set,
   first user message). Look up a `ccSession`.
2. **Classify** `req.Messages` against the session's known history `H` (the
   messages it has already seen plus the assistant turns it returned):
   - *Continuation*: `req.Messages == H + [user message whose blocks are the
     tool_results for every pending tool call]`. Deliver each result to its
     held MCP call (§3.3), then read the stream to the next turn end.
   - *New user turn*: `req.Messages == H + [plain user message]` and no pending
     calls. Start a process with `--resume <session uuid>` and that user
     message as the prompt.
   - *Repeat*: `req.Messages == H` minus the last assistant turn (norma or the
     pool retried). Return the cached last response unchanged; do not advance
     the process.
   - *Anything else* (compaction rewrote history, failover from another
     profile, server restart, tool set changed): end the old process, start a
     **fresh** session whose first prompt is the whole history rendered as text
     (role-tagged; tool calls and results summarized, same renderer style as
     `agent/advisor_tool.go`), followed by the last user message.
   - No session: start one (`--session-id <new uuid>`), prompt = the user
     message(s).
3. **Turn end** = `message_delta` with a stop reason followed by
   `message_stop`, from `--include-partial-messages`:
   - `tool_use`: return an assistant message with the turn's text blocks and
     `tool_use` blocks (MCP prefix `mcp__artex__` stripped, ids kept), stop
     reason `tool_use`. The process stays alive with its first MCP call held.
   - `end_turn` / `max_tokens` / `refusal`: return the text, map the stop
     reason, wait for the `result` line, let the process exit.
4. **Streaming**: map `stream_event` deltas to `llm.StreamEvent`s (text
   deltas, tool_use start + input JSON fragments, message_delta stop reason and
   usage) so the UI shows live progress. Thinking blocks are not forwarded
   (norma must never replay them; the CLI keeps its own state).
5. **Usage** per request from the per-message `usage` of the assistant
   messages in this turn, deduped by message id (as `claudecode.decoder` does),
   not from `result` (cumulative, end-only). Model id from the message.

`Complete` = drain `Stream`. A request with no tools is a one-shot run with no
MCP config (advisor tool, compaction summary, reviewer); it still uses a
session so a follow-up turn can resume.

Request fields: `System` → `--system-prompt-file` (a temp file in the run dir:
system prompts can exceed the 128 KiB argv limit); `MaxTokens`, `Temperature`,
`Stop`, `Thinking` are ignored (logged once per profile). The model comes from
the profile (`--model`); effort from the profile's `reasoning_effort` when set
(`--effort`).

### 3.3 Held MCP tools

The CLI reaches the tools through an MCP server served by ARTEX on loopback,
reusing `mcpbridge` (per-run bearer token, loopback-only, `/api/cc-bridge/`)
with a new binding mode: instead of executing a tool, the handler passes
`(name, input)` to the session and blocks until the session supplies the
result or the run ends.

- The session matches a held call to a returned `tool_use` by name and input
  hash, FIFO for identical calls (MCP calls carry no tool_use id). Because the
  CLI calls handlers one at a time, results for later calls of the same turn
  are kept and answered as their calls arrive.
- `tools/list` = the request's tool schemas, under the names norma uses.
- MCP result content: text blocks as text; images as MCP image content;
  `is_error` → MCP `isError`.
- Fail closed: `--allowedTools` lists only these MCP names; built-ins are off.
  The PreToolUse hook relay is not used on this path (norma gates every call
  when it runs the tool).

### 3.4 Lifecycle and limits

- A session's process lives from a turn start to the turn end with
  `end_turn`, or while it holds calls. Idle limit: if no continuation arrives
  within `ARTEX_CCP_HOLD_SEC` (default 1800) the held calls get an error and
  the process is killed; the next request falls into "anything else".
- ctx cancellation kills the process group (reuse `claudecode`'s process
  handling).
- Concurrency: one process per active conversation; cap with
  `ARTEX_CCP_MAX_PROCS` (default 8): extra requests wait for a slot.
- Subscription limits: map the CLI's usage-limit / rate-limit result to an
  error that `IsQuotaExhaustedMessage` (agent/provider.go) recognizes, so the
  pool fails over or the run pauses instead of failing intents; keep the reset
  time in the message when the CLI gives one. Auth failure (401) → a
  non-retryable error naming the credential source.

## 4. UI

- System → LLM, new profile: format option "Claude Code (subscription)". For
  it, show model + "Claude Code token or API key (optional)" with help text:
  "Paste the token from `claude setup-token`, or leave empty to use
  CLAUDE_CODE_OAUTH_TOKEN from the server environment." Hide base URL, proxy,
  custom headers, max-tokens field.
- i18n entries in fr, pt-BR, tr, vi, zh-CN (`npm run test:i18n`).
- `scripts/setup-llm-profiles.sh`: offer the `claude-code` format.

## 5. Tests

- Provider against a fake `claude` binary (shell or Go test helper that
  replays recorded stream-json and calls the MCP endpoint like the real CLI):
  new conversation, tool turn → continuation, parallel calls answered one at a
  time, repeat returns cached, history mismatch → fresh seeded session, new
  user turn → `--resume`, no-tools one-shot, cancellation kills the process,
  hold timeout, usage dedupe, quota-limit error mapping, credential selection
  (oat token vs API key vs env, never both).
- Profile validation / connection test / resolution accept the keyless format.
- envseal test includes `CLAUDE_CODE_OAUTH_TOKEN`.
- One manual end-to-end run in the container with the real token (documented
  in the PR, not in CI).

## 6. Risks

- Lossy fallback: a history mismatch restarts with a text rendering, so the
  model loses exact tool-call structure from before (it keeps the content).
- Undocumented CLI details (stream-json shape, MCP call order, settings keys)
  are pinned to 2.1.334; the Dockerfile pin and these tests guard upgrades.
- Shared subscription: workers, planner and advisor draw from one plan's
  limits; failover and pause behaviour matter.
- Terms: this uses Claude Code only as the model behind ARTEX's loop. Whether
  that is allowed under the user's subscription terms is the user's decision.
