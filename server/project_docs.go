// Ported from AntiFox (AGPL-3.0), server/project_docs.go

package server

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/projectdocs"
)

// Project knowledge upload (docs/antifox-port.md §3). The operator attaches
// documents (authorization letter, scope, scoring rules, credentials, other)
// in the new-task dialog — staged under a draft id and bound to the task on
// create — or later on the task page. The text is extracted in process
// (projectdocs, pure Go), stored sealed, and injected into planner/worker
// prompts as a capped digest (agent/project_docs.go). Only text is kept, never
// the uploaded file.

const (
	// projectDocMultipartOverhead allows multipart headers and the form fields.
	projectDocMultipartOverhead = 1 << 20
	// projectDocPreviewChars is the preview length returned to the UI.
	projectDocPreviewChars = 240
	// projectDocDraftTTL bounds how long an unbound draft is kept.
	projectDocDraftTTL = 24 * time.Hour
)

var draftIDPattern = regexp.MustCompile(`^draft_[0-9a-f]{24}$`)

func newProjectDocDraftID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "draft_" + hex.EncodeToString(b)
}

// sanitizeProjectDocName keeps a display name from the uploaded file name: base
// name without extension, control characters dropped, at most 120 bytes.
func sanitizeProjectDocName(filename string) string {
	base := filepath.Base(strings.ReplaceAll(filename, "\\", "/"))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	s := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, strings.TrimSpace(base))
	s = strings.TrimSpace(projectdocs.TruncateUTF8(s, 120))
	if s == "" || s == "." || s == ".." {
		s = "document"
	}
	return s
}

// projectDocDTO is the UI shape. Content never leaves the server whole; a short
// preview is returned for every kind but credentials.
func projectDocDTO(d db.ProjectDoc) map[string]any {
	out := map[string]any{
		"id": d.ID, "name": d.Name, "kind": d.Kind, "file_ext": d.FileExt,
		"size_bytes": d.SizeBytes, "chars": d.Chars, "truncated": d.Truncated,
		"extract_note": d.ExtractNote, "created_at": d.CreatedAt, "preview": "",
	}
	if d.TaskID != nil {
		out["task_id"] = *d.TaskID
	}
	if d.Kind != db.ProjectDocKindCredentials && d.Content != "" {
		p := []rune(d.Content)
		if len(p) > projectDocPreviewChars {
			p = p[:projectDocPreviewChars]
		}
		out["preview"] = string(p)
	}
	return out
}

func projectDocDTOs(docs []db.ProjectDoc) []map[string]any {
	out := make([]map[string]any, 0, len(docs))
	for _, d := range docs {
		out = append(out, projectDocDTO(d))
	}
	return out
}

// readProjectDocUpload parses the multipart form (file + kind), extracts the
// text and returns the input to store. It writes the error response itself.
func readProjectDocUpload(w http.ResponseWriter, r *http.Request) (db.ProjectDocInput, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, projectdocs.MaxUploadBytes+projectDocMultipartOverhead)
	if err := r.ParseMultipartForm(projectdocs.MaxUploadBytes + projectDocMultipartOverhead); err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the file exceeds the %d MiB upload limit", projectdocs.MaxUploadBytes>>20))
			return db.ProjectDocInput{}, false
		}
		writeErr(w, 400, "failed to parse the upload: "+err.Error())
		return db.ProjectDocInput{}, false
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	kind := strings.TrimSpace(r.FormValue("kind"))
	if kind == "" {
		kind = projectdocs.KindOther
	}
	if !projectdocs.ValidKind(kind) {
		writeErr(w, 400, "invalid document kind (authorization, scope, scoring, credentials, other)")
		return db.ProjectDocInput{}, false
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "missing file")
		return db.ProjectDocInput{}, false
	}
	defer file.Close()
	ext := projectdocs.Ext(hdr.Filename)
	if !projectdocs.AllowedExt[ext] {
		writeErr(w, 400, projectdocs.ErrUnsupported.Error())
		return db.ProjectDocInput{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(file, projectdocs.MaxUploadBytes+1))
	if err != nil {
		writeErr(w, 400, "failed to read the file")
		return db.ProjectDocInput{}, false
	}
	if len(raw) > projectdocs.MaxUploadBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the file exceeds the %d MiB upload limit", projectdocs.MaxUploadBytes>>20))
		return db.ProjectDocInput{}, false
	}
	res, err := projectdocs.Extract(hdr.Filename, raw)
	if err != nil {
		writeErr(w, 400, err.Error())
		return db.ProjectDocInput{}, false
	}
	return db.ProjectDocInput{
		Name: sanitizeProjectDocName(hdr.Filename), Kind: kind, FileExt: ext,
		SizeBytes: int64(len(raw)), Truncated: res.Truncated, ExtractNote: res.Note,
		Content: res.Text,
	}, true
}

func writeProjectDocStoreErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, db.ErrProjectDocLimit):
		writeErr(w, 400, err.Error())
	case errors.Is(err, db.ErrProjectDocNotFound):
		writeErr(w, 404, err.Error())
	default:
		writeErr(w, 500, err.Error())
	}
}

// ---- drafts (new-task dialog) ----

// POST /api/project-doc-drafts — multipart: file, kind, optional draft_id. The
// first upload omits draft_id and gets one back; later uploads reuse it.
func (s *Server) uploadDraftProjectDoc(w http.ResponseWriter, r *http.Request) {
	in, ok := readProjectDocUpload(w, r)
	if !ok {
		return
	}
	draftID := strings.TrimSpace(r.FormValue("draft_id"))
	if draftID == "" {
		draftID = newProjectDocDraftID()
	} else if !draftIDPattern.MatchString(draftID) {
		writeErr(w, 400, "invalid draft id")
		return
	}
	// Bound the table: drop drafts whose dialog was closed without a task.
	if n, err := s.m.PG().PurgeStaleDraftProjectDocs(projectDocDraftTTL); err != nil {
		log.Printf("[project-docs] purge stale drafts: %v", err)
	} else if n > 0 {
		log.Printf("[project-docs] purged %d stale draft document(s)", n)
	}
	d, err := s.m.PG().AddProjectDoc(db.ProjectDocOwner{DraftID: draftID}, in)
	if err != nil {
		writeProjectDocStoreErr(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"draft_id": draftID, "doc": projectDocDTO(d)})
}

func draftOwner(w http.ResponseWriter, r *http.Request) (db.ProjectDocOwner, bool) {
	id := r.PathValue("draft")
	if !draftIDPattern.MatchString(id) {
		writeErr(w, 400, "invalid draft id")
		return db.ProjectDocOwner{}, false
	}
	return db.ProjectDocOwner{DraftID: id}, true
}

// GET /api/project-doc-drafts/{draft}
func (s *Server) listDraftProjectDocs(w http.ResponseWriter, r *http.Request) {
	owner, ok := draftOwner(w, r)
	if !ok {
		return
	}
	docs, err := s.m.PG().ListProjectDocs(owner)
	if err != nil {
		writeProjectDocStoreErr(w, err)
		return
	}
	writeJSON(w, 200, projectDocDTOs(docs))
}

// DELETE /api/project-doc-drafts/{draft}/{did}
func (s *Server) deleteDraftProjectDoc(w http.ResponseWriter, r *http.Request) {
	owner, ok := draftOwner(w, r)
	if !ok {
		return
	}
	did, err := strconv.ParseInt(r.PathValue("did"), 10, 64)
	if err != nil || did <= 0 {
		writeErr(w, 400, "invalid document id")
		return
	}
	if err := s.m.PG().DeleteProjectDoc(owner, did); err != nil {
		writeProjectDocStoreErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// bindTaskProjectDocs moves a draft's documents onto a created task. A bad
// draft fails the request, like a bad credential entry does.
func (s *Server) bindTaskProjectDocs(w http.ResponseWriter, taskID, draftID string) bool {
	if !draftIDPattern.MatchString(draftID) {
		writeErr(w, 400, "invalid project document draft id")
		return false
	}
	id, err := strconv.ParseInt(taskID, 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, 500, "task id is not numeric")
		return false
	}
	n, err := s.m.PG().BindDraftProjectDocs(draftID, id)
	if err != nil {
		writeProjectDocStoreErr(w, err)
		return false
	}
	if n > 0 {
		log.Printf("[task] #%s: %d project document(s) attached", taskID, n)
	}
	return true
}

// ---- task documents ----

// GET /api/tasks/{id}/project-docs
func (s *Server) listTaskProjectDocs(w http.ResponseWriter, r *http.Request) {
	id, ok := s.taskCredentialTaskID(w, r)
	if !ok {
		return
	}
	docs, err := s.m.PG().ListProjectDocs(db.ProjectDocOwner{TaskID: id})
	if err != nil {
		writeProjectDocStoreErr(w, err)
		return
	}
	writeJSON(w, 200, projectDocDTOs(docs))
}

// POST /api/tasks/{id}/project-docs — multipart: file, kind.
func (s *Server) uploadTaskProjectDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := s.taskCredentialTaskID(w, r)
	if !ok {
		return
	}
	in, ok := readProjectDocUpload(w, r)
	if !ok {
		return
	}
	d, err := s.m.PG().AddProjectDoc(db.ProjectDocOwner{TaskID: id}, in)
	if err != nil {
		writeProjectDocStoreErr(w, err)
		return
	}
	// New input for the planner: wake a waiting task.
	if task, ok := s.m.Task(r.PathValue("id")); ok {
		task.Notify()
	}
	writeJSON(w, 201, projectDocDTO(d))
}

// DELETE /api/tasks/{id}/project-docs/{did}
func (s *Server) deleteTaskProjectDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := s.taskCredentialTaskID(w, r)
	if !ok {
		return
	}
	did, err := strconv.ParseInt(r.PathValue("did"), 10, 64)
	if err != nil || did <= 0 {
		writeErr(w, 400, "invalid document id")
		return
	}
	if err := s.m.PG().DeleteProjectDoc(db.ProjectDocOwner{TaskID: id}, did); err != nil {
		writeProjectDocStoreErr(w, err)
		return
	}
	if task, ok := s.m.Task(r.PathValue("id")); ok {
		task.Notify()
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
