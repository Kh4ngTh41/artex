package ccprovider

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Error is a failure reported by the CLI, already classified.
type Error struct {
	msg string
	// Quota is set for a subscription usage limit; the message is phrased so
	// agent.IsQuotaExhaustedMessage recognizes it and the pool fails over.
	Quota bool
	// Auth is set for a credential failure; the message carries "status 401"
	// so it is neither retried on the same profile nor treated as quota.
	Auth bool
}

func (e *Error) Error() string { return e.msg }

var (
	quotaMarkers = []string{
		"usage limit", "limit reached", "hit your limit", "out of extra usage",
		"credit balance is too low", "weekly limit", "session limit",
	}
	authMarkers = []string{
		"invalid api key", "authentication_error", "authentication failed", "oauth token",
		"not logged in", "/login", "invalid bearer", "token has expired", "token expired",
		"revoked", "unauthorized", "status 401", "error: 401", "401 {",
	}
	// "Claude AI usage limit reached|1754000000" (older CLIs).
	resetEpoch = regexp.MustCompile(`\|(\d{9,11})\b`)
	// "… resets 3pm (Europe/Paris)", "… resets at 14:00".
	resetText = regexp.MustCompile(`(?i)\bresets?\s+(?:at\s+)?([^.|\n]{1,48})`)
	// characters kept from the CLI's reset text.
	resetUnsafe = regexp.MustCompile(`[^A-Za-z0-9 :/().,+\-]`)
)

// ClassifyFailure turns the CLI's failure text (result line or stderr) into
// an *Error. Exported for the agent package's tests. The raw text is
// never placed in a quota error: CLI wording such as "rate limit" would make
// agent.IsQuotaExhaustedMessage reject it.
func ClassifyFailure(text string) error {
	low := strings.ToLower(text)
	for _, m := range quotaMarkers {
		if strings.Contains(low, m) {
			msg := "claude-code: Claude subscription quota exceeded (usage limit reached"
			if r := resetOf(text); r != "" {
				msg += "; resets " + r
			}
			return &Error{msg: msg + ")", Quota: true}
		}
	}
	for _, m := range authMarkers {
		if strings.Contains(low, m) {
			return &Error{msg: "claude-code: authentication failed (status 401): " + clip(text, 300), Auth: true}
		}
	}
	if strings.TrimSpace(text) == "" {
		text = "the CLI failed without a message"
	}
	return &Error{msg: "claude-code: " + clip(text, 2048)}
}

// withSource names the credential source in an auth error.
func withSource(err error, source string) error {
	var e *Error
	if errors.As(err, &e) && e.Auth && source != "" {
		return &Error{msg: strings.Replace(e.msg, "(status 401): ", "(status 401) using "+source+": ", 1), Auth: true}
	}
	return err
}

func resetOf(text string) string {
	if m := resetEpoch.FindStringSubmatch(text); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			return time.Unix(n, 0).UTC().Format(time.RFC3339)
		}
	}
	if m := resetText.FindStringSubmatch(text); m != nil {
		r := strings.TrimSpace(resetUnsafe.ReplaceAllString(m[1], ""))
		low := strings.ToLower(r)
		if r != "" && !strings.Contains(low, "rate") && !strings.Contains(low, "limit") && !strings.Contains(low, "request") && !strings.Contains(low, "token") {
			return r
		}
	}
	return ""
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
