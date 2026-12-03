//go:build linux

package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The test binary doubles as the fake `claude`: when CC_FAKE is set in its
// environment (passed through Config.Env), TestMain runs fakeClaude instead
// of the tests.
func TestMain(m *testing.M) {
	if sc := os.Getenv("CC_FAKE"); sc != "" {
		os.Exit(fakeClaude(sc))
	}
	os.Exit(m.Run())
}

// invocation is what the fake records about each start.
type invocation struct {
	Args  []string            `json:"args"`
	Env   []string            `json:"env"`
	Cwd   string              `json:"cwd"`
	Files map[string]fileSnap `json:"files"` // flag -> file seen at start
}

type fileSnap struct {
	Mode    uint32 `json:"mode"`
	Content string `json:"content"`
}

func flagValue(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

func fakeClaude(scenario string) int {
	args := os.Args[1:]
	inv := invocation{Args: args, Env: os.Environ(), Files: map[string]fileSnap{}}
	inv.Cwd, _ = os.Getwd()
	for _, fl := range []string{"--mcp-config", "--settings", "--append-system-prompt-file"} {
		if p, ok := flagValue(args, fl); ok {
			st, err := os.Stat(p)
			if err == nil {
				b, _ := os.ReadFile(p)
				inv.Files[fl] = fileSnap{Mode: uint32(st.Mode().Perm()), Content: string(b)}
			}
		}
	}
	if rec := os.Getenv("CC_RECORD"); rec != "" {
		f, err := os.OpenFile(rec, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			b, _ := json.Marshal(inv)
			f.Write(append(b, '\n'))
			f.Close()
		}
	}
	_, hasSessionID := flagValue(args, "--session-id")
	_, hasResume := flagValue(args, "--resume")
	id, _ := flagValue(args, "--session-id")
	if hasResume {
		id, _ = flagValue(args, "--resume")
	}
	out := func(s string) { fmt.Fprintln(os.Stdout, s) }

	switch scenario {
	case "success":
		emitSuccess(out, id)
		return 0
	case "notloggedin":
		out(`{"type":"system","subtype":"init","session_id":"` + id + `","apiKeySource":"none"}`)
		out(`{"type":"result","subtype":"success","is_error":true,"result":"Not logged in · Please run /login","total_cost_usd":0,"num_turns":1,"session_id":"` + id + `"}`)
		return 1
	case "inuse":
		if hasSessionID {
			fmt.Fprintf(os.Stderr, "Error: Session ID %s is already in use.\n", id)
			return 1
		}
		emitSuccess(out, id)
		return 0
	case "noconv":
		if hasResume {
			out("No conversation found with session ID: " + id)
			out(`{"type":"result","subtype":"error_during_execution","is_error":true,"result":"No conversation found with session ID: ` + id + `","session_id":"` + id + `"}`)
			return 1
		}
		emitSuccess(out, id)
		return 0
	case "noresult":
		out("not json at all")
		fmt.Fprintln(os.Stderr, "boom: something broke")
		return 3
	case "hang":
		if os.Getenv("CC_IGNORE_TERM") == "1" {
			signal.Ignore(syscall.SIGTERM)
		}
		sl := exec.Command("sleep", "60")
		sl.Stdout = os.Stdout // hold the pipe like a real tool subprocess would
		if err := sl.Start(); err != nil {
			fmt.Fprintln(os.Stderr, "spawn sleep:", err)
			return 2
		}
		out(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"working"}]},"parent_tool_use_id":null}`)
		pf := os.Getenv("CC_PIDFILE")
		tmp := pf + ".tmp"
		os.WriteFile(tmp, []byte(fmt.Sprintf("%d %d", os.Getpid(), sl.Process.Pid)), 0o600)
		os.Rename(tmp, pf)
		time.Sleep(time.Hour)
	}
	fmt.Fprintln(os.Stderr, "unknown scenario", scenario)
	return 2
}

func emitSuccess(out func(string), id string) {
	out(`{"type":"system","subtype":"init","session_id":"` + id + `","tools":["Bash"],"mcp_servers":[],"model":"m","apiKeySource":"none"}`)
	out(`garbage line that is not json`)
	out(`{"type":"system","subtype":"thinking_tokens","n":3}`)
	out(`{"type":"rate_limit_event","x":1}`)
	out(`{"type":"brand_new_event","x":1}`)
	out(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"hello"},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"echo hi"}}],"usage":{"input_tokens":4,"cache_creation_input_tokens":6537,"cache_read_input_tokens":6121,"output_tokens":606}},"parent_tool_use_id":null,"session_id":"` + id + `"}`)
	out(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"hi"}]},"parent_tool_use_id":null}`)
	out(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"Read","input":{"file_path":"/x"}}]},"parent_tool_use_id":"toolu_parent"}`)
	out(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":[{"type":"text","text":"a"},{"type":"image"},{"type":"text","text":"b"}],"is_error":true}]},"parent_tool_use_id":"toolu_parent"}`)
	out(`{"type":"result","subtype":"success","is_error":false,"stop_reason":"end_turn","result":"final text","total_cost_usd":0.0016,"num_turns":3,"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30,"cache_creation_input_tokens":40},"session_id":"` + id + `"}`)
}

// harness bundles one test's config and recorder.
type harness struct {
	t      *testing.T
	cfg    Config
	record string
	pid    string
}

func newHarness(t *testing.T, scenario string, extraEnv ...string) *harness {
	t.Helper()
	dir := t.TempDir()
	h := &harness{t: t, record: filepath.Join(dir, "record.jsonl"), pid: filepath.Join(dir, "pids")}
	h.cfg = Config{
		Bin:       os.Args[0],
		ConfigDir: filepath.Join(dir, "cc"),
		Env: append([]string{
			"CC_FAKE=" + scenario,
			"CC_RECORD=" + h.record,
			"CC_PIDFILE=" + h.pid,
		}, extraEnv...),
	}
	return h
}

func (h *harness) spec() RunSpec {
	return RunSpec{SessionKey: "worker:" + h.t.Name(), WorkDir: h.t.TempDir(), Prompt: "do the thing"}
}

func (h *harness) invocations() []invocation {
	h.t.Helper()
	f, err := os.Open(h.record)
	if err != nil {
		h.t.Fatalf("no invocation recorded: %v", err)
	}
	defer f.Close()
	var out []invocation
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var inv invocation
		if err := json.Unmarshal(sc.Bytes(), &inv); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, inv)
	}
	return out
}

func collect(evs *[]Event) func(Event) { return func(e Event) { *evs = append(*evs, e) } }

func TestRunSuccessEvents(t *testing.T) {
	h := newHarness(t, "success")
	var evs []Event
	res, err := Run(context.Background(), h.cfg, h.spec(), collect(&evs))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := Result{Subtype: "success", StopReason: "end_turn", Text: "final text", CostUSD: 0.0016, NumTurns: 3,
		SessionID: SessionUUID("worker:" + t.Name()), Usage: Usage{InputTokens: 10, OutputTokens: 20, CacheReadTokens: 30, CacheWriteTokens: 40}}
	got := *res
	if !strings.Contains(got.Stderr, "garbage line") {
		t.Errorf("non-JSON stdout line not kept for diagnostics: %q", got.Stderr)
	}
	got.Stderr = ""
	if !reflect.DeepEqual(got, want) { // Result holds a map (ModelUsage)
		t.Fatalf("result:\n got %+v\nwant %+v", got, want)
	}

	kinds := make([]EventKind, len(evs))
	for i, e := range evs {
		kinds[i] = e.Kind
	}
	wantKinds := []EventKind{EventThinking, EventText, EventToolUse, EventUsage, EventToolResult, EventToolUse, EventToolResult, EventResult}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("event kinds:\n got %v\nwant %v", kinds, wantKinds)
	}
	if evs[0].Text != "hmm" || evs[1].Text != "hello" {
		t.Errorf("thinking/text: %+v %+v", evs[0], evs[1])
	}
	if e := evs[2]; e.ToolName != "Bash" || e.ToolUseID != "toolu_1" || string(e.Input) != `{"command":"echo hi"}` || e.ParentToolUseID != "" {
		t.Errorf("tool_use: %+v", e)
	}
	if u := evs[3].Usage; u == nil || *u != (Usage{InputTokens: 4, OutputTokens: 606, CacheReadTokens: 6121, CacheWriteTokens: 6537}) {
		t.Errorf("usage: %+v", u)
	}
	if e := evs[4]; e.Text != "hi" || e.IsError || e.ToolUseID != "toolu_1" {
		t.Errorf("tool_result: %+v", e)
	}
	if e := evs[5]; e.ParentToolUseID != "toolu_parent" || e.ToolName != "Read" {
		t.Errorf("subagent tool_use: %+v", e)
	}
	if e := evs[6]; e.ParentToolUseID != "toolu_parent" || !e.IsError || e.Text != "a\nb" {
		t.Errorf("subagent tool_result: %+v", e)
	}
	if e := evs[7]; e.Text != "final text" || e.Usage == nil || e.Usage.OutputTokens != 20 {
		t.Errorf("result event: %+v", e)
	}
}

func TestRunNotLoggedInIsResultNotError(t *testing.T) {
	h := newHarness(t, "notloggedin")
	res, err := Run(context.Background(), h.cfg, h.spec(), nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !res.IsError || res.ExitCode != 1 || res.Subtype != "success" || !strings.Contains(res.Text, "Not logged in") {
		t.Fatalf("result: %+v", res)
	}
	if n := len(h.invocations()); n != 1 {
		t.Fatalf("invocations = %d, want 1", n)
	}
}

func TestRunNoResultIsError(t *testing.T) {
	h := newHarness(t, "noresult")
	res, err := Run(context.Background(), h.cfg, h.spec(), nil)
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "code 3") || !strings.Contains(err.Error(), "boom: something broke") {
		t.Fatalf("error lacks exit code or stderr tail: %v", err)
	}
	if res == nil || res.ExitCode != 3 {
		t.Fatalf("partial result: %+v", res)
	}
}

func TestRunAlreadyInUseRetriesWithResume(t *testing.T) {
	h := newHarness(t, "inuse")
	var evs []Event
	res, err := Run(context.Background(), h.cfg, h.spec(), collect(&evs))
	if err != nil || res.IsError {
		t.Fatalf("Run: %v %+v", err, res)
	}
	invs := h.invocations()
	if len(invs) != 2 {
		t.Fatalf("invocations = %d, want 2", len(invs))
	}
	id := SessionUUID(h.spec().SessionKey)
	if v, _ := flagValue(invs[0].Args, "--session-id"); v != id {
		t.Errorf("first attempt args: %q", invs[0].Args)
	}
	if v, _ := flagValue(invs[1].Args, "--resume"); v != id {
		t.Errorf("retry args: %q", invs[1].Args)
	}
	if _, ok := flagValue(invs[1].Args, "--session-id"); ok {
		t.Errorf("retry still has --session-id: %q", invs[1].Args)
	}
}

func TestRunNoConversationRetriesWithSessionID(t *testing.T) {
	h := newHarness(t, "noconv")
	spec := h.spec()
	id := SessionUUID(spec.SessionKey)
	// A transcript makes Run pick --resume first.
	proj := filepath.Join(h.cfg.ConfigDir, "projects", "-some-cwd")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, id+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var evs []Event
	res, err := Run(context.Background(), h.cfg, spec, collect(&evs))
	if err != nil || res.IsError || res.Text != "final text" {
		t.Fatalf("Run: %v %+v", err, res)
	}
	invs := h.invocations()
	if len(invs) != 2 {
		t.Fatalf("invocations = %d, want 2", len(invs))
	}
	if v, _ := flagValue(invs[0].Args, "--resume"); v != id {
		t.Errorf("first attempt should resume: %q", invs[0].Args)
	}
	if v, _ := flagValue(invs[1].Args, "--session-id"); v != id {
		t.Errorf("retry should use --session-id: %q", invs[1].Args)
	}
	// The rejected attempt's result must not leak to the caller.
	n := 0
	for _, e := range evs {
		if e.Kind == EventResult {
			n++
		}
	}
	if n != 1 {
		t.Errorf("result events = %d, want 1", n)
	}
}

func TestRunArgvAndFiles(t *testing.T) {
	t.Setenv("ARTEX_TEST_SECRET", "hunter2")
	h := newHarness(t, "success", "ANTHROPIC_API_KEY=sk-test")
	h.cfg.Model = "claude-opus-5-5"
	h.cfg.Effort = "high"
	h.cfg.MaxBudgetUSD = 2.5
	h.cfg.BuiltinTools = []string{} // empty, not nil: --tools ""
	h.cfg.DisallowedTools = []string{"WebFetch", "WebSearch"}
	h.cfg.Agents = json.RawMessage(`{"r":{"description":"d","prompt":"p"}}`)
	spec := h.spec()
	spec.MCPConfig = []byte(`{"mcpServers":{}}`)
	spec.Settings = []byte(`{"hooks":{}}`)
	spec.SystemAppend = "be careful"
	if _, err := Run(context.Background(), h.cfg, spec, nil); err != nil {
		t.Fatal(err)
	}
	inv := h.invocations()[0]
	a := inv.Args
	if len(a) < 2 || a[0] != "-p" || a[1] != "do the thing" {
		t.Fatalf("prompt must come first: %q", a)
	}
	for _, bad := range []string{"--allowedTools", "--allowed-tools", "--dangerously-skip-permissions"} {
		if slices.Contains(a, bad) {
			t.Errorf("argv contains %s: %q", bad, a)
		}
	}
	checks := map[string]string{
		"--output-format": "stream-json", "--setting-sources": "", "--model": "claude-opus-5-5",
		"--effort": "high", "--max-budget-usd": "2.5", "--tools": "", "--disallowed-tools": "WebFetch,WebSearch",
		"--agents": `{"r":{"description":"d","prompt":"p"}}`, "--session-id": SessionUUID(spec.SessionKey),
	}
	for fl, want := range checks {
		if v, ok := flagValue(a, fl); !ok || v != want {
			t.Errorf("%s = %q (present %v), want %q", fl, v, ok, want)
		}
	}
	for _, fl := range []string{"--verbose", "--strict-mcp-config", "--forward-subagent-text"} {
		if !slices.Contains(a, fl) {
			t.Errorf("missing %s", fl)
		}
	}
	if slices.Contains(a, "--resume") {
		t.Errorf("unexpected --resume without transcript")
	}
	if a[len(a)-2] != "--session-id" {
		t.Errorf("session flag must be last: %q", a)
	}
	// Order of the middle flags follows the spec.
	order := []string{"--output-format", "--verbose", "--setting-sources", "--strict-mcp-config", "--model", "--effort",
		"--max-budget-usd", "--settings", "--mcp-config", "--append-system-prompt-file", "--tools", "--disallowed-tools",
		"--agents", "--forward-subagent-text", "--session-id"}
	last := -1
	for _, fl := range order {
		i := slices.Index(a, fl)
		if i <= last {
			t.Errorf("flag %s out of order in %q", fl, a)
		}
		last = i
	}

	// Run files: 0600, under <ConfigDir>/runs/<uuid>/, right content, removed after.
	runDir := filepath.Join(h.cfg.ConfigDir, "runs", SessionUUID(spec.SessionKey))
	wantFiles := map[string]string{"--mcp-config": string(spec.MCPConfig), "--settings": string(spec.Settings), "--append-system-prompt-file": "be careful"}
	for fl, content := range wantFiles {
		p, _ := flagValue(a, fl)
		if filepath.Dir(p) != runDir {
			t.Errorf("%s path %q not in %q", fl, p, runDir)
		}
		snap, ok := inv.Files[fl]
		if !ok {
			t.Errorf("%s file not visible to child", fl)
			continue
		}
		if snap.Mode != 0o600 || snap.Content != content {
			t.Errorf("%s: mode %o content %q", fl, snap.Mode, snap.Content)
		}
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("run dir not removed: %v", err)
	}

	// Env: built from scratch.
	env := map[string]string{}
	for _, kv := range inv.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	if _, ok := env["ARTEX_TEST_SECRET"]; ok {
		t.Errorf("parent secret leaked into child env")
	}
	if env["CLAUDE_CONFIG_DIR"] != h.cfg.ConfigDir {
		t.Errorf("CLAUDE_CONFIG_DIR = %q", env["CLAUDE_CONFIG_DIR"])
	}
	if env["ANTHROPIC_API_KEY"] != "sk-test" {
		t.Errorf("cfg.Env not applied")
	}
	if env["PATH"] != os.Getenv("PATH") {
		t.Errorf("PATH not passed through")
	}
	if inv.Cwd != spec.WorkDir {
		t.Errorf("cwd = %q, want %q", inv.Cwd, spec.WorkDir)
	}
}

func TestRunOmitsUnsetFlagsAndResumesExisting(t *testing.T) {
	h := newHarness(t, "success")
	spec := h.spec()
	id := SessionUUID(spec.SessionKey)
	proj := filepath.Join(h.cfg.ConfigDir, "projects", "-w")
	os.MkdirAll(proj, 0o700)
	os.WriteFile(filepath.Join(proj, id+".jsonl"), nil, 0o600)
	if _, err := Run(context.Background(), h.cfg, spec, nil); err != nil {
		t.Fatal(err)
	}
	a := h.invocations()[0].Args
	for _, fl := range []string{"--model", "--effort", "--max-budget-usd", "--settings", "--mcp-config",
		"--append-system-prompt-file", "--tools", "--disallowed-tools", "--agents", "--forward-subagent-text", "--session-id"} {
		if slices.Contains(a, fl) {
			t.Errorf("unexpected %s in %q", fl, a)
		}
	}
	if v, _ := flagValue(a, "--resume"); v != id {
		t.Errorf("want --resume %s: %q", id, a)
	}
}

// readPids waits for the hanging fake to report its own and its grandchild's pid.
func readPids(t *testing.T, path string) (leader, grandchild int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			f := strings.Fields(string(b))
			if len(f) == 2 {
				leader, _ = strconv.Atoi(f[0])
				grandchild, _ = strconv.Atoi(f[1])
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fake never wrote its pid file")
	return
}

// assertDead waits until pid is gone or a zombie.
func assertDead(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return
		}
		// State is the field after the parenthesised comm.
		if i := strings.LastIndexByte(string(b), ')'); i >= 0 && len(b) > i+2 && b[i+2] == 'Z' {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("pid %d still alive", pid)
}

func TestRunTimeoutKillsGroup(t *testing.T) {
	// The fake ignores SIGTERM, so this also covers the SIGKILL escalation.
	h := newHarness(t, "hang", "CC_IGNORE_TERM=1")
	spec := h.spec()
	spec.Timeout = 1500 * time.Millisecond
	spec.KillGrace = 200 * time.Millisecond
	var evs []Event
	start := time.Now()
	res, err := Run(context.Background(), h.cfg, spec, collect(&evs))
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if el := time.Since(start); el > 4*time.Second {
		t.Errorf("Run took %v", el)
	}
	if res == nil {
		t.Fatal("want partial result")
	}
	if len(evs) == 0 || evs[0].Text != "working" {
		t.Errorf("events before timeout lost: %+v", evs)
	}
	leader, gc := readPids(t, h.pid)
	assertDead(t, leader)
	assertDead(t, gc)
	if _, err := os.Stat(filepath.Join(h.cfg.ConfigDir, "runs", SessionUUID(spec.SessionKey))); !os.IsNotExist(err) {
		t.Errorf("run dir not removed after timeout")
	}
}

func TestRunCancelKillsGroup(t *testing.T) {
	h := newHarness(t, "hang")
	spec := h.spec()
	spec.KillGrace = 2 * time.Second // SIGTERM alone must suffice here
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type ret struct {
		res *Result
		err error
	}
	done := make(chan ret, 1)
	go func() {
		r, err := Run(ctx, h.cfg, spec, nil)
		done <- ret{r, err}
	}()
	leader, gc := readPids(t, h.pid)
	start := time.Now()
	cancel()
	select {
	case r := <-done:
		if !errors.Is(r.err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", r.err)
		}
		if el := time.Since(start); el > 1500*time.Millisecond {
			t.Errorf("cancel took %v; SIGTERM should have ended it", el)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	assertDead(t, leader)
	assertDead(t, gc)
}

// The CLI prints one assistant line per content block, each repeating the usage
// of the same API call: usage is emitted once per message id.
func TestDecoderUsageOncePerMessage(t *testing.T) {
	var evs []Event
	d := decoder{onEvent: collect(&evs), attempt: &attempt{}}
	u := `"usage":{"input_tokens":3,"output_tokens":5}`
	for _, line := range []string{
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"thinking","thinking":"a"}],` + u + `}}`,
		`{"type":"assistant","message":{"id":"msg_1","content":[{"type":"text","text":"b"}],` + u + `}}`,
		`{"type":"assistant","message":{"id":"msg_2","content":[{"type":"text","text":"c"}],` + u + `}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"d"}],` + u + `}}`,
	} {
		d.handle([]byte(line))
	}
	n := 0
	for _, e := range evs {
		if e.Kind == EventUsage {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("usage events = %d, want 3 (msg_1 once, msg_2, one without id)", n)
	}
}
