// Ported from AntiFox (AGPL-3.0), server/report.go and server/report_mgmt.go
package server

// Deliverable .docx reports (docs/antifox-port.md §2): report templates
// (issuer, client, logo, people, CVSS version, default language) and per-task
// report generation from a chosen subset of findings. Generation runs in the
// background: the finding rows and their bound traffic are read, the optional
// AI narrative is written per finding on the reporter's bound LLM profile (or
// the active one), the document is assembled (report.BuildDoc) and rendered by
// the embedded python-docx builder (report.RenderDocx). The status and the file
// live in task_reports, so the UI polls GET /api/reports/{id}.
//
// The builder runs in the panel process, not in the sandbox runner: it is the
// server's own embedded script, run with a fixed argv, python -I, a minimal
// environment and a private temp dir, and it only receives data (JSON).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/evidence"
	"github.com/Autumn-27/artex/llmrec"
	"github.com/Autumn-27/artex/report"
	"github.com/Autumn-27/artex/server/perm"
)

// Seams for tests: the renderer, the interpreter lookup and the completer.
var (
	reportRender              = report.RenderDocx
	reportFindPython          = report.FindPython
	reportCompleterOverride   report.Completer
	reportCompleterOverrideOn bool
)

// reportGenSem bounds concurrent generations (each may run several model calls
// and one python child).
var reportGenSem = make(chan struct{}, 2)

// reportJobs tracks running generations so tests can wait for them.
var reportJobs sync.WaitGroup

const (
	reportQueueTimeout = 30 * time.Minute // waiting for a generation slot
	reportNarrTimeout  = 15 * time.Minute // all narrative calls of one report
	reportRenderBudget = 5 * time.Minute  // reading findings and rendering
	reportMaxFindings  = 300
	reportReqBodyLimit = 4096 // request body bytes shown per traffic step
	reportRespLimit    = 2048 // response body bytes shown per traffic step
	reportMaxPeople    = 50
	reportFieldMax     = 300
	reportLogoBodyMax  = 3 << 20 // JSON body cap for template writes (base64 logo inside)
	reportLLMWorker    = "report-docx"
)

func (s *Server) registerReportRoutes(mux *apiMux) {
	s.handle(mux, "GET /api/report-templates", perm.Authenticated, s.listReportTemplates)
	s.handle(mux, "POST /api/report-templates", perm.Authenticated, s.createReportTemplate)
	s.handle(mux, "PUT /api/report-templates/{id}", perm.Authenticated, s.updateReportTemplate)
	s.handle(mux, "DELETE /api/report-templates/{id}", perm.Authenticated, s.deleteReportTemplate)
	s.handle(mux, "GET /api/report-templates/{id}/logo", perm.Authenticated, s.reportTemplateLogo)
	s.handle(mux, "GET /api/reports/capability", perm.Authenticated, s.reportCapability)
	s.handle(mux, "GET /api/reports", perm.Authenticated, s.listTaskReports)
	s.handle(mux, "GET /api/reports/{id}", perm.Authenticated, s.getTaskReport)
	s.handle(mux, "GET /api/reports/{id}/download", perm.Authenticated, s.downloadTaskReport)
	s.handle(mux, "DELETE /api/reports/{id}", perm.Authenticated, s.deleteTaskReport)
	s.handle(mux, "POST /api/tasks/{id}/reports", perm.Authenticated, s.createTaskReport)
}

// failInterruptedReports marks reports a previous process left running as failed.
func (s *Server) failInterruptedReports() {
	if s.m == nil || s.m.pg == nil {
		return
	}
	if n, err := s.m.pg.FailInterruptedTaskReports(); err != nil {
		log.Printf("[report] mark interrupted reports: %v", err)
	} else if n > 0 {
		log.Printf("[report] %d report(s) interrupted by the restart marked failed", n)
	}
}

func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

// ---- templates ----

type reportTemplateReq struct {
	Name        string            `json:"name"`
	Issuer      string            `json:"issuer"`
	ClientName  string            `json:"client_name"`
	People      []db.ReportPerson `json:"people"`
	CVSSVersion string            `json:"cvss_version"`
	Locale      string            `json:"locale"`
	Logo        string            `json:"logo"`        // data URL or bare base64 (PNG/JPEG); "" = no change on update
	RemoveLogo  bool              `json:"remove_logo"` // update only: drop the logo
}

func tooLong(s string, n int) bool { return len([]rune(s)) > n }

// validate normalizes the request and returns a client-facing error.
func (q *reportTemplateReq) validate() error {
	q.Name = strings.TrimSpace(q.Name)
	if q.Name == "" || tooLong(q.Name, 200) {
		return errors.New("name is required (at most 200 characters)")
	}
	if tooLong(q.Issuer, reportFieldMax) || tooLong(q.ClientName, reportFieldMax) {
		return fmt.Errorf("issuer and client name are limited to %d characters", reportFieldMax)
	}
	if len(q.People) > reportMaxPeople {
		return fmt.Errorf("at most %d people", reportMaxPeople)
	}
	for _, p := range q.People {
		if tooLong(p.Name, 200) || tooLong(p.Role, 200) || tooLong(p.Contact, 200) {
			return errors.New("person fields are limited to 200 characters")
		}
	}
	if q.CVSSVersion == "" {
		q.CVSSVersion = "3.1"
	}
	if !db.ValidReportCVSS(q.CVSSVersion) {
		return errors.New("cvss_version must be 3.1 or 4.0")
	}
	if q.Locale == "" {
		q.Locale = "en"
	}
	if !db.ValidReportLocale(q.Locale) {
		return fmt.Errorf("locale must be one of %s", strings.Join(db.ReportLocales, ", "))
	}
	return nil
}

func (q *reportTemplateReq) template(id int64) *db.ReportTemplate {
	return &db.ReportTemplate{ID: id, Name: q.Name, Issuer: q.Issuer, ClientName: q.ClientName, People: q.People,
		CVSSVersion: q.CVSSVersion, Locale: q.Locale}
}

// decodeLogo decodes a data URL or bare base64 image and checks it is PNG or
// JPEG by its bytes (the declared type is not trusted).
func decodeLogo(s string) ([]byte, string, error) {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, ","); strings.HasPrefix(s, "data:") && i > 0 {
		s = s[i+1:]
	}
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, "", errors.New("logo is not valid base64")
	}
	if len(data) == 0 {
		return nil, "", errors.New("logo is empty")
	}
	if len(data) > db.MaxReportLogoBytes {
		return nil, "", fmt.Errorf("logo is larger than %d bytes", db.MaxReportLogoBytes)
	}
	mime := http.DetectContentType(data)
	if mime != "image/png" && mime != "image/jpeg" {
		return nil, "", errors.New("logo must be a PNG or JPEG image")
	}
	return data, mime, nil
}

func readReportJSON(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v); err != nil {
		writeErr(w, 400, "bad JSON: "+err.Error())
		return false
	}
	return true
}

func (s *Server) listReportTemplates(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	list, err := pg.ListReportTemplates()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"templates": list, "locales": db.ReportLocales})
}

func (s *Server) createReportTemplate(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var q reportTemplateReq
	if !readReportJSON(w, r, reportLogoBodyMax, &q) {
		return
	}
	if err := q.validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var logo []byte
	var mime string
	if strings.TrimSpace(q.Logo) != "" {
		var err error
		if logo, mime, err = decodeLogo(q.Logo); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
	}
	id, err := pg.CreateReportTemplate(q.template(0), logo, mime)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	rt, err := pg.GetReportTemplate(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 201, rt)
}

func (s *Server) updateReportTemplate(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, 400, "bad template id")
		return
	}
	var q reportTemplateReq
	if !readReportJSON(w, r, reportLogoBodyMax, &q) {
		return
	}
	if err := q.validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	change := db.LogoChange{Keep: true}
	switch {
	case strings.TrimSpace(q.Logo) != "":
		data, mime, err := decodeLogo(q.Logo)
		if err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		change = db.LogoChange{Data: data, Mime: mime}
	case q.RemoveLogo:
		change = db.LogoChange{}
	}
	if err := pg.UpdateReportTemplate(q.template(id), change); err != nil {
		if errors.Is(err, db.ErrReportTemplateNotFound) {
			writeErr(w, 404, "report template not found")
			return
		}
		writeErr(w, 500, err.Error())
		return
	}
	rt, err := pg.GetReportTemplate(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, rt)
}

func (s *Server) deleteReportTemplate(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, 400, "bad template id")
		return
	}
	n, err := pg.DeleteReportTemplate(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if n == 0 {
		writeErr(w, 404, "report template not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}

func (s *Server) reportTemplateLogo(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, 400, "bad template id")
		return
	}
	data, mime, err := pg.GetReportTemplateLogo(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if len(data) == 0 {
		writeErr(w, 404, "no logo")
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

// ---- capability ----

func (s *Server) reportCapability(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out := map[string]any{"docx": true, "error": "", "llm": s.reportCompleter() != nil, "locales": db.ReportLocales}
	if _, err := reportFindPython(ctx); err != nil {
		out["docx"] = false
		out["error"] = err.Error()
	}
	writeJSON(w, 200, out)
}

// reportCompleter returns the model the narrative runs on: the profile bound to
// the reporter agent, else the active profile. nil when neither is usable.
func (s *Server) reportCompleter() report.Completer {
	if reportCompleterOverrideOn {
		return reportCompleterOverride
	}
	if s.m == nil || s.m.pg == nil {
		return nil
	}
	prov, _, _, ok := s.agentBindingProvider("reporter")
	if !ok || prov == nil {
		prov, _, ok = s.globalProvider()
	}
	if !ok || prov == nil {
		return nil
	}
	return func(ctx context.Context, system, user string, maxTokens int) (string, error) {
		return streamCollectText(llmrec.WithWorker(ctx, reportLLMWorker), prov, system, user, maxTokens)
	}
}

// ---- task reports ----

type createTaskReportReq struct {
	TemplateID  *int64  `json:"template_id"`
	FindingIDs  []int64 `json:"finding_ids"`
	Locale      string  `json:"locale"`
	Title       string  `json:"title"`
	Version     string  `json:"version"`
	ClientName  string  `json:"client_name"`
	ProjectName string  `json:"project_name"`
	UseAI       *bool   `json:"use_ai"`
}

func (s *Server) listTaskReports(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var taskID int64
	if v := strings.TrimSpace(r.URL.Query().Get("task")); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			writeErr(w, 400, "bad task id")
			return
		}
		taskID = id
	}
	list, err := pg.ListTaskReports(taskID, 200)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"reports": list})
}

func (s *Server) getTaskReport(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, 400, "bad report id")
		return
	}
	rep, err := pg.GetTaskReport(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if rep == nil {
		writeErr(w, 404, "report not found")
		return
	}
	writeJSON(w, 200, rep)
}

func (s *Server) deleteTaskReport(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, 400, "bad report id")
		return
	}
	n, err := pg.DeleteTaskReport(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if n == 0 {
		writeErr(w, 404, "report not found")
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": n})
}

func (s *Server) downloadTaskReport(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathID(r, "id")
	if !ok {
		writeErr(w, 400, "bad report id")
		return
	}
	name, data, err := pg.GetTaskReportFile(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if data == nil {
		writeErr(w, 404, "report file not available (not generated, failed or deleted)")
		return
	}
	if name == "" {
		name = fmt.Sprintf("report-%d.docx", id)
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.wordprocessingml.document")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, asciiFilename(name), url.PathEscape(name)))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

// asciiFilename is the plain filename= fallback: ASCII letters, digits, '.', '-', '_'.
func asciiFilename(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// reportFileName builds "<task>-report-<id>-<locale>.docx" with a safe stem.
func reportFileName(task string, id int64, locale string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(task) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ' || r == '.':
			b.WriteRune('-')
		}
		if b.Len() >= 60 {
			break
		}
	}
	stem := strings.Trim(b.String(), "-")
	if stem == "" {
		stem = "task"
	}
	return fmt.Sprintf("%s-report-%d-%s.docx", stem, id, locale)
}

func (s *Server) createTaskReport(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	taskID, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil {
		writeErr(w, 400, "bad task id")
		return
	}
	var q createTaskReportReq
	if !readReportJSON(w, r, 1<<20, &q) {
		return
	}
	ids := dedupeIDs(q.FindingIDs)
	if len(ids) == 0 {
		writeErr(w, 400, "choose at least one finding")
		return
	}
	if len(ids) > reportMaxFindings {
		writeErr(w, 400, fmt.Sprintf("at most %d findings per report", reportMaxFindings))
		return
	}
	for _, f := range []string{q.Title, q.Version, q.ClientName, q.ProjectName} {
		if tooLong(f, reportFieldMax) {
			writeErr(w, 400, fmt.Sprintf("title, version, client and project are limited to %d characters", reportFieldMax))
			return
		}
	}
	fs, err := pg.ListFindingsForExport(db.FindingFilter{}, ids)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	found := map[int64]bool{}
	for _, f := range fs {
		if _, _, allowed := findingProvenanceInTask(t, f.TaskID); !allowed {
			writeErr(w, 400, fmt.Sprintf("finding %d does not belong to this task", f.ID))
			return
		}
		found[f.ID] = true
	}
	for _, id := range ids {
		if !found[id] {
			writeErr(w, 400, fmt.Sprintf("finding %d not found", id))
			return
		}
	}

	var tpl *db.ReportTemplate
	if q.TemplateID != nil {
		if tpl, err = pg.GetReportTemplate(*q.TemplateID); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if tpl == nil {
			writeErr(w, 400, "report template not found")
			return
		}
	}
	locale := strings.TrimSpace(q.Locale)
	if locale == "" && tpl != nil {
		locale = tpl.Locale
	}
	if locale == "" {
		locale = "en"
	}
	if !db.ValidReportLocale(locale) {
		writeErr(w, 400, fmt.Sprintf("locale must be one of %s", strings.Join(db.ReportLocales, ", ")))
		return
	}
	settings := db.ReportSettings{
		ClientName:  strings.TrimSpace(q.ClientName),
		ProjectName: strings.TrimSpace(q.ProjectName),
		Version:     strings.TrimSpace(q.Version),
		People:      []db.ReportPerson{},
		CVSSVersion: "3.1",
	}
	if tpl != nil {
		settings.Issuer = tpl.Issuer
		settings.People = tpl.People
		settings.CVSSVersion = tpl.CVSSVersion
		if settings.ClientName == "" {
			settings.ClientName = tpl.ClientName
		}
	}
	taskName := taskLabel(t)
	if settings.ProjectName == "" {
		settings.ProjectName = taskName
	}
	useAI := q.UseAI == nil || *q.UseAI
	rep, err := pg.CreateTaskReport(&db.TaskReport{
		TaskID: &taskID, TaskName: taskName, TemplateID: q.TemplateID, Title: strings.TrimSpace(q.Title),
		Locale: locale, FindingIDs: ids, UseAI: useAI, Settings: settings,
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.startReportGeneration(rep.ID)
	writeJSON(w, 202, rep)
}

// taskLabel is the short task name for the cover: the name, else the first
// line of the description, capped (a description can be a whole target list).
func taskLabel(t *Task) string {
	name := strings.TrimSpace(t.Name)
	if name == "" {
		name = strings.TrimSpace(strings.SplitN(t.Description, "\n", 2)[0])
	}
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60]) + "…"
	}
	return name
}

func dedupeIDs(in []int64) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range in {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (s *Server) startReportGeneration(id int64) {
	reportJobs.Add(1)
	go func() {
		defer reportJobs.Done()
		s.generateTaskReport(id)
	}()
}

// generateTaskReport runs one report from pending to done or failed.
func (s *Server) generateTaskReport(id int64) {
	pg := s.m.pg
	var warnings []db.ReportWarning
	fail := func(msg string) {
		if err := pg.FailTaskReport(id, msg, warnings); err != nil {
			log.Printf("[report] %d: record failure: %v", id, err)
		}
	}
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("[report] %d: panic: %v", id, rec)
			fail(fmt.Sprintf("report generation crashed: %v", rec))
		}
	}()
	if ok, err := pg.StartTaskReport(id); err != nil || !ok {
		if err != nil {
			log.Printf("[report] %d: start: %v", id, err)
		}
		return
	}
	base := s.ctx
	if base == nil {
		base = context.Background()
	}
	// Separate deadlines for the queue, the narrative and the render: a slow
	// model degrades to warnings and recorded text instead of leaving the
	// render a dead context after the model calls were spent.
	qctx, qcancel := context.WithTimeout(base, reportQueueTimeout)
	select {
	case reportGenSem <- struct{}{}:
		qcancel()
		defer func() { <-reportGenSem }()
	case <-qctx.Done():
		qcancel()
		fail("report generation was cancelled while waiting for a free slot")
		return
	}
	ctx, cancel := context.WithTimeout(base, reportRenderBudget)
	defer cancel()

	rep, err := pg.GetTaskReport(id)
	if err != nil || rep == nil {
		fail(fmt.Sprintf("load report: %v", err))
		return
	}
	// Check the renderer before spending model calls on the narrative.
	python, err := reportFindPython(ctx)
	if err != nil {
		fail(err.Error())
		return
	}

	items, warns, err := s.loadReportFindings(ctx, rep.Locale, rep.FindingIDs)
	warnings = append(warnings, warns...)
	if err != nil {
		fail(err.Error())
		return
	}
	keep, dropped := report.SelectReportable(items)
	for _, fid := range dropped {
		warnings = append(warnings, db.ReportWarning{FindingID: fid, Message: "left out: triaged as false positive, duplicate or ignored"})
	}

	narratives := map[int64]report.Narrative{}
	if rep.UseAI && len(keep) > 0 {
		if complete := s.reportCompleter(); complete == nil {
			warnings = append(warnings, db.ReportWarning{Message: "no usable LLM profile: the AI narrative was skipped and the recorded text is used"})
		} else {
			var nw []db.ReportWarning
			nctx, ncancel := context.WithTimeout(base, reportNarrTimeout)
			narratives, nw = report.NarrateAll(nctx, complete, report.NarrativeOptions{
				Locale: rep.Locale, CVSSVersion: rep.Settings.CVSSVersion, Issuer: rep.Settings.Issuer,
			}, keep)
			ncancel()
			warnings = append(warnings, nw...)
		}
	}

	doc := report.BuildDoc(report.DocxInput{
		Locale: rep.Locale, Title: rep.Title, Version: rep.Settings.Version, Issuer: rep.Settings.Issuer,
		ClientName: rep.Settings.ClientName, ProjectName: rep.Settings.ProjectName, CVSSVersion: rep.Settings.CVSSVersion,
		People: rep.Settings.People, GeneratedAt: time.Now(), DataDir: s.m.dir, Findings: keep, Narratives: narratives,
	})
	var logo []byte
	var logoMime string
	if rep.TemplateID != nil {
		if logo, logoMime, err = pg.GetReportTemplateLogo(*rep.TemplateID); err != nil {
			warnings = append(warnings, db.ReportWarning{Message: "logo could not be loaded: " + err.Error()})
			logo = nil
		}
	}
	rctx, rcancel := context.WithTimeout(base, reportRenderBudget)
	defer rcancel()
	data, err := reportRender(rctx, python, doc, logo, logoMime)
	if err != nil {
		fail(err.Error())
		return
	}
	narrJSON, _ := json.Marshal(narratives)
	if err := pg.FinishTaskReport(id, reportFileName(rep.TaskName, id, rep.Locale), data, narrJSON, warnings); err != nil {
		log.Printf("[report] %d: store file: %v", id, err)
		fail("store the report file: " + err.Error())
	}
}

// loadReportFindings reads the findings rows and their bound traffic (request
// and response excerpts, in binding order). A traffic read failure is a warning:
// the finding still renders from its recorded evidence.
func (s *Server) loadReportFindings(ctx context.Context, locale string, ids []int64) ([]report.DocxFinding, []db.ReportWarning, error) {
	var warnings []db.ReportWarning
	fs, err := s.m.pg.ListFindingsForExport(db.FindingFilter{}, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load findings: %w", err)
	}
	if len(fs) < len(ids) {
		warnings = append(warnings, db.ReportWarning{Message: fmt.Sprintf("%d selected finding(s) no longer exist", len(ids)-len(fs))})
	}
	stage, err := os.MkdirTemp("", "artex-report-evidence-")
	if err != nil {
		return nil, nil, fmt.Errorf("create evidence stage: %w", err)
	}
	defer os.RemoveAll(stage)
	staged := true
	if err := s.evidenceStore().StageFindingsExport(ctx, fs, stage, true); err != nil {
		staged = false
		warnings = append(warnings, db.ReportWarning{Message: "bound traffic could not be read; reproduction uses the recorded evidence only: " + err.Error()})
		for _, f := range fs {
			f.TrafficBindings = nil
		}
	}
	store := evidence.New(nil, nil, stage)
	out := make([]report.DocxFinding, 0, len(fs))
	for _, f := range fs {
		item := report.DocxFinding{Finding: f}
		if staged {
			for _, b := range f.TrafficBindings {
				snap := b.Snapshot
				item.Steps = append(item.Steps, report.ReproStep{
					Role: b.Role, Note: b.Note, Method: snap.Method, URL: snap.URL, Status: snap.Status,
					Request:  report.HTTPMessageText(locale, snap.ReqHead, readBodyExcerpt(store, snap, "request", reportReqBodyLimit), snap.ReqLen, reportReqBodyLimit),
					Response: report.HTTPMessageText(locale, snap.RespHead, readBodyExcerpt(store, snap, "response", reportRespLimit), snap.RespLen, reportRespLimit),
				})
			}
		}
		out = append(out, item)
	}
	return out, warnings, nil
}

// readBodyExcerpt returns at most limit bytes of one side's body, an empty
// slice for an empty body, or nil when the body cannot be read.
func readBodyExcerpt(store *evidence.Store, snap db.TrafficEvidenceSnapshot, side string, limit int) []byte {
	n := snap.ReqLen
	if side == "response" {
		n = snap.RespLen
	}
	if n <= 0 {
		return []byte{}
	}
	f, _, err := store.OpenBody(snap, side)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)))
	if err != nil {
		return nil
	}
	return b
}
