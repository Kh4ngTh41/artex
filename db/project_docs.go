// Ported from AntiFox (AGPL-3.0), db/project_docs.go

package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project docs (docs/antifox-port.md §3): per-task project knowledge
// (authorization letter, scope, scoring rules, credentials) uploaded at task
// creation or later on the task page. Only extracted text is stored, sealed
// with the secret key (colProjectDocContent). During the new-task dialog a doc
// is owned by a draft (task_id NULL, draft_id set); BindDraftProjectDocs moves
// the draft's docs onto the created task.

var colProjectDocContent = secretColumn{"task_project_docs", "content", false, ""}

// Limits per owner (task or draft).
const (
	MaxProjectDocsPerOwner = 20
	// MaxProjectDocTextPerOwner caps the extracted characters of one owner.
	MaxProjectDocTextPerOwner = 1 << 20
)

// ProjectDocKindCredentials is the kind whose content never enters a prompt
// digest (agent tools read it on request).
const ProjectDocKindCredentials = "credentials"

var (
	ErrProjectDocNotFound = errors.New("project document not found")
	ErrProjectDocLimit    = errors.New("project document limit reached")
)

// ProjectDoc is one stored document. Content is the decrypted text; it is
// empty in the list forms that skip it (ListProjectDocMeta).
type ProjectDoc struct {
	ID          int64     `json:"id"`
	TaskID      *int64    `json:"task_id,omitempty"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"`
	FileExt     string    `json:"file_ext"`
	SizeBytes   int64     `json:"size_bytes"`
	Chars       int       `json:"chars"`
	Truncated   bool      `json:"truncated"`
	ExtractNote string    `json:"extract_note,omitempty"`
	Content     string    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
}

// ProjectDocInput is one document to store.
type ProjectDocInput struct {
	Name        string
	Kind        string
	FileExt     string
	SizeBytes   int64
	Truncated   bool
	ExtractNote string
	Content     string
}

// ProjectDocOwner selects a task or a draft; exactly one is set.
type ProjectDocOwner struct {
	TaskID  int64
	DraftID string
}

func (o ProjectDocOwner) where(arg int) (string, any, error) {
	switch {
	case o.TaskID > 0 && o.DraftID == "":
		return fmt.Sprintf("task_id=$%d", arg), o.TaskID, nil
	case o.TaskID <= 0 && strings.TrimSpace(o.DraftID) != "":
		return fmt.Sprintf("task_id IS NULL AND draft_id=$%d", arg), o.DraftID, nil
	}
	return "", nil, errors.New("project document owner: exactly one of task or draft")
}

const projectDocCols = `id, task_id, name, kind, file_ext, size_bytes, chars, truncated, extract_note, created_at`

// AddProjectDoc stores one document for owner, enforcing the per-owner count and
// text limits in the same transaction (the owner's rows are locked first, so two
// concurrent uploads cannot both pass the check).
func (d *DB) AddProjectDoc(owner ProjectDocOwner, in ProjectDocInput) (ProjectDoc, error) {
	where, key, err := owner.where(1)
	if err != nil {
		return ProjectDoc{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Kind == "" {
		in.Kind = "other"
	}
	chars := len([]rune(in.Content))
	sealed, err := sealSecret(colProjectDocContent, in.Content)
	if err != nil {
		return ProjectDoc{}, err
	}
	tx, err := d.Begin()
	if err != nil {
		return ProjectDoc{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	// Serialize writers of this owner: an advisory xact lock keyed by the owner.
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('task_project_docs:' || $1::text))`, fmt.Sprint(key)); err != nil {
		return ProjectDoc{}, err
	}
	var n int
	var total int64
	if err := tx.QueryRow(`SELECT count(*), COALESCE(sum(chars),0) FROM task_project_docs WHERE `+where, key).Scan(&n, &total); err != nil {
		return ProjectDoc{}, err
	}
	if n >= MaxProjectDocsPerOwner {
		return ProjectDoc{}, fmt.Errorf("%w: at most %d documents per task", ErrProjectDocLimit, MaxProjectDocsPerOwner)
	}
	if total+int64(chars) > MaxProjectDocTextPerOwner {
		return ProjectDoc{}, fmt.Errorf("%w: at most %d characters of extracted text per task", ErrProjectDocLimit, MaxProjectDocTextPerOwner)
	}
	var taskID sql.NullInt64
	draftID := ""
	if owner.TaskID > 0 {
		taskID = sql.NullInt64{Int64: owner.TaskID, Valid: true}
	} else {
		draftID = owner.DraftID
	}
	row := tx.QueryRow(`INSERT INTO task_project_docs
		(task_id, draft_id, name, kind, file_ext, size_bytes, chars, truncated, extract_note, content)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING `+projectDocCols,
		taskID, draftID, in.Name, in.Kind, in.FileExt, in.SizeBytes, chars, in.Truncated, in.ExtractNote, sealed)
	p, err := scanProjectDocMeta(row)
	if err != nil {
		return ProjectDoc{}, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectDoc{}, err
	}
	p.Content = in.Content
	return p, nil
}

type projectDocRowScanner interface{ Scan(...any) error }

func scanProjectDocMeta(r projectDocRowScanner, extra ...any) (ProjectDoc, error) {
	var p ProjectDoc
	var taskID sql.NullInt64
	dest := append([]any{&p.ID, &taskID, &p.Name, &p.Kind, &p.FileExt, &p.SizeBytes, &p.Chars, &p.Truncated, &p.ExtractNote, &p.CreatedAt}, extra...)
	if err := r.Scan(dest...); err != nil {
		return p, err
	}
	if taskID.Valid {
		v := taskID.Int64
		p.TaskID = &v
	}
	return p, nil
}

// ListProjectDocs returns owner's documents with decrypted content, in upload order.
func (d *DB) ListProjectDocs(owner ProjectDocOwner) ([]ProjectDoc, error) {
	return d.listProjectDocs(owner, true)
}

// ListProjectDocMeta returns owner's documents without content (no decryption).
func (d *DB) ListProjectDocMeta(owner ProjectDocOwner) ([]ProjectDoc, error) {
	return d.listProjectDocs(owner, false)
}

func (d *DB) listProjectDocs(owner ProjectDocOwner, withContent bool) ([]ProjectDoc, error) {
	where, key, err := owner.where(1)
	if err != nil {
		return nil, err
	}
	cols := projectDocCols
	if withContent {
		cols += ", content"
	}
	rows, err := d.Query(`SELECT `+cols+` FROM task_project_docs WHERE `+where+` ORDER BY id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProjectDoc{}
	for rows.Next() {
		var sealed string
		var extra []any
		if withContent {
			extra = append(extra, &sealed)
		}
		p, err := scanProjectDocMeta(rows, extra...)
		if err != nil {
			return nil, err
		}
		if withContent {
			if p.Content, err = openSecret(colProjectDocContent, sealed); err != nil {
				return nil, err
			}
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetProjectDoc returns one of owner's documents with its decrypted content.
func (d *DB) GetProjectDoc(owner ProjectDocOwner, id int64) (ProjectDoc, error) {
	where, key, err := owner.where(2)
	if err != nil {
		return ProjectDoc{}, err
	}
	var sealed string
	p, err := scanProjectDocMeta(d.QueryRow(`SELECT `+projectDocCols+`, content FROM task_project_docs WHERE id=$1 AND `+where, id, key), &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDoc{}, ErrProjectDocNotFound
	}
	if err != nil {
		return ProjectDoc{}, err
	}
	if p.Content, err = openSecret(colProjectDocContent, sealed); err != nil {
		return ProjectDoc{}, err
	}
	return p, nil
}

// DeleteProjectDoc removes one of owner's documents; the owner scopes the delete
// so a stale request cannot cross tasks or drafts.
func (d *DB) DeleteProjectDoc(owner ProjectDocOwner, id int64) error {
	where, key, err := owner.where(2)
	if err != nil {
		return err
	}
	res, err := d.Exec(`DELETE FROM task_project_docs WHERE id=$1 AND `+where, id, key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrProjectDocNotFound
	}
	return nil
}

// BindDraftProjectDocs moves a draft's documents onto a freshly created task.
// It fails when the task would exceed the per-task limits.
func (d *DB) BindDraftProjectDocs(draftID string, taskID int64) (int, error) {
	if strings.TrimSpace(draftID) == "" {
		return 0, nil
	}
	if taskID <= 0 {
		return 0, errors.New("bind project documents: invalid task id")
	}
	tx, err := d.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	var n int
	var total int64
	if err := tx.QueryRow(`SELECT count(*), COALESCE(sum(chars),0) FROM task_project_docs
		WHERE task_id=$1 OR (task_id IS NULL AND draft_id=$2)`, taskID, draftID).Scan(&n, &total); err != nil {
		return 0, err
	}
	if n > MaxProjectDocsPerOwner || total > MaxProjectDocTextPerOwner {
		return 0, fmt.Errorf("%w: at most %d documents per task", ErrProjectDocLimit, MaxProjectDocsPerOwner)
	}
	res, err := tx.Exec(`UPDATE task_project_docs SET task_id=$1, draft_id=''
		WHERE task_id IS NULL AND draft_id=$2`, taskID, draftID)
	if err != nil {
		return 0, err
	}
	moved, _ := res.RowsAffected()
	return int(moved), tx.Commit()
}

// PurgeStaleDraftProjectDocs deletes draft documents older than age (dialogs
// closed without creating a task).
func (d *DB) PurgeStaleDraftProjectDocs(age time.Duration) (int64, error) {
	res, err := d.Exec(`DELETE FROM task_project_docs
		WHERE task_id IS NULL AND created_at < now() - make_interval(secs => $1)`, age.Seconds())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Thin wrappers on ExplorationStore: the agent ToolSet holds the task's
// exploration store, as for the task credentials.

func (s *ExplorationStore) ProjectDocs(taskID int64) ([]ProjectDoc, error) {
	return s.db.ListProjectDocs(ProjectDocOwner{TaskID: taskID})
}

func (s *ExplorationStore) ProjectDoc(taskID, id int64) (ProjectDoc, error) {
	return s.db.GetProjectDoc(ProjectDocOwner{TaskID: taskID}, id)
}
