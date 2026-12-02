package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent/claudecode"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/norma/harness"
)

func TestClaudeOutcome(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	bg := context.Background()
	cases := []struct {
		name    string
		ctx     context.Context
		res     *claudecode.Result
		err     error
		reason  harness.TerminalReason
		wantErr bool
	}{
		{"completed", bg, &claudecode.Result{Subtype: "success", StopReason: "end_turn"}, nil, harness.ReasonCompleted, false},
		{"budget exhausted", bg, &claudecode.Result{Subtype: "error_max_budget_usd", IsError: true}, nil, harness.ReasonMaxTurns, false},
		{"timeout", bg, &claudecode.Result{}, claudecode.ErrTimeout, harness.ReasonTimeout, false},
		{"refusal is an error", bg, &claudecode.Result{Subtype: "success", StopReason: "refusal", Text: "declined"}, nil, harness.ReasonCompleted, true},
		// A not-logged-in run reports subtype success but is_error and exit 1:
		// it must never settle the intent as done.
		{"is_error with success subtype", bg, &claudecode.Result{Subtype: "success", IsError: true, ExitCode: 1, Text: "Not logged in"}, nil, harness.ReasonModelError, true},
		{"non-zero exit", bg, &claudecode.Result{Subtype: "success", ExitCode: 2}, nil, harness.ReasonModelError, true},
		{"no result", bg, nil, errors.New("exit 1 without result"), harness.ReasonModelError, true},
		{"cancelled", cancelled, nil, context.Canceled, harness.ReasonAbortedTools, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			reason, err := claudeOutcome(c.ctx, c.res, c.err)
			if reason != c.reason {
				t.Errorf("reason = %q, want %q", reason, c.reason)
			}
			if (err != nil) != c.wantErr {
				t.Errorf("err = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}

func TestClaudePrompt(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "s.jsonl")
	if got := claudePrompt("OVERVIEW", "", "", ""); got != "OVERVIEW" {
		t.Errorf("first run = %q, want the overview", got)
	}
	if got := claudePrompt("", "", "", ""); !strings.Contains(got, "Start executing") {
		t.Errorf("empty overview = %q, want the launch sentence", got)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := claudePrompt("OVERVIEW", transcript, "", ""); got != "Continue." {
		t.Errorf("resumed run = %q, want Continue.", got)
	}
	got := claudePrompt("OVERVIEW", transcript, "req1", "check port 22")
	if !strings.Contains(got, workerChatMarker("req1")) || !strings.Contains(got, "check port 22") {
		t.Errorf("resumed with message = %q, want marker and message", got)
	}
	// The message is already in the transcript (a retry after a model error):
	// do not inject it twice.
	if err := os.WriteFile(transcript, []byte(workerChatMarker("req1")), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := claudePrompt("OVERVIEW", transcript, "req1", "check port 22"); strings.Contains(got, "check port 22") {
		t.Errorf("already recorded message re-injected: %q", got)
	}
	got = claudePrompt("OVERVIEW", "", "req2", "scan it")
	if !strings.HasPrefix(got, "OVERVIEW") || !strings.Contains(got, "scan it") {
		t.Errorf("first run with message = %q", got)
	}
}

func TestClaudeTranscriptPath(t *testing.T) {
	dir := t.TempDir()
	if p := claudeTranscriptPath(dir, "abc"); p != "" {
		t.Fatalf("missing transcript reported as %q", p)
	}
	proj := filepath.Join(dir, "projects", "-tmp-run")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(proj, "abc.jsonl")
	if err := os.WriteFile(want, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if p := claudeTranscriptPath(dir, "abc"); p != want {
		t.Fatalf("transcript = %q, want %q", p, want)
	}
}

func TestClaudeActivityMapper(t *testing.T) {
	_, trace := intercept.WithTrace(context.Background(), "", nil)
	var got []db.Activity
	m := newClaudeActivityMapper(trace, func(a db.Activity) { got = append(got, a) })
	m.onEvent(claudecode.Event{Kind: claudecode.EventThinking, Text: "plan"})
	m.onEvent(claudecode.Event{Kind: claudecode.EventToolUse, ToolName: "mcp__artex__report_finding", ToolUseID: "t1", Input: json.RawMessage(`{"title":"x"}`)})
	m.onEvent(claudecode.Event{Kind: claudecode.EventToolResult, ToolUseID: "t1", Text: "finding #3"})
	m.onEvent(claudecode.Event{Kind: claudecode.EventToolUse, ToolName: "Bash", ToolUseID: "t2", Input: json.RawMessage(`{"command":"id"}`), ParentToolUseID: "t0"})
	m.onEvent(claudecode.Event{Kind: claudecode.EventUsage, Usage: &claudecode.Usage{InputTokens: 10, OutputTokens: 5}})
	m.onEvent(claudecode.Event{Kind: claudecode.EventText, Text: "done"})
	m.finish(&claudecode.Result{Text: "done", Usage: claudecode.Usage{InputTokens: 100, OutputTokens: 50, CacheReadTokens: 7}}, harness.ReasonCompleted, nil)

	kinds := make([]string, len(got))
	for i, a := range got {
		kinds[i] = a.Kind
	}
	want := "thinking,tool_use,tool_result,tool_use,usage,text,result"
	if strings.Join(kinds, ",") != want {
		t.Fatalf("kinds = %s, want %s", strings.Join(kinds, ","), want)
	}
	if got[1].Tool != "report_finding" || got[2].Tool != "report_finding" {
		t.Errorf("MCP prefix not stripped: %q / %q", got[1].Tool, got[2].Tool)
	}
	if !strings.HasPrefix(got[3].Summary, "[subagent] ") {
		t.Errorf("subagent event summary = %q", got[3].Summary)
	}
	res := got[len(got)-1]
	if res.IsError || res.InputTokens == nil || *res.InputTokens != 100 || *res.CacheReadTokens != 7 {
		t.Errorf("result row = %+v", res)
	}
}

func TestClaudeActivityMapperErrorResult(t *testing.T) {
	_, trace := intercept.WithTrace(context.Background(), "", nil)
	var got []db.Activity
	m := newClaudeActivityMapper(trace, func(a db.Activity) { got = append(got, a) })
	m.finish(nil, harness.ReasonModelError, errors.New("claude code: run failed"))
	if len(got) != 1 || !got[0].IsError || !strings.Contains(got[0].Summary, "run failed") {
		t.Fatalf("error result = %+v", got)
	}
}
