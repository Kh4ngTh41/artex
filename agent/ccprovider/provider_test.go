//go:build linux

package ccprovider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/mcpbridge"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

type harness struct {
	t   *testing.T
	m   *Manager
	o   Options
	rec string
	dir string
}

func newHarness(t *testing.T, mut func(*Options)) *harness {
	t.Helper()
	reg := mcpbridge.NewRegistry()
	srv := httptest.NewServer(reg.Handler())
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(dir, "rec.jsonl")
	o := Options{
		Bin:         exe,
		ConfigDir:   filepath.Join(dir, "cfg"),
		BridgeURL:   srv.URL,
		Registry:    reg,
		EnvToken:    "sk-ant-oat01-envtoken",
		HoldTimeout: 30 * time.Second,
		KillGrace:   500 * time.Millisecond,
		ExtraEnv:    []string{"CCP_FAKE=1", "CCP_RECORD=" + rec, "CCP_PIDS=" + filepath.Join(dir, "pids")},
	}
	if mut != nil {
		mut(&o)
	}
	m := NewManager(o)
	t.Cleanup(func() {
		m.Close()
		srv.Close()
	})
	return &harness{t: t, m: m, o: o, rec: rec, dir: dir}
}

func (h *harness) records() []fakeRecord {
	h.t.Helper()
	f, err := os.Open(h.rec)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	var out []fakeRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var r fakeRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

type reply struct {
	msg    llm.Message
	stop   string
	usage  llm.Usage
	events []llm.StreamEvent
}

func (h *harness) call(ctx context.Context, prof Profile, req llm.CompletionRequest) (reply, error) {
	h.t.Helper()
	var r reply
	acc := llm.NewAccumulator()
	for ev, err := range New(h.m, prof).Stream(ctx, req) {
		if err != nil {
			return r, err
		}
		r.events = append(r.events, ev)
		acc.Add(ev)
	}
	r.msg, r.stop, r.usage = acc.Message(), acc.StopReason, acc.Usage
	return r, nil
}

func (h *harness) mustCall(ctx context.Context, prof Profile, req llm.CompletionRequest) reply {
	h.t.Helper()
	r, err := h.call(ctx, prof, req)
	if err != nil {
		h.t.Fatalf("call: %v", err)
	}
	return r
}

var testProf = Profile{Name: "cc", Model: "claude-test-model", Effort: "high"}

var testTools = []llm.ToolSchema{
	{Name: "record_fact", Description: "Record a fact.", InputSchema: map[string]any{"type": "object"}},
	{Name: "lookup", Description: "Look something up.", InputSchema: map[string]any{"type": "object"}},
}

func toolResults(texts map[string]string, ids ...string) llm.Message {
	m := llm.Message{Role: llm.RoleUser}
	for _, id := range ids {
		m.Content = append(m.Content, llm.ToolResultText(id, texts[id], false))
	}
	return m
}

func hasArg(args []string, flag string) bool { return slices.Contains(args, flag) }

func envOf(rec fakeRecord, key string) (string, bool) {
	for _, kv := range rec.Env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v, true
		}
	}
	return "", false
}

func TestNewConversationNoToolsAndResume(t *testing.T) {
	t.Setenv("CCP_CANARY", "leak")
	h := newHarness(t, nil)
	ctx := context.Background()
	req := llm.CompletionRequest{System: []string{"system A", "system B"}, Messages: []llm.Message{llm.UserText("hello")}, MaxTokens: 1000}
	r := h.mustCall(ctx, testProf, req)
	if got := r.msg.Text(); got != "echo: hello" {
		t.Fatalf("text = %q", got)
	}
	if r.stop != "end_turn" {
		t.Fatalf("stop = %q", r.stop)
	}
	for _, b := range r.msg.Content {
		if b.Type != llm.BlockText {
			t.Fatalf("unexpected block %q (thinking must not be forwarded)", b.Type)
		}
	}
	if want := (llm.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 5, CacheWriteTokens: 7}); r.usage != want {
		t.Fatalf("usage = %+v, want %+v", r.usage, want)
	}
	recs := h.records()
	if len(recs) != 1 {
		t.Fatalf("invocations = %d", len(recs))
	}
	a := recs[0].Args
	sid, ok := argVal(a, "--session-id")
	if !ok || hasArg(a, "--resume") {
		t.Fatalf("session flag: %v", a)
	}
	for _, f := range []string{"--strict-mcp-config", "--disable-slash-commands", "--include-partial-messages", "--verbose"} {
		if !hasArg(a, f) {
			t.Errorf("missing %s in %v", f, a)
		}
	}
	for flag, want := range map[string]string{"--tools": "", "--setting-sources": "", "--output-format": "stream-json", "--model": "claude-test-model", "--effort": "high"} {
		if v, ok := argVal(a, flag); !ok || v != want {
			t.Errorf("%s = %q (%v), want %q", flag, v, ok, want)
		}
	}
	if hasArg(a, "--mcp-config") || hasArg(a, "--allowedTools") {
		t.Errorf("no-tools run got MCP flags: %v", a)
	}
	if recs[0].System != "system A\n\nsystem B" {
		t.Errorf("system = %q", recs[0].System)
	}
	if recs[0].Prompt != "hello" {
		t.Errorf("prompt = %q", recs[0].Prompt)
	}
	if recs[0].Cwd != filepath.Join(h.o.ConfigDir, "cwd") {
		t.Errorf("cwd = %q", recs[0].Cwd)
	}
	for k, want := range map[string]string{
		"CLAUDE_CONFIG_DIR": h.o.ConfigDir, "CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-envtoken",
		"MCP_TOOL_TIMEOUT": "1800000", "DISABLE_AUTOUPDATER": "1", "DISABLE_TELEMETRY": "1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
	} {
		if v, _ := envOf(recs[0], k); v != want {
			t.Errorf("env %s = %q, want %q", k, v, want)
		}
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "CCP_CANARY"} {
		if _, ok := envOf(recs[0], k); ok {
			t.Errorf("env leaks %s", k)
		}
	}

	// New user turn: --resume of the same session, prompt = the new message.
	req2 := req
	req2.Messages = append(slices.Clone(req.Messages), r.msg, llm.UserText("and now?"))
	r2 := h.mustCall(ctx, testProf, req2)
	if got := r2.msg.Text(); got != "echo: and now?" {
		t.Fatalf("turn 2 text = %q", got)
	}
	recs = h.records()
	if len(recs) != 2 {
		t.Fatalf("invocations = %d", len(recs))
	}
	if v, _ := argVal(recs[1].Args, "--resume"); v != sid || hasArg(recs[1].Args, "--session-id") {
		t.Fatalf("turn 2 args = %v (session %s)", recs[1].Args, sid)
	}
	if recs[1].Prompt != "and now?" {
		t.Fatalf("turn 2 prompt = %q", recs[1].Prompt)
	}
}

func toolPrompt(lines ...string) llm.Message { return llm.UserText(strings.Join(lines, "\n")) }

func TestToolTurnContinuationParallel(t *testing.T) {
	for _, meta := range []bool{true, false} {
		t.Run("meta="+strconv.FormatBool(meta), func(t *testing.T) {
			h := newHarness(t, func(o *Options) {
				if !meta {
					o.ExtraEnv = append(o.ExtraEnv, "CCP_NO_META=1")
				}
			})
			ctx := context.Background()
			req := llm.CompletionRequest{
				System: []string{"sys"},
				Tools:  testTools,
				Messages: []llm.Message{toolPrompt(
					`TOOL record_fact {"k":1}`,
					`TOOL lookup {"q":"a"}`,
					`TOOL record_fact {"k":2}`,
				)},
			}
			r1 := h.mustCall(ctx, testProf, req)
			if r1.stop != "tool_use" {
				t.Fatalf("stop = %q", r1.stop)
			}
			uses := r1.msg.ToolUses()
			if len(uses) != 3 {
				t.Fatalf("tool uses = %+v", r1.msg.Content)
			}
			wantNames := []string{"record_fact", "lookup", "record_fact"}
			for i, u := range uses {
				if u.Name != wantNames[i] || u.ID != "toolu_"+strconv.Itoa(i+1) {
					t.Fatalf("tool use %d = %s %s", i, u.ID, u.Name)
				}
			}
			if string(uses[2].Input) != `{"k":2}` {
				t.Fatalf("input = %s", uses[2].Input)
			}
			if r1.msg.Text() != "Calling tools." {
				t.Fatalf("text = %q", r1.msg.Text())
			}
			// One API message, printed as four assistant lines with the same
			// id and usage: counted once.
			if want := (llm.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 5, CacheWriteTokens: 7}); r1.usage != want {
				t.Fatalf("usage = %+v, want %+v", r1.usage, want)
			}
			recs := h.records()
			if len(recs) != 1 {
				t.Fatalf("invocations = %d", len(recs))
			}
			if v, _ := argVal(recs[0].Args, "--allowedTools"); v != "mcp__artex__record_fact,mcp__artex__lookup" {
				t.Fatalf("--allowedTools = %q", v)
			}
			if !strings.Contains(recs[0].MCP, "/api/cc-bridge/mcp") {
				t.Fatalf("mcp config = %s", recs[0].MCP)
			}

			// Results in a different order than the blocks, plus a reminder
			// norma appended after them.
			results := map[string]string{"toolu_1": "r1", "toolu_2": "r2", "toolu_3": "r3"}
			req2 := req
			req2.Messages = append(slices.Clone(req.Messages), r1.msg,
				toolResults(results, "toolu_3", "toolu_1", "toolu_2"),
				llm.UserText("REMINDER"))
			r2 := h.mustCall(ctx, testProf, req2)
			if got := r2.msg.Text(); got != "got: r1|r2|r3+REMINDER" {
				t.Fatalf("final text = %q", got)
			}
			if r2.stop != "end_turn" {
				t.Fatalf("stop = %q", r2.stop)
			}
			if want := (llm.Usage{InputTokens: 200, OutputTokens: 20, CacheReadTokens: 5, CacheWriteTokens: 7}); r2.usage != want {
				t.Fatalf("usage = %+v, want %+v", r2.usage, want)
			}
			if n := len(h.records()); n != 1 {
				t.Fatalf("continuation started a new process (%d invocations)", n)
			}
		})
	}
}

func TestRepeatReturnsCached(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	req := llm.CompletionRequest{Tools: testTools, Messages: []llm.Message{toolPrompt(`TOOL lookup {"q":"x"}`)}}
	r1 := h.mustCall(ctx, testProf, req)
	r2 := h.mustCall(ctx, testProf, req) // norma / the pool retried
	if fingerprint(r1.msg) != fingerprint(r2.msg) || r2.stop != "tool_use" {
		t.Fatalf("repeat differs: %+v vs %+v", r1.msg, r2.msg)
	}
	if r2.usage != (llm.Usage{}) {
		t.Fatalf("repeat billed again: %+v", r2.usage)
	}
	if n := len(h.records()); n != 1 {
		t.Fatalf("invocations = %d", n)
	}
	req2 := req
	req2.Messages = append(slices.Clone(req.Messages), r2.msg, toolResults(map[string]string{"toolu_1": "found"}, "toolu_1"))
	if got := h.mustCall(ctx, testProf, req2).msg.Text(); got != "got: found" {
		t.Fatalf("continuation after repeat = %q", got)
	}
}

func TestHistoryMismatchSeedsFreshSession(t *testing.T) {
	h := newHarness(t, nil)
	ctx := transcript.WithSessionID(context.Background(), "conv-1")
	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hello")}}
	r := h.mustCall(ctx, testProf, req)
	// Compaction rewrote the assistant turn.
	req2 := llm.CompletionRequest{Messages: []llm.Message{
		llm.UserText("hello"),
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("summary of earlier work")}},
		llm.UserText("next step"),
	}}
	_ = r
	h.mustCall(ctx, testProf, req2)
	recs := h.records()
	if len(recs) != 2 {
		t.Fatalf("invocations = %d", len(recs))
	}
	id1, _ := argVal(recs[0].Args, "--session-id")
	id2, ok := argVal(recs[1].Args, "--session-id")
	if !ok || id2 == id1 {
		t.Fatalf("expected a fresh session, got %v", recs[1].Args)
	}
	p := recs[1].Prompt
	if !strings.Contains(p, "<transcript>") || !strings.Contains(p, "[assistant] summary of earlier work") || !strings.HasSuffix(p, "next step") {
		t.Fatalf("seed prompt = %q", p)
	}
}

func TestCancelKillsProcessGroup(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := h.call(ctx, testProf, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("HANG")}})
		errc <- err
	}()
	pidsPath := filepath.Join(h.dir, "pids")
	var pids []int
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidsPath); err == nil {
			for _, f := range strings.Fields(string(b)) {
				n, _ := strconv.Atoi(f)
				pids = append(pids, n)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(pids) != 2 {
		t.Fatalf("pids = %v", pids)
	}
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Stream did not return after cancel")
	}
	for _, pid := range pids {
		deadline := time.Now().Add(5 * time.Second)
		for pidAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if pidAlive(pid) {
			t.Fatalf("pid %d survived cancellation", pid)
		}
	}
}

func waitInvocationGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for pidAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if pidAlive(pid) {
		t.Fatalf("pid %d still alive", pid)
	}
}

func TestHoldTimeoutKillsAndRebuilds(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.HoldTimeout = 300 * time.Millisecond })
	ctx := context.Background()
	req := llm.CompletionRequest{Tools: testTools, Messages: []llm.Message{toolPrompt(`TOOL record_fact {"k":1}`)}}
	r1 := h.mustCall(ctx, testProf, req)
	recs := h.records()
	waitInvocationGone(t, recs[0].Pid)

	req2 := req
	req2.Messages = append(slices.Clone(req.Messages), r1.msg, toolResults(map[string]string{"toolu_1": "late result"}, "toolu_1"))
	h.mustCall(ctx, testProf, req2)
	recs = h.records()
	if len(recs) != 2 {
		t.Fatalf("invocations = %d", len(recs))
	}
	if _, ok := argVal(recs[1].Args, "--session-id"); !ok {
		t.Fatalf("expected a fresh session: %v", recs[1].Args)
	}
	if p := recs[1].Prompt; !strings.Contains(p, "[tool result for toolu_1]") || !strings.Contains(p, "late result") || !strings.Contains(p, "[assistant tool call toolu_1] record_fact") {
		t.Fatalf("seed prompt = %q", p)
	}
}

func TestDesyncRebuilds(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	req := llm.CompletionRequest{Tools: testTools, Messages: []llm.Message{toolPrompt(`TOOL record_fact {"k":1}`, "SELFANSWER")}}
	r1 := h.mustCall(ctx, testProf, req)
	time.Sleep(300 * time.Millisecond) // let the unsolicited tool_result line arrive
	req2 := req
	req2.Messages = append(slices.Clone(req.Messages), r1.msg, toolResults(map[string]string{"toolu_1": "ok"}, "toolu_1"))
	h.mustCall(ctx, testProf, req2)
	recs := h.records()
	if len(recs) != 2 {
		t.Fatalf("invocations = %d", len(recs))
	}
	if _, ok := argVal(recs[1].Args, "--session-id"); !ok || !strings.Contains(recs[1].Prompt, "<transcript>") {
		t.Fatalf("expected a seeded fresh session: %v %q", recs[1].Args, recs[1].Prompt)
	}
	waitInvocationGone(t, recs[0].Pid)
}

func TestProcessCapEvictsLongestParked(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.MaxProcs = 1 })
	ctx := context.Background()
	reqA := llm.CompletionRequest{Tools: testTools, Messages: []llm.Message{toolPrompt(`TOOL lookup {"q":"A"}`)}}
	rA := h.mustCall(ctx, testProf, reqA) // parked, holds the only slot
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if got := h.mustCall(cctx, testProf, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("B")}}).msg.Text(); got != "echo: B" {
		t.Fatalf("B = %q", got)
	}
	// A was evicted: its continuation is rebuilt from history.
	reqA2 := reqA
	reqA2.Messages = append(slices.Clone(reqA.Messages), rA.msg, toolResults(map[string]string{"toolu_1": "a"}, "toolu_1"))
	h.mustCall(cctx, testProf, reqA2)
	recs := h.records()
	if len(recs) != 3 || !strings.Contains(recs[2].Prompt, "<transcript>") {
		t.Fatalf("records = %d, last prompt %q", len(recs), recs[len(recs)-1].Prompt)
	}
}

func TestResumeMissingRebuilds(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	req := llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hello")}}
	r := h.mustCall(ctx, testProf, req)
	// The CLI lost its transcript (e.g. config dir wiped).
	matches, _ := filepath.Glob(filepath.Join(h.o.ConfigDir, "fake-session-*"))
	for _, m := range matches {
		os.Remove(m)
	}
	req2 := llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hello"), r.msg, llm.UserText("again")}}
	r2 := h.mustCall(ctx, testProf, req2)
	recs := h.records()
	if len(recs) != 3 {
		t.Fatalf("invocations = %d", len(recs))
	}
	if !hasArg(recs[1].Args, "--resume") || !hasArg(recs[2].Args, "--session-id") || !strings.Contains(recs[2].Prompt, "<transcript>") {
		t.Fatalf("fallback args: %v / %v", recs[1].Args, recs[2].Args)
	}
	if !strings.HasPrefix(r2.msg.Text(), "echo: This conversation was restarted") {
		t.Fatalf("reply = %q", r2.msg.Text())
	}
}

func TestQuotaAndAuthErrors(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	_, err := h.call(ctx, testProf, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("QUOTA")}})
	var e *Error
	if !errors.As(err, &e) || !e.Quota {
		t.Fatalf("quota err = %v", err)
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "quota exceeded") || !strings.Contains(msg, "2025-07-31t22:13:20z") || strings.Contains(msg, "rate") {
		t.Fatalf("quota message = %q", err)
	}
	_, err = h.call(ctx, testProf, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("AUTH")}})
	if !errors.As(err, &e) || !e.Auth {
		t.Fatalf("auth err = %v", err)
	}
	if !strings.Contains(err.Error(), "status 401") || !strings.Contains(err.Error(), "CLAUDE_CODE_OAUTH_TOKEN from the server environment") {
		t.Fatalf("auth message = %q", err)
	}
}

func TestCredentialSelection(t *testing.T) {
	cases := []struct {
		key, env, wantName, wantValue string
		login, wantErr                bool
	}{
		{"sk-ant-oat01-abc", "sk-ant-oat01-env", "CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat01-abc", false, false},
		{" sk-ant-api03-key ", "sk-ant-oat01-env", "ANTHROPIC_API_KEY", "sk-ant-api03-key", false, false},
		{"", "sk-ant-oat01-env", "CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat01-env", false, false},
		{"", "", "", "", false, true},
		// CLI login: no variable, wins over the env token, loses to a profile key.
		{"", "sk-ant-oat01-env", "", "", true, false},
		{"", "", "", "", true, false},
		{"sk-ant-oat01-abc", "", "CLAUDE_CODE_OAUTH_TOKEN", "sk-ant-oat01-abc", true, false},
	}
	for _, c := range cases {
		cred, err := selectCredential(c.key, c.env, c.login)
		if c.wantErr {
			if !errors.Is(err, errNoCredential) {
				t.Errorf("%q/%q: err = %v", c.key, c.env, err)
			}
			continue
		}
		if err != nil || cred.name != c.wantName || cred.value != c.wantValue {
			t.Errorf("%q/%q: got %+v %v", c.key, c.env, cred, err)
		}
	}

	// End to end, CLI login: no credential variable and no CLAUDE_CONFIG_DIR,
	// so the CLI reads the login from its default config dir.
	{
		h := newHarness(t, func(o *Options) { o.UseCLILogin = true })
		h.mustCall(context.Background(), testProf, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}})
		rec := h.records()[0]
		for _, k := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CONFIG_DIR"} {
			if _, ok := envOf(rec, k); ok {
				t.Errorf("CLI login mode set %s", k)
			}
		}
	}

	// End to end: the child gets exactly one credential variable.
	for _, c := range []struct{ key, want, absent string }{
		{"sk-ant-api03-key", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"},
		{"sk-ant-oat01-prof", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY"},
	} {
		h := newHarness(t, nil)
		prof := testProf
		prof.APIKey = c.key
		h.mustCall(context.Background(), prof, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}})
		rec := h.records()[0]
		if v, _ := envOf(rec, c.want); v != c.key {
			t.Errorf("%s = %q, want %q", c.want, v, c.key)
		}
		if _, ok := envOf(rec, c.absent); ok {
			t.Errorf("both credentials set for key %q", c.key)
		}
	}

	h := newHarness(t, func(o *Options) { o.EnvToken = "" })
	_, err := h.call(context.Background(), testProf, llm.CompletionRequest{Messages: []llm.Message{llm.UserText("hi")}})
	if !errors.Is(err, errNoCredential) {
		t.Fatalf("no credential: err = %v", err)
	}
	if len(h.records()) != 0 {
		t.Fatal("started the CLI without a credential")
	}
}

func TestLazyProviderWithoutManager(t *testing.T) {
	prev := Default()
	SetDefault(nil)
	defer SetDefault(prev)
	_, _, _, err := NewLazy(testProf).Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("x")}})
	if !errors.Is(err, errNotConfigured) {
		t.Fatalf("err = %v", err)
	}
}

func TestClassifyFailure(t *testing.T) {
	for _, c := range []struct {
		text        string
		quota, auth bool
	}{
		{"Claude AI usage limit reached|1754000000", true, false},
		{"5-hour limit reached ∙ resets 3pm (Europe/Paris)", true, false},
		{"You've hit your limit · resets 11pm", true, false},
		{"Invalid API key · Please run /login", false, true},
		{`API Error: 401 {"type":"error","error":{"type":"authentication_error","message":"OAuth token has expired."}}`, false, true},
		{"API Error: 529 Overloaded", false, false},
	} {
		err := ClassifyFailure(c.text)
		var e *Error
		if !errors.As(err, &e) || e.Quota != c.quota || e.Auth != c.auth {
			t.Errorf("%q → %v (%+v)", c.text, err, e)
		}
	}
	if got := ClassifyFailure("5-hour limit reached ∙ resets 3pm (Europe/Paris)").Error(); !strings.Contains(got, "resets 3pm (Europe/Paris)") {
		t.Errorf("reset kept: %q", got)
	}
}
