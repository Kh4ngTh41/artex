# Planner heartbeat: skip no-change patrols while workers progress

Status: implemented on `feat/claude-code-worker`.

## Problem

`plannerLoop` (server/engine.go) runs a full planning round on every heartbeat
tick (per-task interval, floor 600 s), whatever the state. Each round sends the
whole planner context to the model. While long intents are in flight and
nothing has changed, the round usually ends with no action, and on a long task
these patrols are a large share of the planner's tokens.

Quiet mode (#79, default on) already drops *edge* rounds while work is in
flight and the open-goal set is unchanged, and drains their triggers. The
heartbeat is then the planner's only catch-up path for what those edges
carried (an intent finished, a finding), so a heartbeat skip must look at the
whole graph, not only the goals.

## Rule

With `PlanQuietMode` on, a heartbeat round is skipped (no LLM call, no round
marker, triggers kept, `lastRoundEnd` unchanged) only when all hold:

1. The graph fingerprint equals the one stored after the last real round.
   Fingerprint = per kind and state, the node count and max id, over goals,
   intents, findings and hints. Facts and digests are left out: facts recorded
   by a running intent are consumed when it finishes, and its state change is
   in the fingerprint. Assets live in another table and are not seen; the skip
   cap bounds that gap. `updated_at` is not used: claim renewal bumps it every
   15 s.
2. Work is in flight: `HasRunnableOrRunningIntent`. With nothing runnable or
   running the round still runs (it is the stalled-exploration prompt).
3. No running intent is quiet for longer than the heartbeat interval (no
   activity row for it in that window). A stalled worker is what the patrol is
   for.
4. Fewer than `ARTEX_PLAN_HEARTBEAT_MAX_SKIPS` heartbeats (default 2) were
   skipped in a row, so an off-track but busy worker is still reviewed at
   least every (max skips + 1) intervals. `0` turns the skip off.

Any store error means plan, as quiet mode does. Every real round (edge,
heartbeat, recovery) stores the fingerprint and resets the skip counter. Each
skip is logged (`[planner] task N quiet: heartbeat skipped (k/max)`), so the
saving can be read from the logs.

## Tests

`server/planner_quiet_test.go`: skip when unchanged and progressing; plan when
a node changes state, when a finding appears, when a running intent is stalled,
when nothing is in flight, after the cap, with the knob at 0, and with no stored
fingerprint.
