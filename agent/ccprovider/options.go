// Package ccprovider implements the claude-code LLM profile format
// (docs/claude-code-provider.md): an llm.Provider that uses the official
// `claude` CLI, run headless, as the model behind ARTEX's own agent loop.
//
// norma stays in charge of the loop. The CLI receives the system prompt, the
// conversation and the tool schemas, and returns text and tool calls. Its
// built-in tools are off; ARTEX's tools reach it over MCP through mcpbridge's
// held mode, where a tools/call is not executed but parked until norma, which
// runs the tool itself, sends the tool_result in its next request.
package ccprovider

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/mcpbridge"
)

// Defaults (docs/claude-code-provider.md §3.4).
const (
	DefaultHoldTimeout = 1800 * time.Second
	DefaultMaxProcs    = 8
	defaultBridgeURL   = "http://127.0.0.1:8787"
	defaultKillGrace   = 5 * time.Second
	defaultExitWait    = 60 * time.Second
	// mcpToolTimeoutMS lets a held tools/call stay open for 30 minutes (a 330 s
	// hold was verified with this value on CLI 2.1.334).
	mcpToolTimeoutMS = "1800000"
	// toolPrefix is how the CLI names the bridge's tools.
	toolPrefix = "mcp__" + mcpbridge.ServerName + "__"
	// oauthTokenPrefix marks a token from `claude setup-token`.
	oauthTokenPrefix = "sk-ant-oat"
)

// Options configure a Manager. Read them once at startup, before the server
// scrubs secrets from its environment (CLAUDE_CODE_OAUTH_TOKEN).
type Options struct {
	Bin       string              // CLI path; "" = "claude" on PATH
	ConfigDir string              // CLAUDE_CONFIG_DIR of every child (0700)
	BridgeURL string              // loopback base URL of this server for MCP
	Registry  *mcpbridge.Registry // where held bindings are registered
	// EnvToken is CLAUDE_CODE_OAUTH_TOKEN as captured at startup; used when a
	// profile has no api_key.
	EnvToken string
	// UseCLILogin (ARTEX_CCP_USE_CLI_LOGIN=1) lets a profile without a key run
	// on the login of the claude CLI for the server's user (~/.claude):
	// the child keeps the default config dir and gets no credential variable.
	// Meant for a host run (scripts/run-local.sh); it wins over EnvToken.
	UseCLILogin bool
	HoldTimeout time.Duration // idle limit for parked tool calls; 0 = default
	MaxProcs    int           // live CLI processes; 0 = default
	ExtraEnv    []string      // appended to the child env (tests)
	KillGrace   time.Duration // SIGTERM -> SIGKILL; 0 = 5s
	// ExitWait bounds how long a finished process may take to exit before the
	// next turn of its session kills it. 0 = 60s.
	ExitWait time.Duration
}

// OptionsFromEnv reads ARTEX_CC_BIN, ARTEX_CC_BRIDGE_URL, ARTEX_CCP_HOLD_SEC,
// ARTEX_CCP_MAX_PROCS, ARTEX_CCP_USE_CLI_LOGIN and CLAUDE_CODE_OAUTH_TOKEN. The config dir is
// <dataDir>/claude-code-provider.
func OptionsFromEnv(dataDir string, reg *mcpbridge.Registry) Options {
	o := Options{
		Bin:         envOr("ARTEX_CC_BIN", "claude"),
		ConfigDir:   filepath.Join(dataDir, "claude-code-provider"),
		BridgeURL:   strings.TrimRight(envOr("ARTEX_CC_BRIDGE_URL", defaultBridgeURL), "/"),
		Registry:    reg,
		EnvToken:    strings.TrimSpace(os.Getenv("CLAUDE_CODE_OAUTH_TOKEN")),
		UseCLILogin: strings.TrimSpace(os.Getenv("ARTEX_CCP_USE_CLI_LOGIN")) == "1",
	}
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("ARTEX_CCP_HOLD_SEC"))); err == nil && v > 0 {
		o.HoldTimeout = time.Duration(v) * time.Second
	}
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("ARTEX_CCP_MAX_PROCS"))); err == nil && v > 0 {
		o.MaxProcs = v
	}
	return o
}

func (o *Options) normalize() {
	if o.Bin == "" {
		o.Bin = "claude"
	}
	if o.BridgeURL == "" {
		o.BridgeURL = defaultBridgeURL
	}
	if o.HoldTimeout <= 0 {
		o.HoldTimeout = DefaultHoldTimeout
	}
	if o.MaxProcs <= 0 {
		o.MaxProcs = DefaultMaxProcs
	}
	if o.KillGrace <= 0 {
		o.KillGrace = defaultKillGrace
	}
	if o.ExitWait <= 0 {
		o.ExitWait = defaultExitWait
	}
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// Profile is what one claude-code LLM profile contributes.
type Profile struct {
	Name   string // for logs
	Model  string // --model; "" leaves the CLI default
	Effort string // --effort; "" omits it
	APIKey string // optional: setup-token (sk-ant-oat…) or an Anthropic API key
}

// credential is the one auth variable a child gets.
type credential struct {
	name, value string // name "" = the CLI's own login: no variable, default config dir
	source      string // human-readable, for error messages
}

// errNoCredential is returned when neither the profile nor the server
// environment has a credential. "status 401" keeps it out of same-provider
// retries and marks the profile as hard-failing in the pool.
var errNoCredential = errors.New("claude-code: no credential (status 401): paste a token from `claude setup-token` or an Anthropic API key into the profile, set CLAUDE_CODE_OAUTH_TOKEN in the server environment, or set ARTEX_CCP_USE_CLI_LOGIN=1 to use the claude CLI login of the server's user")

// selectCredential picks the child's credential (docs/claude-code-provider.md
// §3.1): a setup-token in the profile → CLAUDE_CODE_OAUTH_TOKEN; any other
// profile key → ANTHROPIC_API_KEY; none → the claude CLI login when useLogin,
// else the server's startup CLAUDE_CODE_OAUTH_TOKEN. Never both variables.
func selectCredential(apiKey, envToken string, useLogin bool) (credential, error) {
	apiKey = strings.TrimSpace(apiKey)
	switch {
	case strings.HasPrefix(apiKey, oauthTokenPrefix):
		return credential{"CLAUDE_CODE_OAUTH_TOKEN", apiKey, "the profile's Claude Code token"}, nil
	case apiKey != "":
		return credential{"ANTHROPIC_API_KEY", apiKey, "the profile's Anthropic API key"}, nil
	case useLogin:
		return credential{source: "the claude CLI login of the server's user (~/.claude)"}, nil
	case strings.TrimSpace(envToken) != "":
		return credential{"CLAUDE_CODE_OAUTH_TOKEN", strings.TrimSpace(envToken), "CLAUDE_CODE_OAUTH_TOKEN from the server environment"}, nil
	}
	return credential{}, errNoCredential
}
