-- Project knowledge documents (docs/antifox-port.md §3, ported from AntiFox
-- task_project_docs): files the operator attaches to a task (authorization
-- letter, scope, scoring rules, credentials, other). Only the extracted text
-- is kept, never the uploaded file.
--
-- content is always sealed with the instance secret key (db/secrets.go, AAD
-- "task_project_docs.content"), whatever the kind: authorization letters and
-- scope documents are client material too, and one rule for the whole column
-- keeps the startup backfill and the key rotation simple. chars and the
-- metadata stay in clear so the list needs no decryption.
--
-- A document belongs either to a task (task_id set) or, while the new-task
-- dialog is open, to a draft (draft_id set, task_id NULL). Creating the task
-- binds the draft's rows to it; unbound drafts are purged after a day.

CREATE TABLE IF NOT EXISTS task_project_docs (
    id             BIGSERIAL PRIMARY KEY,
    task_id        BIGINT REFERENCES tasks(id) ON DELETE CASCADE,
    draft_id       TEXT NOT NULL DEFAULT '',
    name           TEXT NOT NULL
                   CONSTRAINT task_project_docs_name_valid
                   CHECK (btrim(name) <> '' AND length(name) <= 200 AND name !~ '[[:cntrl:]]'),
    kind           TEXT NOT NULL DEFAULT 'other'
                   CONSTRAINT task_project_docs_kind_valid
                   CHECK (kind IN ('authorization', 'scope', 'scoring', 'credentials', 'other')),
    file_ext       TEXT NOT NULL DEFAULT ''
                   CONSTRAINT task_project_docs_file_ext_len CHECK (length(file_ext) <= 16),
    size_bytes     BIGINT NOT NULL DEFAULT 0
                   CONSTRAINT task_project_docs_size_nonneg CHECK (size_bytes >= 0),
    chars          INTEGER NOT NULL DEFAULT 0
                   CONSTRAINT task_project_docs_chars_nonneg CHECK (chars >= 0),
    truncated      BOOLEAN NOT NULL DEFAULT FALSE,
    extract_note   TEXT NOT NULL DEFAULT '',
    content        TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Exactly one owner: a task, or a draft.
    CONSTRAINT task_project_docs_owner
        CHECK ((task_id IS NULL) <> (draft_id = '')),
    CONSTRAINT task_project_docs_draft_id_len CHECK (length(draft_id) <= 64)
);

CREATE INDEX IF NOT EXISTS idx_task_project_docs_task ON task_project_docs (task_id) WHERE task_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_task_project_docs_draft ON task_project_docs (draft_id) WHERE draft_id <> '';
