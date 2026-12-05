//go:build unix

package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/agent/ccprovider"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/mcpbridge"
)

// fakeClaudeScript answers one plain turn with "OK <credential kind>", in the
// stream-json shape of CLI 2.1.334 with --include-partial-messages.
const fakeClaudeScript = `#!/bin/sh
cat >/dev/null
cred=none
[ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] && cred=oauth
[ -n "$ANTHROPIC_API_KEY" ] && cred=apikey
[ -n "$ANTHROPIC_API_KEY" ] && [ -n "$CLAUDE_CODE_OAUTH_TOKEN" ] && cred=both
echo '{"type":"system","subtype":"init"}'
echo '{"type":"stream_event","event":{"type":"message_start","message":{"id":"m1","usage":{"input_tokens":3,"output_tokens":1}}}}'
echo '{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}}'
printf '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"OK %s"}}}\n' "$cred"
echo '{"type":"stream_event","event":{"type":"content_block_stop","index":0}}'
echo '{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}}'
echo '{"type":"stream_event","event":{"type":"message_stop"}}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"OK"}'
`

// useFakeClaude installs a ccprovider Manager that runs the fake script, with
// envToken as the server's CLAUDE_CODE_OAUTH_TOKEN.
func useFakeClaude(t *testing.T, envToken string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(fakeClaudeScript), 0o700); err != nil {
		t.Fatal(err)
	}
	m := ccprovider.NewManager(ccprovider.Options{Bin: bin, ConfigDir: filepath.Join(dir, "cfg"), Registry: mcpbridge.NewRegistry(), EnvToken: envToken})
	prev := ccprovider.Default()
	ccprovider.SetDefault(m)
	t.Cleanup(func() {
		ccprovider.SetDefault(prev)
		m.Close()
	})
}

func TestClaudeCodeConnectionTestKeyless(t *testing.T) {
	useFakeClaude(t, "")
	s := &Server{}
	// No credential anywhere: a clear error, no URL guard involved even with
	// a base URL that the guard would refuse.
	resp := postJSON(t, s.testLLM, "/api/llm/test", map[string]any{"provider": "claude-code", "model": "sonnet", "base_url": "http://127.0.0.1:1", "api_key": ""})
	if resp["ok"] != false || !strings.Contains(resp["error"].(string), "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatalf("no credential: %v", resp)
	}
	for key, want := range map[string]string{"sk-ant-oat01-form": "OK oauth", "sk-ant-api03-form": "OK apikey"} {
		resp = postJSON(t, s.testLLM, "/api/llm/test", map[string]any{"provider": "claude-code", "model": "sonnet", "api_key": key})
		if resp["ok"] != true || resp["reply"] != want {
			t.Fatalf("key %s: %v", key, resp)
		}
	}
	// The active claude-code config's token is used when the form has none.
	s.llmCfg = agent.ConfigFrom("claude-code", "sonnet", "", "sk-ant-oat01-global", "")
	resp = postJSON(t, s.testLLM, "/api/llm/test", map[string]any{"provider": "claude-code", "model": "sonnet"})
	if resp["ok"] != true || resp["reply"] != "OK oauth" {
		t.Fatalf("global token: %v", resp)
	}

	models := postJSON(t, s.pgListModels, "/api/llm/models", map[string]any{"provider": "claude-code"})
	if models["ok"] != true || len(models["models"].([]any)) == 0 {
		t.Fatalf("models: %v", models)
	}
}

func TestClaudeCodeConnectionTestServerToken(t *testing.T) {
	useFakeClaude(t, "sk-ant-oat01-server")
	s := &Server{}
	resp := postJSON(t, s.testLLM, "/api/llm/test", map[string]any{"provider": "claude-code", "model": "sonnet"})
	if resp["ok"] != true || resp["reply"] != "OK oauth" {
		t.Fatalf("server token: %v", resp)
	}
}

func TestClaudeCodeProfileSaveResolutionAndPool(t *testing.T) {
	skipWithoutDSN(t)
	useFakeClaude(t, "sk-ant-oat01-server")
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	if m.pg == nil {
		db.SkipNoPG(t)
	}
	s := New(t.Context(), m, t.TempDir(), t.TempDir(), t.TempDir())
	// New installed its own Manager (the real CLI); use the fake again.
	useFakeClaude(t, "sk-ant-oat01-server")

	save := func(body map[string]any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		s.pgSaveProfile(rec, httptest.NewRequest(http.MethodPost, "/api/llm/profiles", bytes.NewReader(b)))
		return rec
	}
	rec := save(map[string]any{"name": "t-claude-code", "format": "claude-code", "model": "sonnet", "base_url": "https://ignored.example", "proxy": "http://proxy:3128", "max_tokens": 4096, "api_key": ""})
	if rec.Code != 200 {
		t.Fatalf("keyless save: HTTP %d %s", rec.Code, rec.Body)
	}
	var saved struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &saved)
	var p *db.LLMProfile
	list, err := m.pg.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range list {
		if x.Name == "t-claude-code" {
			p, _ = m.pg.ProfileByID(x.ID)
		}
	}
	if p == nil {
		t.Fatal("profile not saved")
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, p.ID) })
	if p.Format != "claude-code" || p.BaseURL != "" || p.Proxy != "" || p.MaxTokens != 0 || p.APIKey != "" {
		t.Fatalf("stored profile = %+v", p)
	}
	res := s.resolutionFromProfile(p, "agent")
	if !res.Available || res.Reason != "" {
		t.Fatalf("resolution = %+v", res)
	}
	pool, err := m.pg.PoolProfiles()
	if err != nil {
		t.Fatal(err)
	}
	inPool := false
	for _, x := range pool {
		inPool = inPool || x.ID == p.ID
	}
	if !inPool {
		t.Fatal("keyless claude-code profile left out of the failover pool")
	}
	// Stored profile test: no form key, the server token.
	resp := postJSON(t, s.testLLM, "/api/llm/test", map[string]any{"profile_id": p.ID})
	if resp["ok"] != true || resp["reply"] != "OK oauth" {
		t.Fatalf("stored profile test: %v", resp)
	}

	// An Anthropic profile with a key switched to claude-code with a blank
	// key: the key does not follow the format change.
	id, err := m.pg.SaveProfile(&db.LLMProfile{Name: "t-claude-code-switch", Format: "anthropic", Model: "m", APIKey: "sk-ant-api03-old", Streaming: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })
	rec = save(map[string]any{"id": id, "name": "t-claude-code-switch", "format": "claude-code", "model": "sonnet", "api_key": ""})
	if rec.Code != 200 {
		t.Fatalf("switch save: HTTP %d %s", rec.Code, rec.Body)
	}
	sw, _ := m.pg.ProfileByID(id)
	if sw == nil || sw.Format != "claude-code" || sw.APIKey != "" {
		t.Fatalf("switched profile = %+v", sw)
	}
	// A setup-token saved with the profile is used by its connection test.
	rec = save(map[string]any{"id": id, "name": "t-claude-code-switch", "format": "claude-code", "model": "sonnet", "api_key": "sk-ant-api03-new"})
	if rec.Code != 200 {
		t.Fatalf("key save: HTTP %d %s", rec.Code, rec.Body)
	}
	resp = postJSON(t, s.testLLM, "/api/llm/test", map[string]any{"profile_id": id})
	if resp["ok"] != true || resp["reply"] != "OK apikey" {
		t.Fatalf("stored key test: %v", resp)
	}
}
