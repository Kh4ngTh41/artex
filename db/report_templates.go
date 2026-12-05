// Ported from AntiFox (AGPL-3.0), db/report_store.go
package db

// Report templates and generated task reports (migration 0033). Templates are
// the reusable cover/organisation presets (issuer, client, logo, people, CVSS
// version, default language); a task report is one generated .docx for one
// task and a chosen subset of its findings, with the file stored in the row.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Report languages a template or report may use. Each has a full label table in
// the python builder and full Go-side strings (report/docx_i18n.go).
var ReportLocales = []string{"en", "zh-CN", "zh-TW", "vi"}

// ValidReportLocale reports whether l is one of ReportLocales.
func ValidReportLocale(l string) bool {
	for _, v := range ReportLocales {
		if v == l {
			return true
		}
	}
	return false
}

// ValidReportCVSS reports whether v is a CVSS version the narrative scores with.
func ValidReportCVSS(v string) bool { return v == "3.1" || v == "4.0" }

// MaxReportLogoBytes caps a template logo (the table CHECK uses the same bound).
const MaxReportLogoBytes = 2 << 20

// Task report states.
const (
	ReportPending    = "pending"
	ReportGenerating = "generating"
	ReportDone       = "done"
	ReportFailed     = "failed"
)

// ErrReportTemplateNotFound is returned when an update names no template.
var ErrReportTemplateNotFound = errors.New("report template not found")

// ReportPerson is one row of the report's personnel table.
type ReportPerson struct {
	Name    string `json:"name"`
	Role    string `json:"role"`
	Contact string `json:"contact"`
}

// ReportTemplate is a reusable cover/organisation preset. Logo bytes are only
// loaded by GetReportTemplateLogo; lists carry HasLogo.
type ReportTemplate struct {
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	Issuer      string         `json:"issuer"`
	ClientName  string         `json:"client_name"`
	People      []ReportPerson `json:"people"`
	CVSSVersion string         `json:"cvss_version"`
	Locale      string         `json:"locale"`
	HasLogo     bool           `json:"has_logo"`
	LogoMime    string         `json:"logo_mime,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
}

// LogoChange says what an update does to the logo: keep it (Keep), drop it
// (Data nil), or replace it (Data + Mime).
type LogoChange struct {
	Keep bool
	Data []byte
	Mime string
}

const reportTemplateCols = `id, name, issuer, client_name, people::text, cvss_version, locale, logo IS NOT NULL, logo_mime, created_at, updated_at`

func scanReportTemplate(sc interface{ Scan(...any) error }) (*ReportTemplate, error) {
	rt := &ReportTemplate{}
	var people string
	if err := sc.Scan(&rt.ID, &rt.Name, &rt.Issuer, &rt.ClientName, &people, &rt.CVSSVersion, &rt.Locale,
		&rt.HasLogo, &rt.LogoMime, &rt.CreatedAt, &rt.UpdatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(people), &rt.People); err != nil || rt.People == nil {
		rt.People = []ReportPerson{}
	}
	return rt, nil
}

func peopleJSON(p []ReportPerson) string {
	out := make([]ReportPerson, 0, len(p))
	for _, x := range p {
		x.Name, x.Role, x.Contact = strings.TrimSpace(x.Name), strings.TrimSpace(x.Role), strings.TrimSpace(x.Contact)
		if x.Name == "" && x.Role == "" && x.Contact == "" {
			continue
		}
		out = append(out, x)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func logoArgs(data []byte, mime string) (any, string) {
	if len(data) == 0 {
		return nil, ""
	}
	return data, mime
}

// ListReportTemplates returns all templates, newest first.
func (d *DB) ListReportTemplates() ([]*ReportTemplate, error) {
	rows, err := d.Query(`SELECT ` + reportTemplateCols + ` FROM report_templates ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*ReportTemplate{}
	for rows.Next() {
		rt, err := scanReportTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}

// GetReportTemplate returns one template, or nil when there is none.
func (d *DB) GetReportTemplate(id int64) (*ReportTemplate, error) {
	rt, err := scanReportTemplate(d.QueryRow(`SELECT `+reportTemplateCols+` FROM report_templates WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rt, err
}

// GetReportTemplateLogo returns the logo bytes and MIME type; nil data when the
// template has no logo or does not exist.
func (d *DB) GetReportTemplateLogo(id int64) ([]byte, string, error) {
	var data []byte
	var mime string
	err := d.QueryRow(`SELECT logo, logo_mime FROM report_templates WHERE id=$1`, id).Scan(&data, &mime)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	return data, mime, err
}

// CreateReportTemplate inserts a template and returns its id. logo may be nil.
func (d *DB) CreateReportTemplate(rt *ReportTemplate, logo []byte, logoMime string) (int64, error) {
	l, m := logoArgs(logo, logoMime)
	var id int64
	err := d.QueryRow(`INSERT INTO report_templates (name, issuer, client_name, people, cvss_version, locale, logo, logo_mime)
		VALUES ($1,$2,$3,$4::jsonb,$5,$6,$7,$8) RETURNING id`,
		strings.TrimSpace(rt.Name), strings.TrimSpace(rt.Issuer), strings.TrimSpace(rt.ClientName), peopleJSON(rt.People),
		defaultString(rt.CVSSVersion, "3.1"), defaultString(rt.Locale, "en"), l, m).Scan(&id)
	return id, err
}

// UpdateReportTemplate overwrites the template's fields and applies logo.
func (d *DB) UpdateReportTemplate(rt *ReportTemplate, logo LogoChange) error {
	var res sql.Result
	var err error
	args := []any{strings.TrimSpace(rt.Name), strings.TrimSpace(rt.Issuer), strings.TrimSpace(rt.ClientName), peopleJSON(rt.People),
		defaultString(rt.CVSSVersion, "3.1"), defaultString(rt.Locale, "en"), rt.ID}
	if logo.Keep {
		res, err = d.Exec(`UPDATE report_templates SET name=$1, issuer=$2, client_name=$3, people=$4::jsonb,
			cvss_version=$5, locale=$6, updated_at=now() WHERE id=$7`, args...)
	} else {
		l, m := logoArgs(logo.Data, logo.Mime)
		res, err = d.Exec(`UPDATE report_templates SET name=$1, issuer=$2, client_name=$3, people=$4::jsonb,
			cvss_version=$5, locale=$6, logo=$8, logo_mime=$9, updated_at=now() WHERE id=$7`, append(args, l, m)...)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrReportTemplateNotFound
	}
	return nil
}

// DeleteReportTemplate removes a template; reports made from it keep their
// snapshot (template_id becomes NULL). Returns rows affected.
func (d *DB) DeleteReportTemplate(id int64) (int64, error) {
	res, err := d.Exec(`DELETE FROM report_templates WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func defaultString(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return strings.TrimSpace(v)
}

// ReportSettings is the template snapshot a task report was created with, plus
// the per-report cover fields.
type ReportSettings struct {
	Issuer      string         `json:"issuer"`
	ClientName  string         `json:"client_name"`
	ProjectName string         `json:"project_name"`
	Version     string         `json:"version"`
	People      []ReportPerson `json:"people"`
	CVSSVersion string         `json:"cvss_version"`
}

// ReportWarning is one non-fatal problem met while generating (for example a
// finding whose AI narrative failed and fell back to the recorded text).
type ReportWarning struct {
	FindingID int64  `json:"finding_id,omitempty"`
	Message   string `json:"message"`
}

// TaskReport is one generated deliverable. The file bytes are only loaded by
// GetTaskReportFile.
type TaskReport struct {
	ID         int64           `json:"id"`
	TaskID     *int64          `json:"task_id"`
	TaskName   string          `json:"task_name"`
	TemplateID *int64          `json:"template_id"`
	Title      string          `json:"title"`
	Locale     string          `json:"locale"`
	FindingIDs []int64         `json:"finding_ids"`
	UseAI      bool            `json:"use_ai"`
	Settings   ReportSettings  `json:"settings"`
	Status     string          `json:"status"`
	Error      string          `json:"error"`
	Warnings   []ReportWarning `json:"warnings"`
	FileName   string          `json:"file_name"`
	FileSize   int64           `json:"file_size"`
	CreatedAt  time.Time       `json:"created_at"`
	FinishedAt *time.Time      `json:"finished_at"`
}

const taskReportCols = `id, task_id, task_name, template_id, title, locale, finding_ids, use_ai, settings::text,
	status, error, warnings::text, file_name, file_size, created_at, finished_at`

func scanTaskReport(sc interface{ Scan(...any) error }) (*TaskReport, error) {
	r := &TaskReport{}
	var ids, settings, warnings string
	if err := sc.Scan(&r.ID, &r.TaskID, &r.TaskName, &r.TemplateID, &r.Title, &r.Locale, &ids, &r.UseAI, &settings,
		&r.Status, &r.Error, &warnings, &r.FileName, &r.FileSize, &r.CreatedAt, &r.FinishedAt); err != nil {
		return nil, err
	}
	r.FindingIDs = parseBigintArray(ids)
	_ = json.Unmarshal([]byte(settings), &r.Settings)
	if r.Settings.People == nil {
		r.Settings.People = []ReportPerson{}
	}
	if err := json.Unmarshal([]byte(warnings), &r.Warnings); err != nil || r.Warnings == nil {
		r.Warnings = []ReportWarning{}
	}
	return r, nil
}

// parseBigintArray parses PostgreSQL's text form of a bigint[] ("{1,2,3}").
func parseBigintArray(s string) []int64 {
	out := []int64{}
	for _, p := range strings.Split(strings.Trim(strings.TrimSpace(s), "{}"), ",") {
		if v, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// CreateTaskReport inserts a pending report and returns it.
func (d *DB) CreateTaskReport(r *TaskReport) (*TaskReport, error) {
	settings, err := json.Marshal(r.Settings)
	if err != nil {
		return nil, err
	}
	ids := r.FindingIDs
	if ids == nil {
		ids = []int64{}
	}
	return scanTaskReport(d.QueryRow(`INSERT INTO task_reports (task_id, task_name, template_id, title, locale, finding_ids, use_ai, settings, status)
		VALUES ($1,$2,$3,$4,$5,$6::bigint[],$7,$8::jsonb,'pending') RETURNING `+taskReportCols,
		r.TaskID, r.TaskName, r.TemplateID, r.Title, defaultString(r.Locale, "en"), formatBigintArray(ids), r.UseAI, string(settings)))
}

// GetTaskReport returns one report (without the file), or nil.
func (d *DB) GetTaskReport(id int64) (*TaskReport, error) {
	r, err := scanTaskReport(d.QueryRow(`SELECT `+taskReportCols+` FROM task_reports WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

// ListTaskReports returns reports newest first; taskID 0 lists every task.
func (d *DB) ListTaskReports(taskID int64, limit int) ([]*TaskReport, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var rows *sql.Rows
	var err error
	if taskID > 0 {
		rows, err = d.Query(`SELECT `+taskReportCols+` FROM task_reports WHERE task_id=$1 ORDER BY created_at DESC, id DESC LIMIT $2`, taskID, limit)
	} else {
		rows, err = d.Query(`SELECT `+taskReportCols+` FROM task_reports ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*TaskReport{}
	for rows.Next() {
		r, err := scanTaskReport(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// StartTaskReport moves a pending report to generating. false when the report
// is gone or was not pending (so a report is generated at most once).
func (d *DB) StartTaskReport(id int64) (bool, error) {
	res, err := d.Exec(`UPDATE task_reports SET status='generating' WHERE id=$1 AND status='pending'`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

func reportWarningsJSON(w []ReportWarning) string {
	if w == nil {
		w = []ReportWarning{}
	}
	b, _ := json.Marshal(w)
	return string(b)
}

// FinishTaskReport stores the rendered file and marks the report done.
func (d *DB) FinishTaskReport(id int64, fileName string, docx []byte, narratives json.RawMessage, warnings []ReportWarning) error {
	if len(docx) == 0 {
		return errors.New("empty report file")
	}
	if len(narratives) == 0 {
		narratives = json.RawMessage(`{}`)
	}
	_, err := d.Exec(`UPDATE task_reports SET status='done', error='', docx=$2, file_name=$3, file_size=$4,
		narratives=$5::jsonb, warnings=$6::jsonb, finished_at=now() WHERE id=$1`,
		id, docx, fileName, int64(len(docx)), string(narratives), reportWarningsJSON(warnings))
	return err
}

// FailTaskReport marks the report failed with msg.
func (d *DB) FailTaskReport(id int64, msg string, warnings []ReportWarning) error {
	_, err := d.Exec(`UPDATE task_reports SET status='failed', error=$2, warnings=$3::jsonb, finished_at=now() WHERE id=$1`,
		id, utf8Clean(msg), reportWarningsJSON(warnings))
	return err
}

// FailInterruptedTaskReports marks reports left pending/generating by a previous
// process as failed: their generation goroutine is gone. Called at startup.
func (d *DB) FailInterruptedTaskReports() (int64, error) {
	res, err := d.Exec(`UPDATE task_reports SET status='failed', error='generation was interrupted by a server restart', finished_at=now()
		WHERE status IN ('pending','generating')`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GetTaskReportFile returns the rendered file of a done report; nil data when
// the report does not exist or has no file.
func (d *DB) GetTaskReportFile(id int64) (name string, data []byte, err error) {
	err = d.QueryRow(`SELECT file_name, docx FROM task_reports WHERE id=$1 AND status='done'`, id).Scan(&name, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	return name, data, err
}

// DeleteTaskReport removes a report. Returns rows affected.
func (d *DB) DeleteTaskReport(id int64) (int64, error) {
	res, err := d.Exec(`DELETE FROM task_reports WHERE id=$1`, id)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
