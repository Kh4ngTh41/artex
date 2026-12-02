package agent

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// fakeAdvisor records the advisor requests and answers with a fixed text.
type fakeAdvisor struct {
	reqs []llm.CompletionRequest
	err  error
}

func (f *fakeAdvisor) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (f *fakeAdvisor) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return llm.Message{}, "", llm.Usage{}, f.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("check the login form first")}}, "end_turn", llm.Usage{}, nil
}

func advisorTranscript(t *testing.T, sid string) *transcript.Store {
	t.Helper()
	tx := transcript.NewStore(t.TempDir())
	w := tx.NewWriter(sid, "")
	w.RecordMessage(llm.UserText("Graph overview: host 10.0.0.5"), llm.Usage{})
	w.RecordMessage(llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
		{Type: llm.BlockThinking, Thinking: "secret reasoning"},
		llm.TextBlock("Scanning the host."),
		{Type: llm.BlockToolUse, ID: "tu1", Name: "Bash", Input: json.RawMessage(`{"command":"nmap 10.0.0.5"}`)},
	}}, llm.Usage{})
	w.RecordMessage(llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{
		llm.ToolResultText("tu1", "80/tcp open http\n"+strings.Repeat("x", 5000), false),
	}}, llm.Usage{})
	if err := w.Err(); err != nil {
		t.Fatal(err)
	}
	return tx
}

func callAdvisor(ctx context.Context, t *testing.T, tool actool.CoreTool, in string) actool.Result {
	t.Helper()
	res, err := tool.Call(ctx, json.RawMessage(in), &actool.ToolContext{})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	return res
}

func TestAdvisorToolRendersTranscriptAndCallsProvider(t *testing.T) {
	const sid = "exp1-worker-i3"
	prov := &fakeAdvisor{}
	tool := NewAdvisorTool(prov, 1234, advisorTranscript(t, sid))
	tool.SetBrief("You are the worker. Intent: map the web app on 10.0.0.5.")
	ctx := transcript.WithSessionID(context.Background(), sid)

	res := callAdvisor(ctx, t, tool, `{"question":"nmap or curl next?"}`)
	if res.IsError || res.Flatten() != "check the login form first" {
		t.Fatalf("result = %+v", res)
	}
	if len(prov.reqs) != 1 {
		t.Fatalf("provider calls = %d", len(prov.reqs))
	}
	req := prov.reqs[0]
	if req.MaxTokens != 1234 || len(req.System) != 1 || !strings.Contains(req.System[0], "400 words") {
		t.Fatalf("request = %+v", req)
	}
	in := req.Messages[0].Text()
	for _, want := range []string{
		"Intent: map the web app",
		"[user] Graph overview",
		"[assistant] Scanning the host.",
		`[assistant tool call] Bash {"command":"nmap 10.0.0.5"}`,
		"[tool result] 80/tcp open http",
		"more chars]", // the long tool result was clipped
		"nmap or curl next?",
	} {
		if !strings.Contains(in, want) {
			t.Errorf("advisor input lacks %q:\n%s", want, in)
		}
	}
	if strings.Contains(in, "secret reasoning") {
		t.Error("thinking blocks must not be forwarded")
	}
	if strings.Contains(in, strings.Repeat("x", 3000)) {
		t.Error("tool result not truncated")
	}
}

func TestAdvisorToolEnforcesMaxUses(t *testing.T) {
	t.Setenv(advisorMaxUsesEnv, "2")
	prov := &fakeAdvisor{}
	tool := NewAdvisorTool(prov, 0, nil)
	tool.SetBrief("brief")
	for i := 0; i < 2; i++ {
		if res := callAdvisor(context.Background(), t, tool, `{}`); res.IsError {
			t.Fatalf("call %d: %s", i, res.Flatten())
		}
	}
	res := callAdvisor(context.Background(), t, tool, `{}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "advisor budget for this run is used up") {
		t.Fatalf("third call = %+v, want budget exhausted", res)
	}
	if len(prov.reqs) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(prov.reqs))
	}
}

func TestAdvisorToolFailedCallDoesNotSpendBudget(t *testing.T) {
	t.Setenv(advisorMaxUsesEnv, "1")
	prov := &fakeAdvisor{err: errors.New("upstream 529")}
	tool := NewAdvisorTool(prov, 0, nil)
	tool.SetBrief("brief")
	if res := callAdvisor(context.Background(), t, tool, `{}`); !res.IsError || !strings.Contains(res.Flatten(), "upstream 529") {
		t.Fatalf("result = %+v, want the provider error", res)
	}
	prov.err = nil
	if res := callAdvisor(context.Background(), t, tool, `{}`); res.IsError {
		t.Fatalf("retry after a failed call: %s", res.Flatten())
	}
}

func TestAdvisorToolErrorsCleanly(t *testing.T) {
	// No advisor provider.
	res := callAdvisor(context.Background(), t, NewAdvisorTool(nil, 0, nil), `{"question":"q"}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "no advisor model") {
		t.Fatalf("nil provider: %+v", res)
	}
	// No transcript, no brief, no question: nothing to review, and it says why.
	prov := &fakeAdvisor{}
	res = callAdvisor(context.Background(), t, NewAdvisorTool(prov, 0, transcript.NewStore(t.TempDir())), `{}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "no session id") || len(prov.reqs) != 0 {
		t.Fatalf("nothing to review: %+v (calls %d)", res, len(prov.reqs))
	}
	// No transcript but a question: the call goes out and names the gap.
	res = callAdvisor(context.Background(), t, NewAdvisorTool(prov, 0, nil), `{"question":"is SQLi confirmed?"}`)
	if res.IsError || len(prov.reqs) != 1 || !strings.Contains(res.Flatten(), "did not see your conversation (transcript persistence is off)") {
		t.Fatalf("question only: %+v", res)
	}
	if in := prov.reqs[0].Messages[0].Text(); !strings.Contains(in, "unavailable: transcript persistence is off") || !strings.Contains(in, "is SQLi confirmed?") {
		t.Fatalf("advisor input:\n%s", in)
	}
}

// The conversation keeps its tail when it does not fit.
func TestRenderAdvisorInputKeepsTail(t *testing.T) {
	conv := "OLDEST " + strings.Repeat("a", advisorMaxChars) + " NEWEST"
	in := renderAdvisorInput("brief", conv, "", "")
	if len(in) > advisorMaxChars+200 || !strings.Contains(in, "NEWEST") || strings.Contains(in, "OLDEST") {
		t.Fatalf("len=%d newest=%v oldest=%v", len(in), strings.Contains(in, "NEWEST"), strings.Contains(in, "OLDEST"))
	}
	if !strings.Contains(in, "earlier conversation omitted") || !strings.Contains(in, "brief") {
		t.Fatal("missing omission marker or brief")
	}
}

// The tool exists only when the agent has an advisor bound.
func TestAdvisorToolForBinding(t *testing.T) {
	if advisorToolFor(nil, nil) != nil {
		t.Fatal("nil resolver built a tool")
	}
	none := func() (llm.Provider, Config, bool) { return nil, Config{}, false }
	if advisorToolFor(none, nil) != nil {
		t.Fatal("unbound advisor built a tool")
	}
	bound := func() (llm.Provider, Config, bool) { return &fakeAdvisor{}, Config{MaxTokens: 99}, true }
	tool := advisorToolFor(bound, nil)
	if tool == nil || tool.Name() != AdvisorToolName || tool.maxTokens != 99 {
		t.Fatalf("bound advisor: %+v", tool)
	}
	if !tool.IsReadOnly(nil) || tool.IsConcurrencySafe(nil) {
		t.Fatal("advisor must be read-only and not concurrency-safe")
	}
}

// The advisor is not a catalog tool: no tools-table row means ToolResolve passes
// it through, so the DB binding filter cannot drop it.
func TestAdvisorNotSeededIntoToolCatalog(t *testing.T) {
	for _, s := range BuiltinToolSeeds() {
		if s.Key == AdvisorToolName {
			t.Fatal("advisor must not be seeded into the tools table")
		}
	}
	keep := toolRAGKeep(nil)
	if !keep[AdvisorToolName] {
		t.Fatal("Tool RAG may hide the advisor")
	}
}
