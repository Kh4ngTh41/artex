// Ported from AntiFox (AGPL-3.0), report/build.go
package report

// Assembles the Doc that pybuilder/report_builder.py renders, from ARTEX's own
// finding data: the findings row (name, class, severity, summary, evidence,
// verification state, proof level, triage status), the bound traffic evidence in
// reproduction order, and the optional AI narrative. Everything here is
// deterministic: the reproduction is built from recorded data only, the
// severity is the finding's own, and an AI CVSS vector is validated (and its
// 3.1 score recomputed) before it is shown.

import (
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
)

// ReproStep is one recorded traffic exchange bound to a finding, in binding
// order. Request and Response are display text (head plus a body excerpt, see
// HTTPMessageText).
type ReproStep struct {
	Role     string
	Note     string
	Method   string
	URL      string
	Status   int
	Request  string
	Response string
}

// DocxFinding is one selected finding with its reproduction.
type DocxFinding struct {
	Finding *db.DBFinding
	Steps   []ReproStep
}

// Narrative is the AI-written prose for one finding. Every field is optional;
// an empty narrative renders the finding's recorded text.
type Narrative struct {
	Title        string            `json:"title"`
	Target       string            `json:"target"`
	Description  []string          `json:"description"`
	Module       string            `json:"module"`
	RiskAnalysis []string          `json:"risk_analysis"`
	Remediation  []string          `json:"remediation"`
	CVSSScore    float64           `json:"cvss_score"`
	CVSSVector   string            `json:"cvss_vector"`
	CVSSMetrics  map[string]string `json:"cvss_metrics,omitempty"`
}

// DocxInput is everything BuildDoc needs.
type DocxInput struct {
	Locale      string
	Title       string
	Version     string
	Issuer      string
	ClientName  string
	ProjectName string
	CVSSVersion string
	People      []db.ReportPerson
	GeneratedAt time.Time
	DataDir     string // platform data dir, redacted from client-facing text
	Findings    []DocxFinding
	Narratives  map[int64]Narrative // keyed by findings.id
}

// SelectReportable drops findings whose triage status says they are not a
// vulnerability of the task (false positive, duplicate, ignored) — the same rule
// the Markdown report applies — and returns the ids it dropped.
func SelectReportable(fs []DocxFinding) (keep []DocxFinding, dropped []int64) {
	for _, f := range fs {
		if f.Finding == nil {
			continue
		}
		if db.FindingStatusInvalidatesGoal(f.Finding.Status) {
			dropped = append(dropped, f.Finding.ID)
			continue
		}
		keep = append(keep, f)
	}
	return keep, dropped
}

// BuildDoc assembles the report document.
func BuildDoc(in DocxInput) *Doc {
	loc := NormLocale(in.Locale)
	if in.GeneratedAt.IsZero() {
		in.GeneratedAt = time.Now()
	}
	issuer := nz(strings.TrimSpace(in.Issuer), msg(loc, "issuer.default"))
	client := nz(strings.TrimSpace(in.ClientName), msg(loc, "client.default"))
	project := nz(strings.TrimSpace(in.ProjectName), msg(loc, "project.default"))
	cvss := in.CVSSVersion
	if cvss != "4.0" {
		cvss = "3.1"
	}

	doc := &Doc{
		Meta: DocMeta{
			CompanyName: issuer,
			ClientName:  client,
			ProjectName: project,
			ReportTitle: nz(strings.TrimSpace(in.Title), defaultReportTitle(loc, project)),
			Version:     nz(strings.TrimSpace(in.Version), "V1.0"),
			Date:        localizedDate(loc, in.GeneratedAt),
			Locale:      loc,
			CVSSVersion: cvss,
		},
		Personnel:        personnelRows(loc, in.People),
		MethodologyIntro: msg(loc, "method.intro"),
		Methodology:      methodology(loc),
	}

	items := append([]DocxFinding(nil), in.Findings...)
	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := severityRank(items[i].Finding.Severity), severityRank(items[j].Finding.Severity)
		if ri != rj {
			return ri < rj
		}
		return items[i].Finding.CreatedAt.Before(items[j].Finding.CreatedAt)
	})

	// Group by affected host: each distinct host is one 3.x section.
	type group struct {
		host  string
		vulns []VulnDetail
		sevs  []string
	}
	var groups []*group
	byHost := map[string]*group{}
	counts := map[string]int{}
	for _, it := range items {
		f := it.Finding
		n := in.Narratives[f.ID]
		v := assembleVuln(loc, cvss, it, n, in.DataDir)
		host := hostOf(v.Target)
		if host == "" {
			host = msg(loc, "target.default")
		}
		g := byHost[host]
		if g == nil {
			g = &group{host: host}
			byHost[host] = g
			groups = append(groups, g)
		}
		g.vulns = append(g.vulns, v)
		g.sevs = append(g.sevs, f.Severity)
		counts[canonSeverity(f.Severity)]++
	}

	var remItems []RemedyRow
	for gi, g := range groups {
		c := map[string]int{}
		for _, s := range g.sevs {
			c[canonSeverity(s)]++
		}
		doc.Summary.Systems = append(doc.Summary.Systems, SysRow{
			Name: g.host, Address: g.host,
			Crit: c["critical"], High: c["high"], Med: c["medium"], Low: c["low"],
			Rating: severityName(loc, worstSeverity(g.sevs)),
		})
		sd := SystemDetail{Name: fmt.Sprintf("3.%d %s", gi+1, g.host)}
		for vi := range g.vulns {
			v := &g.vulns[vi]
			v.SecNo = fmt.Sprintf("3.%d.%d", gi+1, vi+1)
			remItems = append(remItems, RemedyRow{
				Idx: len(remItems) + 1, Object: pair(loc, v.Title, v.Target),
				Conclusion: v.FixStatus, Remark: msg(loc, "remark.first"),
			})
			doc.VulnList = append(doc.VulnList, VulnListRow{
				Severity: v.Severity, Name: v.Title, Desc: truncRunes(firstLine(v.Description), 160), Status: v.FixStatus,
			})
		}
		sd.Vulns = g.vulns
		doc.SystemsDetail = append(doc.SystemsDetail, sd)
	}

	total := len(items)
	doc.Summary.Background = []string{msg(loc, "fb.background", client, issuer, project)}
	doc.Summary.ServiceResult = msg(loc, "fb.service", total, counts["critical"], counts["high"], counts["medium"], counts["low"], counts["info"])
	doc.Summary.RemediationConclusion = msg(loc, "fb.remediation")
	doc.Summary.RemediationItems = remItems
	doc.FindingsIntro = msg(loc, "fb.findings_intro", issuer, counts["critical"], counts["high"], counts["medium"], counts["low"], counts["info"])

	var allSevs []string
	for _, it := range items {
		allSevs = append(allSevs, it.Finding.Severity)
	}
	worst := msg(loc, "sev.secure")
	if total > 0 {
		worst = severityName(loc, worstSeverity(allSevs))
	}
	concl := msg(loc, "fb.overall", total, worst)
	switch {
	case counts["critical"] > 0 || counts["high"] > 0:
		concl += msg(loc, "fb.overall_urgent")
	case counts["medium"] > 0:
		concl += msg(loc, "fb.overall_medium")
	default:
		concl += msg(loc, "fb.overall_good")
	}
	doc.OverallConcl = concl
	return doc
}

func assembleVuln(loc, cvssVersion string, it DocxFinding, n Narrative, dataDir string) VulnDetail {
	f := it.Finding
	redact := func(s string) string { return redactInternalPaths(s, dataDir) }
	title := cleanTitle(nz(n.Title, nz(f.Name, nz(f.VulnClass, f.Summary))))
	if title == "" {
		title = "Finding " + fmt.Sprint(f.ID)
	}
	target := firstStepURL(it.Steps)
	if target == "" {
		target = strings.TrimSpace(n.Target)
	}
	v := VulnDetail{
		FindingID: f.ID,
		Title:     redact(title),
		Severity:  severityName(loc, f.Severity),
		Target:    target,
		URL:       target,
		FixStatus: fixStatus(loc, f.Status),
		Module:    nz(redact(strings.TrimSpace(n.Module)), "—"),
	}

	for _, d := range n.Description {
		if s := strings.TrimSpace(d); s != "" {
			v.Description = append(v.Description, redact(s))
		}
	}
	if len(v.Description) == 0 && strings.TrimSpace(f.Summary) != "" {
		v.Description = []string{redact(strings.TrimSpace(f.Summary))}
	}
	if r := strings.TrimSpace(f.ConfidenceRationale); r != "" {
		v.Description = append(v.Description, redact(r))
	}
	v.RiskAnalysis = cleanList(n.RiskAnalysis, redact)
	v.Remediation = cleanList(n.Remediation, redact)

	if vec, score, metrics, ok := validCVSS(cvssVersion, n.CVSSVector, n.CVSSScore); ok {
		v.CVSSVector, v.CVSSScore, v.CVSSMetrics = vec, score, metrics
	}

	v.TestProcess = reproductionBlocks(loc, f.Evidence, it.Steps, redact)

	cvssText := ""
	if v.CVSSVector != "" {
		if v.CVSSScore > 0 {
			cvssText = fmt.Sprintf("%.1f  %s", v.CVSSScore, v.CVSSVector)
		} else {
			cvssText = v.CVSSVector
		}
	}
	v.Attributes = []Attribute{
		{Key: "target", Value: target},
		{Key: "severity", Value: v.Severity},
	}
	if cvssText != "" {
		v.Attributes = append(v.Attributes, Attribute{Key: "cvss", Value: cvssText})
	}
	v.Attributes = append(v.Attributes,
		Attribute{Key: "class", Value: strings.TrimSpace(f.VulnClass)},
		Attribute{Key: "verification", Value: verificationName(loc, f.VerificationStatus)},
		Attribute{Key: "poe", Value: poeName(loc, f.PoELevel)},
		Attribute{Key: "status", Value: statusName(loc, f.Status)},
		Attribute{Key: "found", Value: f.CreatedAt.Format("2006-01-02")},
	)
	return v
}

// reproductionBlocks builds the structured test process from recorded data
// only: the evidence the tester wrote, then each bound traffic exchange in
// order (role and note, verbatim request, verbatim response excerpt).
func reproductionBlocks(loc, evidence string, steps []ReproStep, redact func(string) string) []ProcBlock {
	var blocks []ProcBlock
	if e := strings.TrimSpace(evidence); e != "" {
		blocks = append(blocks, ProcBlock{Type: "text", Content: msg(loc, "repro.evidence")})
		blocks = append(blocks, proofToBlocks(redact(e))...)
	}
	if len(steps) > 0 {
		blocks = append(blocks, ProcBlock{Type: "text", Content: msg(loc, "repro.steps")})
		for i, st := range steps {
			head := roleName(loc, st.Role)
			if note := strings.TrimSpace(st.Note); note != "" {
				head += ": " + note
			}
			blocks = append(blocks, ProcBlock{Type: "text", Content: msg(loc, "repro.step", i+1, head)})
			if strings.TrimSpace(st.Request) != "" {
				blocks = append(blocks, ProcBlock{Type: "text", Content: msg(loc, "repro.request")})
				blocks = append(blocks, ProcBlock{Type: "code", Content: st.Request})
			}
			if strings.TrimSpace(st.Response) != "" {
				blocks = append(blocks, ProcBlock{Type: "text", Content: msg(loc, "repro.response")})
				blocks = append(blocks, ProcBlock{Type: "code", Content: st.Response})
			}
		}
	}
	if len(blocks) == 0 {
		blocks = append(blocks, ProcBlock{Type: "text", Content: msg(loc, "repro.none")})
	}
	return blocks
}

// HTTPMessageText renders one side of a recorded exchange for the report: the
// head, a blank line, then at most limit bytes of body as text. A body that is
// not valid UTF-8 text is summarized instead of dumped; a cut body says how
// many bytes were left out. total is the body's full length.
func HTTPMessageText(locale, head string, body []byte, total int64, limit int) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(head, "\r\n"))
	if total <= 0 && len(body) == 0 {
		return strings.ReplaceAll(b.String(), "\r\n", "\n")
	}
	b.WriteString("\n\n")
	if body == nil {
		b.WriteString(msg(locale, "repro.unavailable"))
		return strings.ReplaceAll(b.String(), "\r\n", "\n")
	}
	show := body
	if limit > 0 && len(show) > limit {
		show = show[:limit]
		for n := 0; n < 3 && len(show) > 0 && !utf8.RuneStart(body[len(show)]); n++ { // do not split a rune
			show = show[:len(show)-1]
		}
	}
	if !looksText(show) {
		b.WriteString(msg(locale, "repro.binary", total))
		return strings.ReplaceAll(b.String(), "\r\n", "\n")
	}
	b.Write(show)
	if rest := total - int64(len(show)); rest > 0 {
		b.WriteString("\n")
		b.WriteString(msg(locale, "repro.truncated", rest))
	}
	return strings.ReplaceAll(b.String(), "\r\n", "\n")
}

// looksText reports whether b is UTF-8 text (allowing a rune cut at the end)
// with few control characters.
func looksText(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	trim := b
	for i := 0; i < 3 && len(trim) > 0 && !utf8.Valid(trim); i++ {
		trim = trim[:len(trim)-1]
	}
	if !utf8.Valid(trim) {
		return false
	}
	ctrl := 0
	for _, c := range trim {
		if c < 0x20 && c != '\n' && c != '\r' && c != '\t' {
			ctrl++
		}
	}
	return ctrl*20 <= len(trim)
}

func personnelRows(loc string, people []db.ReportPerson) []DocPerson {
	out := make([]DocPerson, 0, len(people))
	for _, p := range people {
		if strings.TrimSpace(p.Name+p.Role+p.Contact) == "" {
			continue
		}
		out = append(out, DocPerson{Name: strings.TrimSpace(p.Name), Role: strings.TrimSpace(p.Role), Contact: strings.TrimSpace(p.Contact)})
	}
	if len(out) == 0 {
		out = append(out, DocPerson{Name: msg(loc, "person.lead"), Role: msg(loc, "person.lead_role")})
	}
	return out
}

func firstStepURL(steps []ReproStep) string {
	for _, s := range steps {
		if u := strings.TrimSpace(s.URL); u != "" {
			return u
		}
	}
	return ""
}

// hostOf returns the host of a URL or bare host[:port][/path] string.
func hostOf(target string) string {
	t := strings.TrimSpace(target)
	if t == "" {
		return ""
	}
	if strings.Contains(t, "://") {
		if u, err := url.Parse(t); err == nil && u.Host != "" {
			return u.Host
		}
	}
	if i := strings.IndexAny(t, "/?#"); i > 0 {
		t = t[:i]
	}
	return t
}

func worstSeverity(sevs []string) string {
	worst := "info"
	for _, s := range sevs {
		if c := canonSeverity(s); severityRank(c) < severityRank(worst) {
			worst = c
		}
	}
	return worst
}

func firstLine(paras []string) string {
	if len(paras) == 0 {
		return ""
	}
	return paras[0]
}

func truncRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

func cleanList(in []string, redact func(string) string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, redact(s))
		}
	}
	return out
}

// cleanTitle strips severity prefixes a model or tester put in front of the name.
func cleanTitle(s string) string {
	s = strings.TrimSpace(s)
	prefixes := []string{"CRITICAL:", "HIGH:", "MEDIUM:", "LOW:", "INFO:", "[CRITICAL]", "[HIGH]", "[MEDIUM]", "[LOW]", "[INFO]",
		"[严重]", "[高危]", "[中危]", "[低危]", "【严重】", "【高危】", "【中危】", "【低危】"}
	for {
		before := s
		for _, p := range prefixes {
			if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
				s = strings.TrimSpace(s[len(p):])
			}
		}
		s = strings.TrimSpace(strings.TrimPrefix(s, "-"))
		if s == before {
			break
		}
	}
	return truncRunes(s, 120)
}

// reVarFolders matches macOS temp paths, which are never client content.
var reVarFolders = regexp.MustCompile(`(?:/private)?/var/folders/[^\s"')]+`)

// redactInternalPaths collapses the platform's own absolute paths (under the
// data dir) to their file name, so a client deliverable does not show where
// ARTEX keeps its files. Target-side paths (an LFI /etc/passwd) are content and
// stay as they are.
func redactInternalPaths(s, dataDir string) string {
	strip := func(m string) string { return filepath.Base(m) }
	if d := strings.TrimSpace(dataDir); d != "" {
		if abs, err := filepath.Abs(d); err == nil && abs != "/" {
			s = regexp.MustCompile(regexp.QuoteMeta(abs)+`/[^\s"')]+`).ReplaceAllStringFunc(s, strip)
		}
	}
	return reVarFolders.ReplaceAllStringFunc(s, strip)
}

// proofToBlocks splits free-form evidence into text and code blocks (brace-
// and request-aware), so requests and payloads render as code.
func proofToBlocks(proof string) []ProcBlock {
	proof = regexp.MustCompile("(?m)^```[a-zA-Z0-9_-]*\\s*$").ReplaceAllString(proof, "")
	var blocks []ProcBlock
	var codeBuf []string
	depth := 0
	flush := func() {
		if len(codeBuf) > 0 {
			blocks = append(blocks, ProcBlock{Type: "code", Content: strings.Join(codeBuf, "\n")})
			codeBuf = nil
		}
		depth = 0
	}
	for _, line := range strings.Split(strings.ReplaceAll(proof, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if depth <= 0 {
				flush()
			} else {
				codeBuf = append(codeBuf, "")
			}
			continue
		}
		opens := strings.Count(trimmed, "{") + strings.Count(trimmed, "[")
		closes := strings.Count(trimmed, "}") + strings.Count(trimmed, "]")
		if depth > 0 || looksLikeCode(trimmed) {
			codeBuf = append(codeBuf, line)
			depth += opens - closes
			if depth < 0 {
				depth = 0
			}
			continue
		}
		flush()
		t := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		t = strings.ReplaceAll(t, "**", "")
		blocks = append(blocks, ProcBlock{Type: "text", Content: t})
	}
	flush()
	return blocks
}

func looksLikeCode(s string) bool {
	for _, p := range []string{"GET ", "POST ", "PUT ", "DELETE ", "PATCH ", "HTTP/", "curl ", "sqlmap", "$ ", "http://", "https://", "{", "}", "<", "SELECT ", "UNION ", "&&", "||", "/*"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// ---- CVSS ----

var (
	reCVSS31 = regexp.MustCompile(`^(?:CVSS:3\.[01]/)?AV:([NALP])/AC:([LH])/PR:([NLH])/UI:([NR])/S:([UC])/C:([NLH])/I:([NLH])/A:([NLH])$`)
	reCVSS40 = regexp.MustCompile(`^(?:CVSS:4\.0/)?AV:[NALP]/AC:[LH]/AT:[NP]/PR:[NLH]/UI:[NPA]/VC:[HLN]/VI:[HLN]/VA:[HLN]/SC:[HLN]/SI:[HLN]/SA:[HLN]((?:/[A-Z]{1,3}:[A-Z])*)$`)
)

// validCVSS accepts an AI-proposed vector only when it is well formed for the
// template's CVSS version. For 3.1 the score is recomputed from the vector (the
// model's number is ignored) and the eight metrics are derived from it; for 4.0
// the vector is kept and the model's score only when it is within 0–10.
func validCVSS(version, vector string, score float64) (string, float64, map[string]string, bool) {
	vec := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(vector), " ", ""))
	if vec == "" {
		return "", 0, nil, false
	}
	if version == "4.0" {
		if !reCVSS40.MatchString(vec) {
			return "", 0, nil, false
		}
		if !strings.HasPrefix(vec, "CVSS:4.0/") {
			vec = "CVSS:4.0/" + vec
		}
		if score < 0 || score > 10 || math.IsNaN(score) {
			score = 0
		}
		return vec, math.Round(score*10) / 10, nil, true
	}
	m := reCVSS31.FindStringSubmatch(vec)
	if m == nil {
		return "", 0, nil, false
	}
	metrics := map[string]string{"AV": m[1], "AC": m[2], "PR": m[3], "UI": m[4], "S": m[5], "C": m[6], "I": m[7], "A": m[8]}
	norm := fmt.Sprintf("CVSS:3.1/AV:%s/AC:%s/PR:%s/UI:%s/S:%s/C:%s/I:%s/A:%s", m[1], m[2], m[3], m[4], m[5], m[6], m[7], m[8])
	return norm, cvss31BaseScore(metrics), metrics, true
}

// cvss31BaseScore implements the CVSS v3.1 base score equations.
func cvss31BaseScore(m map[string]string) float64 {
	cia := map[string]float64{"H": 0.56, "L": 0.22, "N": 0}
	av := map[string]float64{"N": 0.85, "A": 0.62, "L": 0.55, "P": 0.2}[m["AV"]]
	ac := map[string]float64{"L": 0.77, "H": 0.44}[m["AC"]]
	ui := map[string]float64{"N": 0.85, "R": 0.62}[m["UI"]]
	changed := m["S"] == "C"
	var pr float64
	switch m["PR"] {
	case "N":
		pr = 0.85
	case "L":
		pr = 0.62
		if changed {
			pr = 0.68
		}
	case "H":
		pr = 0.27
		if changed {
			pr = 0.5
		}
	}
	iss := 1 - (1-cia[m["C"]])*(1-cia[m["I"]])*(1-cia[m["A"]])
	var impact float64
	if changed {
		impact = 7.52*(iss-0.029) - 3.25*math.Pow(iss-0.02, 15)
	} else {
		impact = 6.42 * iss
	}
	if impact <= 0 {
		return 0
	}
	expl := 8.22 * av * ac * pr * ui
	if changed {
		return roundUp1(math.Min(1.08*(impact+expl), 10))
	}
	return roundUp1(math.Min(impact+expl, 10))
}

// roundUp1 is the CVSS v3.1 Roundup function (smallest one-decimal value >= x).
func roundUp1(x float64) float64 {
	i := int64(math.Round(x * 100000))
	if i%10000 == 0 {
		return float64(i) / 100000
	}
	return float64(i/10000+1) / 10
}
