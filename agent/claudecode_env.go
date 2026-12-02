package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/agent/claudecode"
	"github.com/Autumn-27/artex/mcpbridge"
)

// Claude Code worker backend settings (docs/claude-code-worker.md §3). They are
// read once at startup, before the server scrubs secrets from its environment.
const (
	defaultCCModel         = "claude-opus-5-5"
	defaultCCEffort        = "high"
	defaultCCBudgetUSD     = 5.0
	defaultCCHookTimeout   = 900
	defaultCCBridgeBaseURL = "http://127.0.0.1:8787"
)

// ClaudeCodeFromEnv builds the backend from ARTEX_WORKER_BACKEND / ARTEX_CC_*.
// It returns nil and a reason when the backend is not selected or cannot run;
// the caller logs the reason and keeps the norma worker. An API key is not
// required here: a run takes the key of the worker's Anthropic-format LLM
// profile when it has one, and fails with a clear error when neither source
// has a key (docs/advisor-model.md §5.3).
func ClaudeCodeFromEnv(workDir string, reg *mcpbridge.Registry) (*ClaudeCodeBackend, string) {
	if strings.TrimSpace(os.Getenv("ARTEX_WORKER_BACKEND")) != "claude-code" {
		return nil, ""
	}
	bin := envOr("ARTEX_CC_BIN", "claude")
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Sprintf("claude-code worker backend disabled: CLI %q not found", bin)
	}
	key := strings.TrimSpace(os.Getenv("ARTEX_CC_API_KEY"))
	if key == "" {
		key = strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, "claude-code worker backend disabled: cannot locate the artex binary for the hook relay: " + err.Error()
	}
	budget := defaultCCBudgetUSD
	if v, err := strconv.ParseFloat(strings.TrimSpace(os.Getenv("ARTEX_CC_MAX_BUDGET_USD")), 64); err == nil && v > 0 {
		budget = v
	}
	hookTimeout := defaultCCHookTimeout
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("ARTEX_CC_HOOK_TIMEOUT_SEC"))); err == nil && v > 0 {
		hookTimeout = v
	}
	configDir := envOr("ARTEX_CC_CONFIG_DIR", filepath.Join(workDir, "claude-code"))
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, "claude-code worker backend disabled: config dir: " + err.Error()
	}
	return &ClaudeCodeBackend{
		Config: claudecode.Config{
			Bin:          bin,
			Model:        envOr("ARTEX_CC_MODEL", defaultCCModel),
			Effort:       envOr("ARTEX_CC_EFFORT", defaultCCEffort),
			MaxBudgetUSD: budget,
			ConfigDir:    configDir,
		},
		APIKey:         key,
		Registry:       reg,
		BridgeURL:      strings.TrimRight(envOr("ARTEX_CC_BRIDGE_URL", defaultCCBridgeBaseURL), "/"),
		HookCmd:        []string{exe, "cc-hook"},
		HookTimeoutSec: hookTimeout,
		Subagents:      strings.TrimSpace(os.Getenv("ARTEX_CC_SUBAGENTS")) == "1",
	}, ""
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
