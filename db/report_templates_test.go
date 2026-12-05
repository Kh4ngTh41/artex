package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

// openReportDB opens a scratch database with every migration applied.
func openReportDB(t *testing.T, suffix string) (string, *DB) {
	t.Helper()
	return openScratch(t, suffix)
}

func TestReportTemplateCRUD(t *testing.T) {
	_, d := openReportDB(t, "report_tpl")
	png := []byte("\x89PNG\r\n\x1a\nfake")
	id, err := d.CreateReportTemplate(&ReportTemplate{
		Name: "  Acme  ", Issuer: "Red Team", ClientName: "Client Co",
		People:      []ReportPerson{{Name: "Ann", Role: "Lead"}, {}, {Contact: "x@y"}},
		CVSSVersion: "4.0", Locale: "zh-TW",
	}, png, "image/png")
	if err != nil {
		t.Fatal(err)
	}
	rt, err := d.GetReportTemplate(id)
	if err != nil || rt == nil {
		t.Fatalf("get: %v %v", rt, err)
	}
	if rt.Name != "Acme" || rt.Issuer != "Red Team" || rt.CVSSVersion != "4.0" || rt.Locale != "zh-TW" || !rt.HasLogo {
		t.Fatalf("template = %+v", rt)
	}
	if len(rt.People) != 2 { // the blank row is dropped
		t.Fatalf("people = %+v, want 2 rows", rt.People)
	}
	logo, mime, err := d.GetReportTemplateLogo(id)
	if err != nil || !bytes.Equal(logo, png) || mime != "image/png" {
		t.Fatalf("logo = %q %q %v", logo, mime, err)
	}

	// Keep leaves the logo; a nil Data drops it.
	rt.Name = "Acme 2"
	if err := d.UpdateReportTemplate(rt, LogoChange{Keep: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.GetReportTemplate(id); got.Name != "Acme 2" || !got.HasLogo {
		t.Fatalf("after keep: %+v", got)
	}
	if err := d.UpdateReportTemplate(rt, LogoChange{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.GetReportTemplate(id); got.HasLogo || got.LogoMime != "" {
		t.Fatalf("after drop: %+v", got)
	}
	if err := d.UpdateReportTemplate(&ReportTemplate{ID: id + 1000, Name: "x"}, LogoChange{Keep: true}); !errors.Is(err, ErrReportTemplateNotFound) {
		t.Fatalf("update missing: %v", err)
	}

	// The CHECK constraints reject a bad locale, CVSS version or blank name.
	if _, err := d.CreateReportTemplate(&ReportTemplate{Name: "bad", Locale: "de"}, nil, ""); err == nil {
		t.Fatal("locale de accepted")
	}
	if _, err := d.CreateReportTemplate(&ReportTemplate{Name: "bad", CVSSVersion: "2.0"}, nil, ""); err == nil {
		t.Fatal("cvss 2.0 accepted")
	}
	if _, err := d.CreateReportTemplate(&ReportTemplate{Name: "  "}, nil, ""); err == nil {
		t.Fatal("blank name accepted")
	}

	list, err := d.ListReportTemplates()
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v %v", list, err)
	}
	if n, err := d.DeleteReportTemplate(id); err != nil || n != 1 {
		t.Fatalf("delete = %d %v", n, err)
	}
	if got, _ := d.GetReportTemplate(id); got != nil {
		t.Fatalf("still there: %+v", got)
	}
}

func TestTaskReportLifecycle(t *testing.T) {
	_, d := openReportDB(t, "task_report")
	task, err := d.CreateTask("report task", "g", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID := task.ID
	tplID, err := d.CreateReportTemplate(&ReportTemplate{Name: "T"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.CreateTaskReport(&TaskReport{
		TaskID: &taskID, TaskName: "report task", TemplateID: &tplID, Title: "Report", Locale: "vi",
		FindingIDs: []int64{3, 1, 2}, UseAI: true,
		Settings: ReportSettings{Issuer: "Red", People: []ReportPerson{{Name: "Ann"}}, CVSSVersion: "3.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != ReportPending || len(r.FindingIDs) != 3 || r.Settings.Issuer != "Red" || r.Locale != "vi" {
		t.Fatalf("created = %+v", r)
	}

	ok, err := d.StartTaskReport(r.ID)
	if err != nil || !ok {
		t.Fatalf("start = %v %v", ok, err)
	}
	if ok, _ := d.StartTaskReport(r.ID); ok {
		t.Fatal("a generating report started twice")
	}
	if name, data, _ := d.GetTaskReportFile(r.ID); data != nil || name != "" {
		t.Fatal("file served before done")
	}
	if err := d.FinishTaskReport(r.ID, "r.docx", nil, nil, nil); err == nil {
		t.Fatal("empty file accepted")
	}
	warn := []ReportWarning{{FindingID: 2, Message: "narrative failed"}}
	if err := d.FinishTaskReport(r.ID, "r.docx", []byte("PK-docx"), json.RawMessage(`{"2":{"title":"x"}}`), warn); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetTaskReport(r.ID)
	if err != nil || got.Status != ReportDone || got.FileSize != 7 || got.FinishedAt == nil || len(got.Warnings) != 1 {
		t.Fatalf("done = %+v %v", got, err)
	}
	if name, data, err := d.GetTaskReportFile(r.ID); err != nil || name != "r.docx" || string(data) != "PK-docx" {
		t.Fatalf("file = %q %q %v", name, data, err)
	}

	// A second report left pending is failed by the startup sweep.
	r2, err := d.CreateTaskReport(&TaskReport{TaskID: &taskID, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := d.FailInterruptedTaskReports(); err != nil || n != 1 {
		t.Fatalf("sweep = %d %v", n, err)
	}
	if got, _ := d.GetTaskReport(r2.ID); got.Status != ReportFailed || got.Error == "" {
		t.Fatalf("swept = %+v", got)
	}

	list, err := d.ListTaskReports(taskID, 0)
	if err != nil || len(list) != 2 || list[0].ID != r2.ID {
		t.Fatalf("list = %v %v", list, err)
	}

	// Deleting the template or the task keeps the report.
	if _, err := d.DeleteReportTemplate(tplID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	got, err = d.GetTaskReport(r.ID)
	if err != nil || got == nil || got.TaskID != nil || got.TemplateID != nil || got.TaskName != "report task" {
		t.Fatalf("after deletes = %+v %v", got, err)
	}
	if n, err := d.DeleteTaskReport(r.ID); err != nil || n != 1 {
		t.Fatalf("delete = %d %v", n, err)
	}
}

// Running 0033 a second time over existing tables and rows is a no-op.
func TestReportTemplatesMigrationRerun(t *testing.T) {
	dsn, d := openReportDB(t, "report_rerun")
	if _, err := d.CreateReportTemplate(&ReportTemplate{Name: "keep"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE version >= 33`); err != nil {
		t.Fatal(err)
	}
	d.Close()
	d2, err := Open(dsn)
	if err != nil {
		t.Fatalf("re-Open: %v", err)
	}
	defer d2.Close()
	list, err := d2.ListReportTemplates()
	if err != nil || len(list) != 1 || list[0].Name != "keep" {
		t.Fatalf("after rerun: %v %v", list, err)
	}
}

func TestParseBigintArray(t *testing.T) {
	got := parseBigintArray("{1,-2, 30,x}")
	if len(got) != 3 || got[0] != 1 || got[1] != -2 || got[2] != 30 {
		t.Fatalf("parse = %v", got)
	}
	if got := parseBigintArray("{}"); len(got) != 0 {
		t.Fatalf("empty = %v", got)
	}
}
