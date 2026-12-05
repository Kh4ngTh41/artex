package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/projectdocs"
)

func TestSanitizeProjectDocName(t *testing.T) {
	for in, want := range map[string]string{
		"scope.md":                        "scope",
		"../../etc/passwd.txt":            "passwd",
		`C:\Users\x\letter.docx`:          "letter",
		"a\x00b\x1fc.pdf":                 "abc",
		".md":                             "document",
		strings.Repeat("é", 100) + ".txt": strings.Repeat("é", 60),
	} {
		if got := sanitizeProjectDocName(in); got != want {
			t.Errorf("sanitize(%q) = %q, want %q", in, got, want)
		}
	}
}

// Project documents: staged in a draft, bound on task create, then listed,
// added and deleted on the task; credentials keep their content server-side.
func TestProjectDocsRoutes(t *testing.T) {
	s, _, request := trafficEvidenceServer(t)
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	upload := func(path string, fields map[string]string, filename string, content []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		for k, v := range fields {
			_ = mw.WriteField(k, v)
		}
		if filename != "" {
			fw, _ := mw.CreateFormFile("file", filename)
			_, _ = fw.Write(content)
		}
		_ = mw.Close()
		r := httptest.NewRequest("POST", path, &body)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	type docDTO struct {
		ID      int64  `json:"id"`
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Chars   int    `json:"chars"`
		Preview string `json:"preview"`
	}

	// Unauthenticated uploads are refused.
	{
		r := httptest.NewRequest("POST", "/api/project-doc-drafts", strings.NewReader(""))
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated upload: HTTP %d", w.Code)
		}
	}

	// Draft: the first upload creates the draft id, the second reuses it.
	resp := upload("/api/project-doc-drafts", map[string]string{"kind": "scope"}, "scope.md", []byte("In scope: app.example.com\nOut: admin.example.com"))
	if resp.Code != http.StatusCreated {
		t.Fatalf("draft upload: HTTP %d %s", resp.Code, resp.Body.String())
	}
	var first struct {
		DraftID string `json:"draft_id"`
		Doc     docDTO `json:"doc"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &first); err != nil || !draftIDPattern.MatchString(first.DraftID) {
		t.Fatalf("bad draft response %s", resp.Body.String())
	}
	t.Cleanup(func() { _, _ = s.m.PG().Exec(`DELETE FROM task_project_docs WHERE draft_id=$1`, first.DraftID) })
	if first.Doc.Name != "scope" || first.Doc.Kind != "scope" || !strings.Contains(first.Doc.Preview, "app.example.com") {
		t.Fatalf("draft doc = %+v", first.Doc)
	}
	resp = upload("/api/project-doc-drafts", map[string]string{"kind": "credentials", "draft_id": first.DraftID}, "accounts.txt", []byte("admin / CANARY-route-secret"))
	if resp.Code != http.StatusCreated {
		t.Fatalf("second draft upload: HTTP %d %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), "CANARY") {
		t.Fatal("a credentials document's content must not be returned")
	}

	// Refusals: bad kind, bad extension, bad draft id, missing file, empty text.
	for name, c := range map[string]struct {
		fields   map[string]string
		filename string
		content  string
	}{
		"kind":     {map[string]string{"kind": "secret"}, "a.txt", "x"},
		"ext":      {map[string]string{"kind": "other"}, "a.exe", "x"},
		"draft":    {map[string]string{"draft_id": "../x"}, "a.txt", "x"},
		"nofile":   {map[string]string{"kind": "other"}, "", ""},
		"emptytxt": {map[string]string{"kind": "other"}, "a.txt", "  \n"},
	} {
		if r := upload("/api/project-doc-drafts", c.fields, c.filename, []byte(c.content)); r.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d %s", name, r.Code, r.Body.String())
		}
	}
	// The size limit.
	if r := upload("/api/project-doc-drafts", nil, "big.txt", bytes.Repeat([]byte("a"), projectdocs.MaxUploadBytes+1)); r.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized: want 413, got %d %s", r.Code, r.Body.String())
	}

	// List and delete in the draft.
	resp = request("GET", "/api/project-doc-drafts/"+first.DraftID, "")
	var drafts []docDTO
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &drafts) != nil || len(drafts) != 2 {
		t.Fatalf("draft list: HTTP %d %s", resp.Code, resp.Body.String())
	}
	if drafts[1].Kind != "credentials" || drafts[1].Preview != "" {
		t.Fatalf("credentials preview must be empty: %+v", drafts[1])
	}
	resp = upload("/api/project-doc-drafts", map[string]string{"draft_id": first.DraftID}, "drop.txt", []byte("to delete"))
	var dropped struct {
		Doc docDTO `json:"doc"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &dropped)
	if r := request("DELETE", fmt.Sprintf("/api/project-doc-drafts/%s/%d", first.DraftID, dropped.Doc.ID), ""); r.Code != 200 {
		t.Fatalf("draft delete: HTTP %d %s", r.Code, r.Body.String())
	}
	if r := request("DELETE", fmt.Sprintf("/api/project-doc-drafts/%s/%d", first.DraftID, dropped.Doc.ID), ""); r.Code != 404 {
		t.Fatalf("second draft delete: want 404, got %d", r.Code)
	}

	// Task create binds the draft.
	resp = request("POST", "/api/tasks", fmt.Sprintf(`{
		"description": "project docs route test",
		"goal": "Verify project document handling against the lab target at http://127.0.0.1:9/v1 and record the outcome.",
		"project_doc_draft_id": %q
	}`, first.DraftID))
	if resp.Code != http.StatusCreated {
		t.Fatalf("create: HTTP %d %s", resp.Code, resp.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(resp.Body.Bytes(), &created)
	taskID, _ := strconv.ParseInt(created.ID, 10, 64)
	t.Cleanup(func() {
		_ = s.m.pg.DeleteTask(taskID)
		_, _ = s.m.PG().Exec(`DELETE FROM tasks WHERE description = 'project docs route test'`)
		_, _ = s.m.PG().Exec(`DELETE FROM explorations WHERE description = 'project docs route test'`)
		_, _ = s.m.PG().Exec(`DELETE FROM assets WHERE type = 'ip' AND ip = '127.0.0.1'`)
	})
	base := "/api/tasks/" + created.ID + "/project-docs"
	resp = request("GET", base, "")
	var taskDocs []docDTO
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &taskDocs) != nil || len(taskDocs) != 2 {
		t.Fatalf("task list after bind: HTTP %d %s", resp.Code, resp.Body.String())
	}
	if strings.Contains(resp.Body.String(), "CANARY") {
		t.Fatal("task list leaked credentials content")
	}
	if r := request("GET", "/api/project-doc-drafts/"+first.DraftID, ""); strings.TrimSpace(r.Body.String()) != "[]" {
		t.Fatalf("draft must be empty after bind: %s", r.Body.String())
	}

	// A docx added later on the task page.
	resp = upload(base, map[string]string{"kind": "authorization"}, "Letter.docx", minimalDOCX(t, "Authorized until 2027"))
	if resp.Code != http.StatusCreated {
		t.Fatalf("task upload: HTTP %d %s", resp.Code, resp.Body.String())
	}
	var added docDTO
	_ = json.Unmarshal(resp.Body.Bytes(), &added)
	if added.Kind != "authorization" || added.Preview != "Authorized until 2027" {
		t.Fatalf("docx doc = %+v", added)
	}
	if r := request("DELETE", fmt.Sprintf("%s/%d", base, added.ID), ""); r.Code != 200 {
		t.Fatalf("task delete: HTTP %d", r.Code)
	}
	// Another task's document id does not cross over; a bad id is 400.
	if r := request("DELETE", base+"/999999999", ""); r.Code != 404 {
		t.Fatalf("foreign delete: want 404, got %d", r.Code)
	}
	if r := request("DELETE", base+"/x", ""); r.Code != 400 {
		t.Fatalf("bad id: want 400, got %d", r.Code)
	}
	if r := request("GET", "/api/tasks/999999999/project-docs", ""); r.Code != 404 {
		t.Fatalf("unknown task: want 404, got %d", r.Code)
	}

	// A malformed draft id on create is refused.
	resp = request("POST", "/api/tasks", `{"description": "project docs route test", "goal": "Verify project document handling against the lab target at http://127.0.0.1:9/v1 and record the outcome.", "project_doc_draft_id": "nope"}`)
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("bad draft on create: want 400, got %d", resp.Code)
	}
}

func minimalDOCX(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(w, `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>%s</w:t></w:r></w:p></w:body></w:document>`, text)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
