package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

// advisorTestServer opens the test database and two profiles: a main one and an
// Anthropic advisor. Builtin agent bindings touched by a test are restored by it.
func advisorTestServer(t *testing.T) (s *Server, mainID, advisorID int64) {
	t.Helper()
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	t.Cleanup(func() { m.Close() })
	stamp := time.Now().UnixNano()
	mainID, err = m.pg.SaveProfile(&db.LLMProfile{
		Name: fmt.Sprintf("advisor-main-%d", stamp), Format: "anthropic", Model: "claude-sonnet-5", APIKey: "sk-main",
		BaseURL: "https://gw.example.com/anthropic",
	})
	if err != nil {
		t.Fatal(err)
	}
	advisorID, err = m.pg.SaveProfile(&db.LLMProfile{
		Name: fmt.Sprintf("advisor-adv-%d", stamp), Format: "anthropic", Model: "claude-opus-5-5", APIKey: "sk-adv",
	})
	if err != nil {
		_ = m.pg.DeleteProfile(mainID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = m.pg.DeleteProfile(mainID)
		_ = m.pg.DeleteProfile(advisorID)
	})
	return &Server{m: m, provByProfile: map[int64]*provEntry{}}, mainID, advisorID
}

// restoreAgentBindings puts a builtin agent's main and advisor bindings back.
func restoreAgentBindings(t *testing.T, pg *db.DB, key string) {
	t.Helper()
	a, err := pg.GetAgentByKey(key)
	if err != nil || a == nil {
		t.Fatalf("agent %s: %v", key, err)
	}
	t.Cleanup(func() {
		_ = pg.SetAgentLLMProfile(key, a.LLMProfileID)
		_ = pg.SetAgentAdvisorProfile(key, a.AdvisorLLMProfileID)
	})
}

func putAgentConfig(s *Server, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, "/api/agents/"+key+"/config", bytes.NewBufferString(body))
	req.SetPathValue("key", key)
	rec := httptest.NewRecorder()
	s.pgSaveAgentConfig(rec, req)
	return rec
}

func TestAgentConfigAdvisorTriState(t *testing.T) {
	s, mainID, advisorID := advisorTestServer(t)
	pg := s.m.pg
	ag, err := pg.CreateAgent(fmt.Sprintf("advisor_cfg_%d", time.Now().UnixNano()), "advisor cfg", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteAgent(ag.Key) })
	state := func() *db.Agent {
		t.Helper()
		a, err := pg.GetAgentByKey(ag.Key)
		if err != nil || a == nil {
			t.Fatalf("reload agent: %v", err)
		}
		return a
	}

	// number = bind; the main binding is untouched.
	if rec := putAgentConfig(s, ag.Key, fmt.Sprintf(`{"advisor_llm_profile_id":%d}`, advisorID)); rec.Code != 200 {
		t.Fatalf("bind: %d %s", rec.Code, rec.Body)
	}
	if a := state(); a.AdvisorLLMProfileID == nil || *a.AdvisorLLMProfileID != advisorID || a.LLMProfileID != nil {
		t.Fatalf("after bind: advisor=%v main=%v", a.AdvisorLLMProfileID, a.LLMProfileID)
	}
	// omitted = unchanged.
	if rec := putAgentConfig(s, ag.Key, `{"max_turns":7}`); rec.Code != 200 {
		t.Fatalf("other field: %d %s", rec.Code, rec.Body)
	}
	if a := state(); a.AdvisorLLMProfileID == nil || *a.AdvisorLLMProfileID != advisorID {
		t.Fatalf("omitted field changed the advisor: %v", a.AdvisorLLMProfileID)
	}
	// invalid id = 400, and the valid main id in the same patch is not applied.
	bad := advisorID + 1_000_000
	rec := putAgentConfig(s, ag.Key, fmt.Sprintf(`{"llm_profile_id":%d,"advisor_llm_profile_id":%d}`, mainID, bad))
	if rec.Code != 400 {
		t.Fatalf("invalid advisor: %d %s", rec.Code, rec.Body)
	}
	if a := state(); a.LLMProfileID != nil || *a.AdvisorLLMProfileID != advisorID {
		t.Fatalf("rejected patch was partly applied: main=%v advisor=%v", a.LLMProfileID, a.AdvisorLLMProfileID)
	}
	if rec := putAgentConfig(s, ag.Key, `{"advisor_llm_profile_id":"x"}`); rec.Code != 400 {
		t.Fatalf("malformed advisor: %d %s", rec.Code, rec.Body)
	}
	// null = no advisor.
	if rec := putAgentConfig(s, ag.Key, `{"advisor_llm_profile_id":null}`); rec.Code != 200 {
		t.Fatalf("unbind: %d %s", rec.Code, rec.Body)
	}
	a := state()
	if a.AdvisorLLMProfileID != nil {
		t.Fatalf("advisor not cleared: %v", *a.AdvisorLLMProfileID)
	}
	// The DTO always carries the field, null when unset.
	raw, _ := json.Marshal(agentDTO(a))
	if !bytes.Contains(raw, []byte(`"advisor_llm_profile_id":null`)) {
		t.Fatalf("DTO lacks advisor_llm_profile_id null: %s", raw)
	}
}

func TestAdvisorForAndTaskResolution(t *testing.T) {
	s, _, advisorID := advisorTestServer(t)
	pg := s.m.pg
	for _, key := range []string{"worker", "planner"} {
		restoreAgentBindings(t, pg, key)
		if err := pg.SetAgentAdvisorProfile(key, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, ok := s.advisorFor("worker"); ok {
		t.Fatal("advisorFor without a binding")
	}
	if err := pg.SetAgentAdvisorProfile("worker", &advisorID); err != nil {
		t.Fatal(err)
	}
	prov, cfg, ok := s.advisorFor("worker")
	if !ok || prov == nil || cfg.Model != "claude-opus-5-5" || cfg.Format != llm.FormatAnthropic {
		t.Fatalf("advisorFor(worker) = %v %+v %v", prov, cfg, ok)
	}
	if _, _, ok := s.advisorFor("planner"); ok {
		t.Fatal("advisor leaked to an unbound role")
	}

	task, err := s.m.CreateTask("advisor resolution", "report the advisor", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	req := httptest.NewRequest(http.MethodGet, "/api/tasks/"+task.ID+"/llm/resolution", nil)
	req.SetPathValue("id", task.ID)
	rec := httptest.NewRecorder()
	s.taskLLMResolutionHandler(rec, req)
	if rec.Code != 200 {
		t.Fatalf("resolution: %d %s", rec.Code, rec.Body)
	}
	var roles map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &roles); err != nil {
		t.Fatal(err)
	}
	var worker struct {
		Advisor *taskAdvisorResolution `json:"advisor"`
	}
	_ = json.Unmarshal(roles["worker"], &worker)
	if worker.Advisor == nil || worker.Advisor.ProfileID != advisorID || worker.Advisor.Model != "claude-opus-5-5" || worker.Advisor.Name == "" {
		t.Fatalf("worker advisor = %+v (%s)", worker.Advisor, roles["worker"])
	}
	if !bytes.Contains(roles["planner"], []byte(`"advisor":null`)) {
		t.Fatalf("planner advisor should be null: %s", roles["planner"])
	}
}

// The Claude Code backend gets the worker's bound main profile and its advisor.
func TestClaudeCodeModelsFollowWorkerBindings(t *testing.T) {
	s, mainID, advisorID := advisorTestServer(t)
	pg := s.m.pg
	restoreAgentBindings(t, pg, "worker")
	if err := pg.SetAgentLLMProfile("worker", &mainID); err != nil {
		t.Fatal(err)
	}
	if err := pg.SetAgentAdvisorProfile("worker", &advisorID); err != nil {
		t.Fatal(err)
	}
	task, err := s.m.CreateTask("cc models", "resolve claude code models", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.m.DeleteTask(task.ID, DeleteTaskOptions{}) })
	taskID, _ := strconv.ParseInt(task.ID, 10, 64)
	got := s.claudeCodeModels(context.Background(), taskID)
	if !got.MainOK || got.Main.Format != llm.FormatAnthropic || got.Main.Model != "claude-sonnet-5" ||
		got.Main.APIKey != "sk-main" || got.Main.BaseURL != "https://gw.example.com/anthropic" {
		t.Fatalf("main = %+v ok=%v", got.Main, got.MainOK)
	}
	if !got.AdvisorOK || got.Advisor.Model != "claude-opus-5-5" {
		t.Fatalf("advisor = %+v ok=%v", got.Advisor, got.AdvisorOK)
	}
}

// The DB tools table must not drop the advisor: it has no row, so ToolResolve
// passes it through for every task role.
func TestAdvisorToolSurvivesToolResolve(t *testing.T) {
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v) - skipping", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) - skipping", err)
	}
	defer pg.Close()
	wireTools(pg, nil)
	t.Cleanup(func() { agent.SetToolResolve(nil) })
	t.Setenv("AGENT_CORE_DISABLE_INTERACTIVE_SHELL", "1")

	adv := agent.NewAdvisorTool(nil, 0, nil)
	for _, key := range []string{"planner", "worker", "mainagent"} {
		out := agent.ToolResolve()(context.Background(), key, []actool.CoreTool{adv})
		if _, ok := names(out)[agent.AdvisorToolName]; !ok {
			t.Errorf("%s: advisor dropped by ToolResolve", key)
		}
	}
}
