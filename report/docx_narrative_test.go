package report

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseNarrative(t *testing.T) {
	n, err := ParseNarrative("Sure!\n```json\n{\"title\":\"IDOR\",\"description\":\"one para\",\"risk_analysis\":[\"a\",\"\",\"b\"],\"remediation\":[\"fix\"],\"cvss_vector\":\"AV:N/AC:L/PR:L/UI:N/S:U/C:H/I:N/A:N\",\"cvss_score\":\"6.5\",\"cvss_metrics\":{\"AV\":\"X\"}}\n```")
	if err != nil {
		t.Fatal(err)
	}
	if n.Title != "IDOR" || len(n.Description) != 1 || len(n.RiskAnalysis) != 2 || n.CVSSScore != 6.5 || n.CVSSMetrics != nil {
		t.Fatalf("narrative = %+v", n)
	}
	if _, err := ParseNarrative("I cannot help"); err == nil {
		t.Fatal("prose accepted")
	}
	if _, err := ParseNarrative(`{"module":"x"}`); err == nil {
		t.Fatal("answer without title or description accepted")
	}
}

func TestNarrativePromptGrounding(t *testing.T) {
	f := sampleFindings()[1]
	f.Finding.Report = "Detailed: payload a'-- bypasses login"
	sys, user := NarrativePrompt(NarrativeOptions{Locale: "zh-TW", CVSSVersion: "4.0", Issuer: "Red Team"}, f)
	if !strings.Contains(sys, "Red Team") {
		t.Fatalf("system = %q", sys)
	}
	for _, want := range []string{"SQL injection in login", "critical", "payload a'-- bypasses login", "Step 2 [proof] POST https://app.example.com/login -> 302 (auth bypass)", "CVSS:4.0/", "Traditional Chinese", "do not write one"} {
		if !strings.Contains(user, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

func TestNarrateAllRecordsFailures(t *testing.T) {
	keep, _ := SelectReportable(sampleFindings())
	var calls atomic.Int32
	complete := func(_ context.Context, _, user string, maxTokens int) (string, error) {
		calls.Add(1)
		if maxTokens <= 0 {
			t.Error("no token budget")
		}
		if strings.Contains(user, "Reflected XSS") {
			return "", errors.New("upstream 529")
		}
		return `{"title":"SQLi","description":["d"]}`, nil
	}
	out, warns := NarrateAll(context.Background(), complete, NarrativeOptions{Locale: "en", Workers: 2}, keep)
	if calls.Load() != 2 || len(out) != 1 || out[12].Title != "SQLi" {
		t.Fatalf("calls=%d out=%+v", calls.Load(), out)
	}
	if len(warns) != 1 || warns[0].FindingID != 11 || !strings.Contains(warns[0].Message, "upstream 529") {
		t.Fatalf("warnings = %+v", warns)
	}
	if _, err := Narrate(context.Background(), nil, NarrativeOptions{}, keep[0]); err == nil {
		t.Fatal("nil completer accepted")
	}
}
