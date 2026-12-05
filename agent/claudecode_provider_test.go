package agent

import (
	"testing"

	"github.com/Autumn-27/artex/agent/ccprovider"
)

func TestClaudeCodeFormatConfig(t *testing.T) {
	c := ConfigFrom("claude-code", "", "https://ignored.example", "", "http://proxy:3128")
	if c.Format != FormatClaudeCode || c.Provider() != "claude-code" {
		t.Fatalf("format = %q / %q", c.Format, c.Provider())
	}
	if c.BaseURL != "" || c.Proxy != "" {
		t.Fatalf("base URL / proxy kept: %q %q", c.BaseURL, c.Proxy)
	}
	if c.Model != defaultClaudeCodeModel {
		t.Fatalf("model = %q", c.Model)
	}
	if c.NeedsAPIKey() {
		t.Fatal("claude-code must not require an API key")
	}
	prov, err := c.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := prov.(*ccprovider.Provider); !ok {
		t.Fatalf("provider = %T", prov)
	}

	t.Setenv("ARTEX_LLM_PROVIDER", "claude-code")
	t.Setenv("ARTEX_LLM_MODEL", "claude-opus-5-5")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	env, ok := FromEnv()
	if !ok || env.Format != FormatClaudeCode || env.Model != "claude-opus-5-5" || env.APIKey != "" {
		t.Fatalf("FromEnv = %+v, %v", env, ok)
	}
}

// The provider's errors must steer the task router: a subscription usage
// limit fails over like an exhausted quota, an auth failure does not.
func TestClaudeCodeErrorsAndQuotaClassifier(t *testing.T) {
	for _, text := range []string{
		"Claude AI usage limit reached|1754000000",
		"5-hour limit reached ∙ resets 3pm (Europe/Paris)",
		"You've hit your limit · resets 11pm. Rate limit details: weekly",
		"Credit balance is too low",
	} {
		if msg := ccprovider.ClassifyFailure(text).Error(); !IsQuotaExhaustedMessage(msg) {
			t.Errorf("%q → %q not recognized as quota", text, msg)
		}
	}
	for _, text := range []string{
		"Invalid API key · Please run /login",
		`API Error: 401 {"error":{"type":"authentication_error","message":"OAuth token has expired"}}`,
		"API Error: 429 rate_limit_error: too many requests",
		"API Error: 529 Overloaded",
	} {
		if msg := ccprovider.ClassifyFailure(text).Error(); IsQuotaExhaustedMessage(msg) {
			t.Errorf("%q → %q wrongly recognized as quota", text, msg)
		}
	}
}
