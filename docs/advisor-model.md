# Advisor model and per-role models

Status: spec, implementation in progress (branch `feat/claude-code-worker`).

## 1. Goal

1. Each agent role (planner, worker, mainagent, goals) can have an **advisor
   model**: a second, usually stronger, LLM profile the agent consults before
   substantive work, when stuck, and before declaring done. Chosen per agent in
   the UI (System → Agents → agent editor), next to the existing main model.
2. The **main model** per role keeps using the existing binding
   (`agents.llm_profile_id`, the "Default model" select). The Claude Code worker
   backend (`docs/claude-code-worker.md`) must follow that same resolution
   instead of only `ARTEX_CC_MODEL`, so the UI choice applies to it too.

Out of scope: per-task (rather than per-agent) advisor choice; advisor for
subagents spawned inside Claude Code.

## 2. Facts this design relies on

- Main model resolution for an agent role is `taskLLMRuntime.currentFor`
  (server/task_llm.go): agent binding → task chain head → global active
  profile. `resolveTaskRoleLLM` (server/task_resolution.go) reports the same.
- Claude Code CLI 2.1.334 accepts `"advisorModel": "<model>"` in the
  `--settings` JSON in `-p` mode. Verified: the stream contains
  `advisor_tool_result` (`advisor_redacted_result` for Opus 5.5 advisors), and
  the `result` line carries `modelUsage` keyed by model id with per-model
  tokens and `costUSD`. The advisor's tokens appear only there, not in
  `result.usage`. An advisor weaker than the executor is skipped by the CLI
  (logged, not an error).
- On `--resume`, `total_cost_usd` and `modelUsage` are **cumulative over the
  session**, while `usage` and `num_turns` cover only the invocation (verified
  on 2.1.334 with two runs of one session). The runner subtracts the previous
  totals, kept in `<ConfigDir>/usage/<session uuid>.json`, so metering sees
  each invocation's share.
- norma (the SDK behind planner and norma workers) has no advisor support, and
  the API-side advisor tool returns encrypted results for current models that
  norma cannot replay. So for norma agents the advisor is an **ARTEX client-side
  tool** that works with any provider format.
- Schema changes go in a numbered migration `db/migrations/NNNN_slug.sql`
  (never edit a published one). The latest upstream is 0029.

## 3. Data model

Migration `0030_agent_advisor_profile.sql`:

```sql
ALTER TABLE agents ADD COLUMN IF NOT EXISTS advisor_llm_profile_id BIGINT
  REFERENCES llm_profiles(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_agents_advisor_llm_profile ON agents(advisor_llm_profile_id);
```

- `db.Agent.AdvisorLLMProfileID *int64` (add to `agentCols` and `scanAgent`).
- `db.SetAgentAdvisorProfile(key string, id *int64) error`, same locking as
  `SetAgentLLMProfile` (agent row lock + `FOR KEY SHARE` on the profile).
- Deleting a profile nulls the column (FK). Check the delete-profile path
  for any "profile in use by agents" check and extend it to this column.

## 4. HTTP API

- `AgentDTO` gains `advisor_llm_profile_id` (number or null).
- `PUT /api/agents/{key}/config` gains tri-state `advisor_llm_profile_id`
  (omitted = unchanged, null = no advisor, number = bind; validated like
  `llm_profile_id`). After saving: invalidate the task agent bundles, as for
  `llm_profile_id`.
- `GET /api/tasks/{id}/llm/resolution`: each role gains
  `advisor: {profile_id, name, model} | null`.

## 5. Runtime

### 5.1 Advisor resolution

`(*Server).advisorFor(agentKey) (prov llm.Provider, cfg agent.Config, ok bool)`:
read `agents.advisor_llm_profile_id`; if set, `providerForProfile(id)` (already
wrapped by `llmrec`, so advisor calls land in `llm_usage` and in the run
budget through the ctx usage sink). Not set or profile invalid → no advisor.

### 5.2 Norma agents: `advisor` tool

A `CoreTool` named `advisor` (package `agent`, file `agent/advisor_tool.go`),
added to an agent's tool list only when that agent has an advisor:

- Input schema: `{"question": string (optional)}`.
- Call: load the current conversation from the transcript store
  (`transcript.SessionIDFrom(ctx)` → `Store.MainPath` → `Load` →
  `transcript.Messages`), render it as plain text (role-tagged, tool calls and
  results summarized, trimmed from the front to ~120k chars keeping the system
  prompt and task), and call the advisor provider (`Complete`) with a fixed
  advisor system prompt: review the agent's state, flag wrong assumptions, say
  what to do next, be concise (≤ 400 words). Return the advice text.
- If no transcript is available, send only the question plus the tool context
  the agent wrote; never fail silently: return an error result naming why.
- Max uses per session: `ARTEX_ADVISOR_MAX_USES` (default 6); over the cap the
  tool returns "advisor budget for this run is used up".
- Read-only, not concurrency-safe, no approval needed (it touches no target).
- Prompt text (tool `Prompt()`): when to call (before substantive work, when
  stuck or about to change approach, before declaring done) and that the advice
  should carry weight but primary evidence wins.
- Wiring: the server adds the tool per agent key (the tool-augment hook or the
  agent constructors). It must survive the DB tools-table filter
  (`SetToolResolve`) like other harness tools; verify and add a test.

### 5.3 Claude Code worker

Per run, the backend asks the server for the worker's resolved main and
advisor profiles (a resolver callback set by the server, taking the run ctx /
task id):

- Main: if the resolved main profile has `format == "anthropic"`, use its
  `model`, `api_key` (→ `ANTHROPIC_API_KEY`) and `base_url`
  (→ `ANTHROPIC_BASE_URL` when non-default). Otherwise fall back to
  `ARTEX_CC_MODEL` / `ARTEX_CC_API_KEY` / `ANTHROPIC_API_KEY`.
  `ClaudeCodeFromEnv` no longer refuses to start without an env key; a run with
  no key from either source fails with a clear error.
- Advisor: if the worker has an advisor profile with `format == "anthropic"`,
  add `"advisorModel": <model>` to the run's `--settings` JSON. A non-anthropic
  advisor profile is ignored for this backend, with one log line per run.
- Usage: the runner parses `result.modelUsage` into
  `Result.ModelUsage map[string]ModelUsage{Usage, CostUSD}`; metering writes
  one `llm_usage` row per model (so advisor tokens are visible under the
  advisor model), and the budget sink receives all of them.

## 6. UI

`web/src/components/agent-editor.tsx`, below "Default model (LLM profile)":

- "Advisor model" select: "None (no advisor)" + every profile (same list as
  the main select, `name · model`). Saved through `saveAgentConfig` with
  `advisor_llm_profile_id`.
- Help text: "A stronger model the agent consults before big steps, when
  stuck, and before finishing. Costs extra tokens per consultation. For the
  Claude Code worker the advisor must be an Anthropic profile at least as
  capable as the main model."
- Types: `Agent.advisor_llm_profile_id?: number | null` (types.ts),
  `saveAgentConfig` patch type (api.ts), mock data/handler.
- Task detail, per-role LLM resolution display: show the advisor model when
  set ("advisor: name · model").

Strings are English, hard-coded, like the rest of the UI.

## 7. Tests

- db: migration applies; set/unset advisor; profile delete nulls it.
- server: config PUT tri-state; resolution includes advisor; `advisorFor`.
- agent: advisor tool renders a transcript, calls a fake provider, enforces
  max uses, errors cleanly with no advisor provider; tool present only when
  bound and not filtered out.
- claudecode: `modelUsage` parsing; settings JSON includes `advisorModel` only
  when set; main-profile resolution precedence.
- web: `npm run build` (typecheck) and existing lint/tests pass.

## 8. Risks

- Advisor calls are expensive (the advisor reads the whole context; a spike
  call used ~130k input tokens). Mitigated by max uses and the budget sink.
- Client-side advisor sees a text rendering, not the native conversation, so
  advice quality depends on the rendering; tool results are truncated.
- Claude Code `advisorModel` is an undocumented settings key; pinned CLI
  version, covered by the spike note above.
