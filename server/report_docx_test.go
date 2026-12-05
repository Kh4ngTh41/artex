package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/report"
)

type reportFixture struct {
	s       *Server
	pg      *db.DB
	taskID  int64
	other   int64 // a second task, for the provenance check
	fXSS    int64
	fSQLi   int64
	fFP     int64
	fOther  int64
	mu      sync.Mutex
	lastDoc *report.Doc
	logo    []byte
}

// newReportFixture builds a server with a live task, three findings on it
// (one triaged as false positive), one finding on another task, and fake
// renderer / interpreter / model seams.
func newReportFixture(t *testing.T) *reportFixture {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		db.SkipPGUnavailable(t, err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{ctx: ctx, m: &Manager{pg: pg, dir: t.TempDir(), tasks: map[string]*Task{}}}
	fx := &reportFixture{s: s, pg: pg}
	task, err := pg.CreateTask("report route task\nsecond line", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	other, err := pg.CreateTask("other task", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	fx.taskID, fx.other = task.ID, other.ID
	s.m.tasks[strconv.FormatInt(task.ID, 10)] = &Task{ID: strconv.FormatInt(task.ID, 10), Description: task.Description}
	add := func(taskID int64, name, sev string) int64 {
		id, err := pg.AddFinding(taskID, 0, "class", name, sev, name+" summary", "GET /x?q=1\nproof line", "worker", nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	fx.fXSS = add(task.ID, "Reflected XSS", "medium")
	fx.fSQLi = add(task.ID, "SQL injection", "critical")
	fx.fFP = add(task.ID, "Not a bug", "high")
	if _, err := pg.SetFindingStatus(fx.fFP, db.FindingFalsePositive); err != nil {
		t.Fatal(err)
	}
	fx.fOther = add(other.ID, "Elsewhere", "low")

	oldRender, oldFind, oldComp, oldOn := reportRender, reportFindPython, reportCompleterOverride, reportCompleterOverrideOn
	reportFindPython = func(context.Context) (string, error) { return "/fake/python3", nil }
	reportRender = func(_ context.Context, py string, doc *report.Doc, logo []byte, _ string) ([]byte, error) {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		fx.lastDoc, fx.logo = doc, logo
		return []byte("PK\x03\x04fake-docx"), nil
	}
	reportCompleterOverrideOn = true
	reportCompleterOverride = func(_ context.Context, _, user string, _ int) (string, error) {
		if strings.Contains(user, "Reflected XSS") {
			return "not json", nil
		}
		return `{"title":"SQL Injection in Login","description":["Bad SQL."],"cvss_vector":"AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H","cvss_score":1}`, nil
	}
	t.Cleanup(func() {
		reportJobs.Wait()
		cancel()
		reportRender, reportFindPython, reportCompleterOverride, reportCompleterOverrideOn = oldRender, oldFind, oldComp, oldOn
		_, _ = pg.Exec(`DELETE FROM task_reports WHERE task_id IN ($1,$2) OR task_id IS NULL AND task_name LIKE 'report route task%'`, task.ID, other.ID)
		_, _ = pg.Exec(`DELETE FROM report_templates WHERE name LIKE 'route-test%'`)
		for _, id := range []int64{fx.fXSS, fx.fSQLi, fx.fFP, fx.fOther} {
			_, _ = pg.DeleteFinding(id)
		}
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id IN ($1,$2)`, task.ID, other.ID)
		pg.Close()
	})
	return fx
}

func (fx *reportFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := fx.s.apiRoutes()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if _, pattern := mux.Handler(r); pattern == "" {
		t.Fatalf("%s %s matches no route", method, path)
	}
	w := httptest.NewRecorder()
	mux.ServeMux.ServeHTTP(w, r) // the route table without the auth layer (tested in routes_test.go)
	return w
}

func decodeJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return v
}

func pngDataURL() string {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89")
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
}

func TestReportTemplateRoutes(t *testing.T) {
	fx := newReportFixture(t)
	body := fmt.Sprintf(`{"name":"route-test A","issuer":"Red Team","client_name":"Acme","people":[{"name":"Ann","role":"Lead"}],"cvss_version":"3.1","locale":"zh-CN","logo":%q}`, pngDataURL())
	w := fx.do(t, "POST", "/api/report-templates", body)
	if w.Code != 201 {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	rt := decodeJSON[db.ReportTemplate](t, w)
	if !rt.HasLogo || rt.Locale != "zh-CN" || len(rt.People) != 1 {
		t.Fatalf("created = %+v", rt)
	}
	for _, bad := range []string{
		`{"name":""}`,
		`{"name":"route-test x","locale":"de"}`,
		`{"name":"route-test x","cvss_version":"2.0"}`,
		`{"name":"route-test x","logo":"` + base64.StdEncoding.EncodeToString([]byte("<svg onload=alert(1)>")) + `"}`,
		`{"name":"route-test x","logo":"%%%"}`,
	} {
		if w := fx.do(t, "POST", "/api/report-templates", bad); w.Code != 400 {
			t.Errorf("%s: code %d, want 400", bad, w.Code)
		}
	}
	id := strconv.FormatInt(rt.ID, 10)
	w = fx.do(t, "GET", "/api/report-templates/"+id+"/logo", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("logo = %d %v", w.Code, w.Header())
	}
	w = fx.do(t, "PUT", "/api/report-templates/"+id, `{"name":"route-test B","remove_logo":true}`)
	if w.Code != 200 {
		t.Fatalf("update = %d %s", w.Code, w.Body)
	}
	if got := decodeJSON[db.ReportTemplate](t, w); got.HasLogo || got.Name != "route-test B" || got.Locale != "en" {
		t.Fatalf("updated = %+v", got)
	}
	if w := fx.do(t, "GET", "/api/report-templates/"+id+"/logo", ""); w.Code != 404 {
		t.Fatalf("logo after removal = %d", w.Code)
	}
	if w := fx.do(t, "PUT", "/api/report-templates/999999999", `{"name":"route-test C"}`); w.Code != 404 {
		t.Fatalf("update missing = %d", w.Code)
	}
	w = fx.do(t, "GET", "/api/report-templates", "")
	list := decodeJSON[struct {
		Templates []db.ReportTemplate `json:"templates"`
		Locales   []string            `json:"locales"`
	}](t, w)
	if len(list.Locales) != 4 || len(list.Templates) == 0 {
		t.Fatalf("list = %+v", list)
	}
	if w := fx.do(t, "DELETE", "/api/report-templates/"+id, ""); w.Code != 200 {
		t.Fatalf("delete = %d", w.Code)
	}
	if w := fx.do(t, "DELETE", "/api/report-templates/"+id, ""); w.Code != 404 {
		t.Fatalf("delete again = %d", w.Code)
	}
}

func TestTaskReportGenerateAndDownload(t *testing.T) {
	fx := newReportFixture(t)
	w := fx.do(t, "POST", "/api/report-templates", fmt.Sprintf(`{"name":"route-test gen","issuer":"Red Team","client_name":"Acme","people":[{"name":"Ann"}],"locale":"zh-TW","logo":%q}`, pngDataURL()))
	if w.Code != 201 {
		t.Fatalf("template = %d %s", w.Code, w.Body)
	}
	tpl := decodeJSON[db.ReportTemplate](t, w)
	tid := strconv.FormatInt(fx.taskID, 10)

	// Validation.
	for _, c := range []struct{ body, want string }{
		{`{"finding_ids":[]}`, "at least one"},
		{fmt.Sprintf(`{"finding_ids":[%d]}`, fx.fOther), "does not belong"},
		{`{"finding_ids":[999999999]}`, "not found"},
		{fmt.Sprintf(`{"finding_ids":[%d],"template_id":999999999}`, fx.fXSS), "template not found"},
		{fmt.Sprintf(`{"finding_ids":[%d],"locale":"fr"}`, fx.fXSS), "locale"},
	} {
		w := fx.do(t, "POST", "/api/tasks/"+tid+"/reports", c.body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.body, w.Code, w.Body)
		}
	}
	if w := fx.do(t, "POST", "/api/tasks/424242424/reports", fmt.Sprintf(`{"finding_ids":[%d]}`, fx.fXSS)); w.Code != 404 {
		t.Errorf("unknown task = %d", w.Code)
	}

	body := fmt.Sprintf(`{"template_id":%d,"finding_ids":[%d,%d,%d,%d],"title":"Q3 test"}`, tpl.ID, fx.fXSS, fx.fSQLi, fx.fFP, fx.fXSS)
	w = fx.do(t, "POST", "/api/tasks/"+tid+"/reports", body)
	if w.Code != 202 {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	rep := decodeJSON[db.TaskReport](t, w)
	if len(rep.FindingIDs) != 3 || rep.Locale != "zh-TW" || rep.Settings.Issuer != "Red Team" || rep.TaskName != "report route task" {
		t.Fatalf("created = %+v", rep)
	}
	reportJobs.Wait()

	rid := strconv.FormatInt(rep.ID, 10)
	got := decodeJSON[db.TaskReport](t, fx.do(t, "GET", "/api/reports/"+rid, ""))
	if got.Status != db.ReportDone || got.FileSize == 0 || !strings.HasSuffix(got.FileName, ".docx") {
		t.Fatalf("report = %+v", got)
	}
	var sawFP, sawNarr bool
	for _, wn := range got.Warnings {
		sawFP = sawFP || (wn.FindingID == fx.fFP && strings.Contains(wn.Message, "false positive"))
		sawNarr = sawNarr || (wn.FindingID == fx.fXSS && strings.Contains(wn.Message, "AI narrative failed"))
	}
	if !sawFP || !sawNarr {
		t.Fatalf("warnings = %+v", got.Warnings)
	}

	fx.mu.Lock()
	doc, logo := fx.lastDoc, fx.logo
	fx.mu.Unlock()
	if doc == nil || len(logo) == 0 || doc.Meta.Locale != "zh-TW" || doc.Meta.ReportTitle != "Q3 test" || doc.Meta.CompanyName != "Red Team" {
		t.Fatalf("doc meta = %+v logo=%d", doc, len(logo))
	}
	var titles []string
	for _, sd := range doc.SystemsDetail {
		for _, v := range sd.Vulns {
			titles = append(titles, v.Title)
			if v.FindingID == fx.fSQLi && (v.CVSSScore != 9.8 || v.Severity != "嚴重") {
				t.Errorf("sqli vuln = %+v", v)
			}
		}
	}
	if len(titles) != 2 || titles[0] != "SQL Injection in Login" || titles[1] != "Reflected XSS" {
		t.Fatalf("titles = %v", titles)
	}

	w = fx.do(t, "GET", "/api/reports/"+rid+"/download", "")
	if w.Code != 200 || !bytes.HasPrefix(w.Body.Bytes(), []byte("PK")) ||
		!strings.Contains(w.Header().Get("Content-Type"), "wordprocessingml") ||
		!strings.Contains(w.Header().Get("Content-Disposition"), "attachment;") {
		t.Fatalf("download = %d %v", w.Code, w.Header())
	}

	lst := decodeJSON[struct {
		Reports []db.TaskReport `json:"reports"`
	}](t, fx.do(t, "GET", "/api/reports?task="+tid, ""))
	if len(lst.Reports) != 1 || lst.Reports[0].ID != rep.ID {
		t.Fatalf("list = %+v", lst)
	}
	if w := fx.do(t, "GET", "/api/reports?task=abc", ""); w.Code != 400 {
		t.Fatalf("bad task filter = %d", w.Code)
	}
	if w := fx.do(t, "DELETE", "/api/reports/"+rid, ""); w.Code != 200 {
		t.Fatalf("delete = %d", w.Code)
	}
	if w := fx.do(t, "GET", "/api/reports/"+rid+"/download", ""); w.Code != 404 {
		t.Fatalf("download after delete = %d", w.Code)
	}
}

func TestTaskReportFailsClearlyWithoutPythonDocx(t *testing.T) {
	fx := newReportFixture(t)
	reportFindPython = func(context.Context) (string, error) { return "", report.ErrPythonDocxMissing }
	called := false
	reportCompleterOverride = func(context.Context, string, string, int) (string, error) {
		called = true
		return "", nil
	}
	w := fx.do(t, "GET", "/api/reports/capability", "")
	capab := decodeJSON[map[string]any](t, w)
	if capab["docx"] != false || !strings.Contains(fmt.Sprint(capab["error"]), "python-docx") {
		t.Fatalf("capability = %v", capab)
	}
	w = fx.do(t, "POST", "/api/tasks/"+strconv.FormatInt(fx.taskID, 10)+"/reports", fmt.Sprintf(`{"finding_ids":[%d]}`, fx.fSQLi))
	if w.Code != 202 {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	rep := decodeJSON[db.TaskReport](t, w)
	reportJobs.Wait()
	got, err := fx.pg.GetTaskReport(rep.ID)
	if err != nil || got.Status != db.ReportFailed || !strings.Contains(got.Error, "python-docx is not installed") {
		t.Fatalf("report = %+v %v", got, err)
	}
	if called {
		t.Fatal("the model was called although the renderer is missing")
	}
	if w := fx.do(t, "GET", "/api/reports/"+strconv.FormatInt(rep.ID, 10)+"/download", ""); w.Code != 404 {
		t.Fatalf("download of a failed report = %d", w.Code)
	}
}

func TestReportFileName(t *testing.T) {
	if got := reportFileName("Acme / Portal: Q3", 7, "en"); got != "Acme--Portal-Q3-report-7-en.docx" {
		t.Fatalf("name = %q", got)
	}
	if got := reportFileName("../..", 1, "vi"); got != "task-report-1-vi.docx" {
		t.Fatalf("name = %q", got)
	}
	if got := asciiFilename("渗透-report.docx"); got != "__-report.docx" {
		t.Fatalf("ascii = %q", got)
	}
}
