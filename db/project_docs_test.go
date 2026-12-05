package db

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestProjectDocsStore(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		SkipPGUnavailable(t, err)
	}
	t.Cleanup(func() { d.Close() })
	task, err := d.CreateTask("project docs store", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	draft := "draft_0123456789abcdef01234567"
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM task_project_docs WHERE draft_id=$1`, draft) })

	// Stage two documents in a draft.
	scope, err := d.AddProjectDoc(ProjectDocOwner{DraftID: draft}, ProjectDocInput{
		Name: "scope", Kind: "scope", FileExt: ".md", SizeBytes: 20, Content: "in scope: app.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	creds, err := d.AddProjectDoc(ProjectDocOwner{DraftID: draft}, ProjectDocInput{
		Name: "accounts", Kind: "credentials", FileExt: ".txt", Content: "admin / CANARY-pass-42",
	})
	if err != nil {
		t.Fatal(err)
	}
	if scope.TaskID != nil || scope.Chars != len([]rune("in scope: app.example.com")) {
		t.Fatalf("draft doc = %+v", scope)
	}

	// Content is sealed at rest, whatever the kind.
	var raw string
	if err := d.QueryRow(`SELECT string_agg(content, '|') FROM task_project_docs WHERE draft_id=$1`, draft).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "CANARY") || strings.Contains(raw, "app.example.com") || !strings.HasPrefix(raw, secretPrefix) {
		t.Fatalf("content must be encrypted at rest, got %q", raw)
	}

	// Wrong owner: a task id cannot read or delete a draft's documents.
	if _, err := d.GetProjectDoc(ProjectDocOwner{TaskID: task.ID}, creds.ID); !errors.Is(err, ErrProjectDocNotFound) {
		t.Fatalf("cross-owner get: %v", err)
	}
	if err := d.DeleteProjectDoc(ProjectDocOwner{DraftID: "draft_ffffffffffffffffffffffff"}, creds.ID); !errors.Is(err, ErrProjectDocNotFound) {
		t.Fatalf("cross-owner delete: %v", err)
	}
	if _, err := d.ListProjectDocs(ProjectDocOwner{}); err == nil {
		t.Fatal("an empty owner must be refused")
	}

	// Bind to the task: the draft empties, the task holds both, decrypted.
	n, err := d.BindDraftProjectDocs(draft, task.ID)
	if err != nil || n != 2 {
		t.Fatalf("bind = %d, %v", n, err)
	}
	if left, _ := d.ListProjectDocMeta(ProjectDocOwner{DraftID: draft}); len(left) != 0 {
		t.Fatalf("draft must be empty after bind, got %d", len(left))
	}
	docs, err := d.Exploration(task.ExplorationID).ProjectDocs(task.ID)
	if err != nil || len(docs) != 2 {
		t.Fatalf("task docs = %v, %v", docs, err)
	}
	if docs[1].Content != "admin / CANARY-pass-42" || docs[1].TaskID == nil || *docs[1].TaskID != task.ID {
		t.Fatalf("bound credentials doc = %+v", docs[1])
	}
	meta, _ := d.ListProjectDocMeta(ProjectDocOwner{TaskID: task.ID})
	if len(meta) != 2 || meta[0].Content != "" {
		t.Fatalf("meta list must skip content: %+v", meta)
	}
	got, err := d.Exploration(task.ExplorationID).ProjectDoc(task.ID, scope.ID)
	if err != nil || got.Content != "in scope: app.example.com" {
		t.Fatalf("get = %+v, %v", got, err)
	}

	// Limits: the per-owner count.
	for i := len(docs); i < MaxProjectDocsPerOwner; i++ {
		if _, err := d.AddProjectDoc(ProjectDocOwner{TaskID: task.ID}, ProjectDocInput{Name: "n", Content: "x"}); err != nil {
			t.Fatalf("doc %d: %v", i, err)
		}
	}
	if _, err := d.AddProjectDoc(ProjectDocOwner{TaskID: task.ID}, ProjectDocInput{Name: "over", Content: "x"}); !errors.Is(err, ErrProjectDocLimit) {
		t.Fatalf("count limit: %v", err)
	}
	// ... and the per-owner text.
	other := "draft_aaaaaaaaaaaaaaaaaaaaaaaa"
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM task_project_docs WHERE draft_id=$1`, other) })
	big := strings.Repeat("a", MaxProjectDocTextPerOwner/2+1)
	if _, err := d.AddProjectDoc(ProjectDocOwner{DraftID: other}, ProjectDocInput{Name: "big", Content: big}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddProjectDoc(ProjectDocOwner{DraftID: other}, ProjectDocInput{Name: "big2", Content: big}); !errors.Is(err, ErrProjectDocLimit) {
		t.Fatalf("text limit: %v", err)
	}

	// The CHECKs: an unknown kind and a blank name are refused by the table.
	if _, err := d.AddProjectDoc(ProjectDocOwner{DraftID: other}, ProjectDocInput{Name: "k", Kind: "secret", Content: "x"}); err == nil {
		t.Fatal("unknown kind must be refused")
	}
	if _, err := d.AddProjectDoc(ProjectDocOwner{DraftID: other}, ProjectDocInput{Name: "  ", Content: "x"}); err == nil {
		t.Fatal("blank name must be refused")
	}

	// Delete scoped to the task.
	if err := d.DeleteProjectDoc(ProjectDocOwner{TaskID: task.ID}, scope.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteProjectDoc(ProjectDocOwner{TaskID: task.ID}, scope.ID); !errors.Is(err, ErrProjectDocNotFound) {
		t.Fatalf("second delete: %v", err)
	}

	// Stale drafts are purged; bound documents are not.
	if _, err := d.Exec(`UPDATE task_project_docs SET created_at = now() - interval '2 days' WHERE draft_id=$1 OR task_id=$2`, other, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PurgeStaleDraftProjectDocs(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	if left, _ := d.ListProjectDocMeta(ProjectDocOwner{DraftID: other}); len(left) != 0 {
		t.Fatalf("stale draft not purged: %d", len(left))
	}
	if kept, _ := d.ListProjectDocMeta(ProjectDocOwner{TaskID: task.ID}); len(kept) != MaxProjectDocsPerOwner-1 {
		t.Fatalf("bound documents must survive the purge, got %d", len(kept))
	}

	// Deleting the task removes its documents.
	if err := d.DeleteTask(task.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	_ = d.QueryRow(`SELECT count(*) FROM task_project_docs WHERE task_id=$1`, task.ID).Scan(&count)
	if count != 0 {
		t.Fatalf("task delete left %d documents", count)
	}
}
