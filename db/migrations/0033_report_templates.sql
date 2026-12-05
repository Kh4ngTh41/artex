-- Ported from AntiFox (AGPL-3.0), db/report_store.go
-- Deliverable .docx reports (docs/antifox-port.md §2), on ARTEX's own finding
-- data rather than AntiFox's tables.
--
-- report_templates holds the reusable cover/organisation settings: who issues
-- the report, the default client, the logo, the people listed in the
-- personnel table, the CVSS version the narrative scores with and the default
-- report language.
--
-- task_reports is one generated deliverable for one task and a chosen subset
-- of its findings (findings.id). The template is snapshotted into settings
-- when the report is created, so editing or deleting the template later does
-- not change a report already produced. The rendered file is kept in the row
-- (docx), so download needs no file on disk and survives a data-dir move.
-- task_id is SET NULL on task deletion: a delivered report outlives the task;
-- task_name keeps its label.
--
-- Every statement is re-runnable (IF NOT EXISTS, named constraints dropped
-- before they are added), so running the file again over existing tables is a
-- no-op.

CREATE TABLE IF NOT EXISTS report_templates (
    id           BIGSERIAL PRIMARY KEY,
    name         TEXT NOT NULL,
    issuer       TEXT NOT NULL DEFAULT '',
    client_name  TEXT NOT NULL DEFAULT '',
    logo         BYTEA,
    logo_mime    TEXT NOT NULL DEFAULT '',
    people       JSONB NOT NULL DEFAULT '[]'::jsonb,
    cvss_version TEXT NOT NULL DEFAULT '3.1',
    locale       TEXT NOT NULL DEFAULT 'en',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE report_templates DROP CONSTRAINT IF EXISTS report_templates_name_valid;
ALTER TABLE report_templates ADD CONSTRAINT report_templates_name_valid
    CHECK (btrim(name) <> '' AND length(name) <= 200);
ALTER TABLE report_templates DROP CONSTRAINT IF EXISTS report_templates_logo_valid;
ALTER TABLE report_templates ADD CONSTRAINT report_templates_logo_valid
    CHECK ((logo IS NULL AND logo_mime = '')
        OR (logo IS NOT NULL AND logo_mime IN ('image/png', 'image/jpeg')
            AND octet_length(logo) <= 2097152));
ALTER TABLE report_templates DROP CONSTRAINT IF EXISTS report_templates_people_array;
ALTER TABLE report_templates ADD CONSTRAINT report_templates_people_array
    CHECK (jsonb_typeof(people) = 'array');
ALTER TABLE report_templates DROP CONSTRAINT IF EXISTS report_templates_cvss_valid;
ALTER TABLE report_templates ADD CONSTRAINT report_templates_cvss_valid
    CHECK (cvss_version IN ('3.1', '4.0'));
ALTER TABLE report_templates DROP CONSTRAINT IF EXISTS report_templates_locale_valid;
ALTER TABLE report_templates ADD CONSTRAINT report_templates_locale_valid
    CHECK (locale IN ('en', 'zh-CN', 'zh-TW', 'vi'));

CREATE TABLE IF NOT EXISTS task_reports (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    task_name   TEXT NOT NULL DEFAULT '',
    template_id BIGINT REFERENCES report_templates(id) ON DELETE SET NULL,
    title       TEXT NOT NULL DEFAULT '',
    locale      TEXT NOT NULL DEFAULT 'en',
    finding_ids BIGINT[] NOT NULL DEFAULT '{}',
    use_ai      BOOLEAN NOT NULL DEFAULT TRUE,
    settings    JSONB NOT NULL DEFAULT '{}'::jsonb,
    status      TEXT NOT NULL DEFAULT 'pending',
    error       TEXT NOT NULL DEFAULT '',
    warnings    JSONB NOT NULL DEFAULT '[]'::jsonb,
    narratives  JSONB NOT NULL DEFAULT '{}'::jsonb,
    docx        BYTEA,
    file_name   TEXT NOT NULL DEFAULT '',
    file_size   BIGINT NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ
);

ALTER TABLE task_reports DROP CONSTRAINT IF EXISTS task_reports_status_valid;
ALTER TABLE task_reports ADD CONSTRAINT task_reports_status_valid
    CHECK (status IN ('pending', 'generating', 'done', 'failed'));
ALTER TABLE task_reports DROP CONSTRAINT IF EXISTS task_reports_locale_valid;
ALTER TABLE task_reports ADD CONSTRAINT task_reports_locale_valid
    CHECK (locale IN ('en', 'zh-CN', 'zh-TW', 'vi'));
ALTER TABLE task_reports DROP CONSTRAINT IF EXISTS task_reports_settings_object;
ALTER TABLE task_reports ADD CONSTRAINT task_reports_settings_object
    CHECK (jsonb_typeof(settings) = 'object');
ALTER TABLE task_reports DROP CONSTRAINT IF EXISTS task_reports_warnings_array;
ALTER TABLE task_reports ADD CONSTRAINT task_reports_warnings_array
    CHECK (jsonb_typeof(warnings) = 'array');
ALTER TABLE task_reports DROP CONSTRAINT IF EXISTS task_reports_narratives_object;
ALTER TABLE task_reports ADD CONSTRAINT task_reports_narratives_object
    CHECK (jsonb_typeof(narratives) = 'object');
ALTER TABLE task_reports DROP CONSTRAINT IF EXISTS task_reports_done_has_file;
ALTER TABLE task_reports ADD CONSTRAINT task_reports_done_has_file
    CHECK (status <> 'done' OR docx IS NOT NULL);

CREATE INDEX IF NOT EXISTS task_reports_task_created_idx ON task_reports (task_id, created_at DESC);
CREATE INDEX IF NOT EXISTS task_reports_created_idx ON task_reports (created_at DESC);
