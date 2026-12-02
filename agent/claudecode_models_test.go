package agent

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent/claudecode"
	"github.com/Autumn-27/norma/llm"
)

func envValue(env []string, key string) (string, int) {
	val, n := "", 0
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			val, n = v, n+1
		}
	}
	return val, n
}

// Main-profile precedence for the Claude Code worker (docs/advisor-model.md §5.3).
func TestClaudeRunConfigMainPrecedence(t *testing.T) {
	base := claudecode.Config{Model: "env-model", Env: []string{"KEEP=1"}}
	anthropic := Config{Format: llm.FormatAnthropic, Model: "profile-model", APIKey: "sk-profile", BaseURL: "https://gw.example.com/anthropic"}

	cases := []struct {
		name      string
		envKey    string
		models    ClaudeCodeModels
		wantModel string
		wantKey   string
		wantBase  string
		wantHost  string
		wantErr   bool
	}{
		{name: "anthropic profile wins over env", envKey: "sk-env", models: ClaudeCodeModels{Main: anthropic, MainOK: true},
			wantModel: "profile-model", wantKey: "sk-profile", wantBase: "https://gw.example.com/anthropic", wantHost: "gw.example.com"},
		{name: "default base url is not passed", envKey: "sk-env",
			models:    ClaudeCodeModels{Main: Config{Format: llm.FormatAnthropic, Model: "m", APIKey: "k", BaseURL: "https://api.anthropic.com"}, MainOK: true},
			wantModel: "m", wantKey: "k"},
		{name: "non-anthropic profile falls back to env", envKey: "sk-env",
			models:    ClaudeCodeModels{Main: Config{Format: llm.FormatOpenAI, Model: "gpt", APIKey: "sk-oai"}, MainOK: true},
			wantModel: "env-model", wantKey: "sk-env"},
		{name: "anthropic profile without key falls back to env", envKey: "sk-env",
			models:    ClaudeCodeModels{Main: Config{Format: llm.FormatAnthropic, Model: "m"}, MainOK: true},
			wantModel: "env-model", wantKey: "sk-env"},
		{name: "unresolved main uses env", envKey: "sk-env", wantModel: "env-model", wantKey: "sk-env"},
		{name: "zero config is not anthropic", envKey: "sk-env", models: ClaudeCodeModels{MainOK: false, Main: Config{APIKey: "x"}},
			wantModel: "env-model", wantKey: "sk-env"},
		{name: "profile key without env key", models: ClaudeCodeModels{Main: anthropic, MainOK: true},
			wantModel: "profile-model", wantKey: "sk-profile", wantBase: "https://gw.example.com/anthropic", wantHost: "gw.example.com"},
		{name: "no key anywhere", models: ClaudeCodeModels{Main: Config{Format: llm.FormatOpenAI, APIKey: "sk-oai"}, MainOK: true}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := claudeRunConfig(base, tc.envKey, tc.models)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "ARTEX_CC_API_KEY") {
					t.Fatalf("err = %v, want a clear no-key error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.cfg.Model != tc.wantModel {
				t.Errorf("model = %q, want %q", got.cfg.Model, tc.wantModel)
			}
			if key, n := envValue(got.cfg.Env, "ANTHROPIC_API_KEY"); key != tc.wantKey || n != 1 {
				t.Errorf("ANTHROPIC_API_KEY = %q (x%d), want %q once", key, n, tc.wantKey)
			}
			if u, _ := envValue(got.cfg.Env, "ANTHROPIC_BASE_URL"); u != tc.wantBase {
				t.Errorf("ANTHROPIC_BASE_URL = %q, want %q", u, tc.wantBase)
			}
			if got.apiHost != tc.wantHost {
				t.Errorf("apiHost = %q, want %q", got.apiHost, tc.wantHost)
			}
			if !slices.Contains(got.cfg.Env, "KEEP=1") {
				t.Error("base env dropped")
			}
		})
	}
	if len(base.Env) != 1 {
		t.Fatalf("base config mutated: %v", base.Env)
	}
}

// advisorModel is set only for an Anthropic-format advisor profile.
func TestClaudeRunConfigAdvisor(t *testing.T) {
	base := claudecode.Config{Model: "claude-sonnet-5"}
	got, err := claudeRunConfig(base, "k", ClaudeCodeModels{})
	if err != nil || got.advisorModel != "" || got.advisorIgnored != "" {
		t.Fatalf("no advisor: %+v %v", got, err)
	}
	got, _ = claudeRunConfig(base, "k", ClaudeCodeModels{
		Advisor: Config{Format: llm.FormatAnthropic, Model: "claude-opus-5-5"}, AdvisorOK: true})
	if got.advisorModel != "claude-opus-5-5" || got.advisorIgnored != "" {
		t.Fatalf("anthropic advisor: %+v", got)
	}
	got, _ = claudeRunConfig(base, "k", ClaudeCodeModels{
		Advisor: Config{Format: llm.FormatOpenAI, Model: "gpt-5"}, AdvisorOK: true})
	if got.advisorModel != "" || !strings.Contains(got.advisorIgnored, "gpt-5") {
		t.Fatalf("openai advisor: %+v", got)
	}
}

// claudeModelUsage meters result.modelUsage when present, else result.usage
// under the configured model.
func TestClaudeModelUsage(t *testing.T) {
	res := &claudecode.Result{Usage: claudecode.Usage{InputTokens: 5}}
	got := claudeModelUsage(res, "claude-sonnet-5")
	if len(got) != 1 || got["claude-sonnet-5"].InputTokens != 5 {
		t.Fatalf("fallback = %+v", got)
	}
	res.ModelUsage = map[string]claudecode.ModelUsage{
		"claude-sonnet-5": {Usage: claudecode.Usage{InputTokens: 5}},
		"claude-opus-5-5": {Usage: claudecode.Usage{InputTokens: 129586, OutputTokens: 292}, CostUSD: 0.52},
	}
	got = claudeModelUsage(res, "claude-sonnet-5")
	if len(got) != 2 || got["claude-opus-5-5"].InputTokens != 129586 || got["claude-opus-5-5"].OutputTokens != 292 {
		t.Fatalf("per model = %+v", got)
	}
}

// The backend starts without an env key: the key can come from the worker's
// LLM profile per run.
func TestClaudeCodeFromEnvWithoutKey(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("ARTEX_WORKER_BACKEND", "claude-code")
	t.Setenv("ARTEX_CC_BIN", exe)
	t.Setenv("ARTEX_CC_CONFIG_DIR", t.TempDir())
	t.Setenv("ARTEX_CC_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	cc, reason := ClaudeCodeFromEnv(t.TempDir(), nil)
	if cc == nil {
		t.Fatalf("backend refused without an env key: %s", reason)
	}
	if cc.APIKey != "" {
		t.Fatalf("APIKey = %q, want empty", cc.APIKey)
	}

	t.Setenv("ANTHROPIC_API_KEY", "sk-env")
	cc, _ = ClaudeCodeFromEnv(t.TempDir(), nil)
	if cc == nil || cc.APIKey != "sk-env" {
		t.Fatalf("env key not picked up: %+v", cc)
	}
	if _, n := envValue(cc.Config.Env, "ANTHROPIC_API_KEY"); n != 0 {
		t.Fatal("the key must be set per run, not in the shared Config.Env")
	}

	t.Setenv("ARTEX_WORKER_BACKEND", "")
	if cc, reason := ClaudeCodeFromEnv(t.TempDir(), nil); cc != nil || reason != "" {
		t.Fatalf("backend not selected: got %+v %q", cc, reason)
	}
}
