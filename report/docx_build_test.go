package report

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

func sampleFindings() []DocxFinding {
	t0 := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	return []DocxFinding{
		{Finding: &db.DBFinding{ID: 11, Name: "Reflected XSS in search", VulnClass: "xss", Severity: "medium",
			Summary: "The q parameter is reflected unencoded.", Evidence: "GET /search?q=<script>alert(1)</script>\nalert fired",
			Status: "confirmed", VerificationStatus: "verified", PoELevel: 3, CreatedAt: t0.Add(time.Hour)}},
		{Finding: &db.DBFinding{ID: 12, Name: "SQL injection in login", VulnClass: "sqli", Severity: "critical",
			Summary: "username is concatenated into SQL.", Status: "pending", CreatedAt: t0,
			ConfidenceRationale: "Boolean responses differ consistently."},
			Steps: []ReproStep{
				{Role: "baseline", Method: "POST", URL: "https://app.example.com/login", Status: 401,
					Request: "POST /login HTTP/1.1\nHost: app.example.com\n\nusername=a", Response: "HTTP/1.1 401 Unauthorized"},
				{Role: "proof", Note: "auth bypass", Method: "POST", URL: "https://app.example.com/login", Status: 302,
					Request: "POST /login HTTP/1.1\n\nusername=a'--", Response: "HTTP/1.1 302 Found"},
			}},
		{Finding: &db.DBFinding{ID: 13, Name: "Noise", Severity: "high", Status: "false_positive", CreatedAt: t0}},
	}
}

func TestSelectReportableDropsTriagedOut(t *testing.T) {
	keep, dropped := SelectReportable(sampleFindings())
	if len(keep) != 2 || len(dropped) != 1 || dropped[0] != 13 {
		t.Fatalf("keep=%d dropped=%v", len(keep), dropped)
	}
}

func TestBuildDocAssemblesFindings(t *testing.T) {
	keep, _ := SelectReportable(sampleFindings())
	doc := BuildDoc(DocxInput{
		Locale: "en", Issuer: "Red Team", ClientName: "Acme", ProjectName: "Portal",
		People:      []db.ReportPerson{{Name: "Ann", Role: "Lead"}},
		GeneratedAt: time.Date(2026, 5, 6, 0, 0, 0, 0, time.UTC),
		Findings:    keep,
		Narratives: map[int64]Narrative{12: {
			Title: "HIGH: SQL Injection (login)", Description: []string{"SQL injection in the login form."},
			RiskAnalysis: []string{"Attackers log in as any user."}, Remediation: []string{"Use bound parameters."},
			CVSSVector: "AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", CVSSScore: 3.3, // the score is recomputed
		}},
	})
	if doc.Meta.ReportTitle != "Portal Penetration Test Report" || doc.Meta.Date != "May 6, 2026" || doc.Meta.CompanyName != "Red Team" {
		t.Fatalf("meta = %+v", doc.Meta)
	}
	if len(doc.Personnel) != 1 || doc.Personnel[0].Name != "Ann" {
		t.Fatalf("personnel = %+v", doc.Personnel)
	}
	if len(doc.SystemsDetail) != 2 {
		t.Fatalf("systems = %+v", doc.SystemsDetail)
	}
	// Critical first; it groups under the host of its first traffic step.
	sqli := doc.SystemsDetail[0].Vulns[0]
	if sqli.FindingID != 12 || sqli.SecNo != "3.1.1" || doc.SystemsDetail[0].Name != "3.1 app.example.com" {
		t.Fatalf("first vuln = %+v in %q", sqli, doc.SystemsDetail[0].Name)
	}
	if sqli.Title != "SQL Injection (login)" || sqli.Severity != "Critical" {
		t.Fatalf("title/severity = %q %q", sqli.Title, sqli.Severity)
	}
	if sqli.CVSSScore != 9.8 || sqli.CVSSVector != "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H" || sqli.CVSSMetrics["AV"] != "N" {
		t.Fatalf("cvss = %v %q %v", sqli.CVSSScore, sqli.CVSSVector, sqli.CVSSMetrics)
	}
	if len(sqli.Description) != 2 || !strings.Contains(sqli.Description[1], "Boolean") {
		t.Fatalf("description = %v", sqli.Description)
	}
	attrs := map[string]string{}
	for _, a := range sqli.Attributes {
		attrs[a.Key] = a.Value
	}
	if attrs["target"] != "https://app.example.com/login" || attrs["verification"] != "Not assessed" ||
		attrs["poe"] != "Not declared" || attrs["status"] != "Pending triage" || attrs["found"] != "2026-03-04" || attrs["cvss"] == "" {
		t.Fatalf("attributes = %v", attrs)
	}
	// Structured reproduction: steps header, then step/request/response per binding.
	var texts []string
	codes := 0
	for _, b := range sqli.TestProcess {
		if b.Type == "code" {
			codes++
		} else {
			texts = append(texts, b.Content)
		}
	}
	joined := strings.Join(texts, "|")
	if codes != 4 || !strings.Contains(joined, "Step 1 — baseline (normal behaviour)") || !strings.Contains(joined, "Step 2 — proof: auth bypass") {
		t.Fatalf("test process = %+v", sqli.TestProcess)
	}

	// The XSS finding has no narrative: its recorded text is used, its evidence
	// becomes the test process, and no CVSS is invented.
	xss := doc.SystemsDetail[1].Vulns[0]
	if xss.Title != "Reflected XSS in search" || xss.Description[0] != "The q parameter is reflected unencoded." || xss.CVSSVector != "" {
		t.Fatalf("xss = %+v", xss)
	}
	if len(xss.RiskAnalysis) != 0 || xss.Module != "—" || xss.TestProcess[0].Content != "Evidence recorded during testing:" {
		t.Fatalf("xss fallbacks = %+v", xss)
	}
	if doc.SystemsDetail[1].Name != "3.2 Target System" {
		t.Fatalf("default group = %q", doc.SystemsDetail[1].Name)
	}
	if len(doc.VulnList) != 2 || len(doc.Summary.RemediationItems) != 2 || doc.Summary.Systems[0].Crit != 1 {
		t.Fatalf("summary = %+v vulnlist=%+v", doc.Summary, doc.VulnList)
	}
	if !strings.Contains(doc.Summary.ServiceResult, "2 security issues") || !strings.Contains(doc.OverallConcl, "\"Critical\"") {
		t.Fatalf("prose = %q / %q", doc.Summary.ServiceResult, doc.OverallConcl)
	}

	// The JSON carries the keys the python builder reads.
	b, _ := json.Marshal(doc)
	for _, k := range []string{`"meta"`, `"systems_detail"`, `"test_process"`, `"attributes"`, `"vuln_list"`, `"remediation_items"`, `"methodology"`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("JSON lacks %s", k)
		}
	}
}

func TestBuildDocLocales(t *testing.T) {
	keep, _ := SelectReportable(sampleFindings())
	for _, tc := range []struct{ loc, sev, word string }{
		{"zh-CN", "严重", "渗透测试报告"},
		{"zh-TW", "嚴重", "滲透測試報告"},
		{"vi", "Nghiêm trọng", "Báo cáo kiểm thử xâm nhập"},
		{"de", "Critical", "Penetration Test Report"}, // unknown → English
	} {
		doc := BuildDoc(DocxInput{Locale: tc.loc, Findings: keep})
		if doc.SystemsDetail[0].Vulns[0].Severity != tc.sev || doc.Meta.ReportTitle != msg(tc.loc, "project.default")+" "+tc.word {
			t.Errorf("%s: severity %q title %q", tc.loc, doc.SystemsDetail[0].Vulns[0].Severity, doc.Meta.ReportTitle)
		}
		if len(doc.Methodology) != 8 || doc.Personnel[0].Name == "" {
			t.Errorf("%s: methodology/personnel missing", tc.loc)
		}
	}
	empty := BuildDoc(DocxInput{Locale: "en"})
	if !strings.Contains(empty.OverallConcl, "\"Secure\"") {
		t.Errorf("empty report conclusion = %q", empty.OverallConcl)
	}
}

func TestDocxMessagesHaveEveryLocale(t *testing.T) {
	for k, row := range docxMsgs {
		for i, s := range row {
			if strings.TrimSpace(s) == "" {
				t.Errorf("%s: locale %s is empty", k, DocxLocales[i])
			}
			if strings.Count(s, "%") != strings.Count(row[0], "%") {
				t.Errorf("%s: locale %s has different format verbs", k, DocxLocales[i])
			}
		}
	}
	for i, m := range docxMethodology {
		if len(m) != 8 {
			t.Errorf("methodology %s has %d phases", DocxLocales[i], len(m))
		}
	}
}

func TestValidCVSS(t *testing.T) {
	cases := []struct {
		ver, vec string
		ok       bool
		score    float64
	}{
		{"3.1", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", true, 9.8},
		{"3.1", "AV:N/AC:L/PR:N/UI:N/S:C/C:H/I:H/A:H", true, 10},
		{"3.1", "AV:N/AC:L/PR:L/UI:N/S:U/C:L/I:N/A:N", true, 4.3},
		{"3.1", "AV:N/AC:H/PR:N/UI:R/S:C/C:L/I:L/A:N", true, 4.7},
		{"3.1", "AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N", true, 0},
		{"3.1", "AV:X/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", false, 0},
		{"3.1", "rm -rf /", false, 0},
		{"4.0", "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N", true, 9.3},
		{"4.0", "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", false, 0},
	}
	for _, c := range cases {
		vec, score, _, ok := validCVSS(c.ver, c.vec, 9.3)
		if ok != c.ok || (ok && score != c.score) {
			t.Errorf("%s %q: ok=%v score=%v vec=%q", c.ver, c.vec, ok, score, vec)
		}
	}
}

func TestHTTPMessageText(t *testing.T) {
	head := "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\n\r\n"
	got := HTTPMessageText("en", head, []byte("hello world"), 11, 5)
	if !strings.HasPrefix(got, "HTTP/1.1 200 OK\nContent-Type: text/html\n\nhello") || !strings.Contains(got, "[6 more bytes not shown]") || strings.Contains(got, "\r") {
		t.Fatalf("truncated = %q", got)
	}
	if got := HTTPMessageText("en", head, []byte{0, 1, 2, 3, 0xff, 0xfe}, 6, 100); !strings.Contains(got, "[binary body, 6 bytes]") {
		t.Fatalf("binary = %q", got)
	}
	if got := HTTPMessageText("en", "GET / HTTP/1.1", nil, 0, 100); got != "GET / HTTP/1.1" {
		t.Fatalf("no body = %q", got)
	}
	if got := HTTPMessageText("zh-CN", "GET / HTTP/1.1", nil, 10, 100); !strings.Contains(got, "内容不可用") {
		t.Fatalf("unavailable = %q", got)
	}
	// A cut inside a multi-byte rune keeps the text valid.
	if got := HTTPMessageText("en", "H", []byte("aé"), 3, 2); strings.Contains(got, "\xc3") && !strings.Contains(got, "é") {
		t.Fatalf("split rune = %q", got)
	}
}

func TestRedactInternalPaths(t *testing.T) {
	got := redactInternalPaths("saved /srv/artex/data/workspace/poc.py and read /etc/passwd", "/srv/artex/data")
	if got != "saved poc.py and read /etc/passwd" {
		t.Fatalf("redact = %q", got)
	}
}
