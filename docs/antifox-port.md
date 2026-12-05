# Porting AntiFox features into ARTEX

Status: spec (branch `feat/claude-code-worker`).

AntiFox (github.com/AntiFox-AI/antifox, AGPL-3.0, same licence as ARTEX) is a
fork of ARTEX v0.1.1. The two code bases have diverged too far for a git
merge (AntiFox has its own `engine/`, ARTEX runs on norma), so each feature is
ported by hand onto ARTEX's current code. Ported files carry a short header
line "Ported from AntiFox (AGPL-3.0), <path>" and `NOTICE`/README credits
AntiFox.

Already present in ARTEX, not ported: the MCP clients (`mcphttp`, stdio,
`mcpbridge`), per-agent MCP visibility, ScopeSentry sync, companies, the
traffic recorder, finding↔traffic linking, LLM session header, egress proxy,
llmpool, enrich, guard/intercept (all larger in ARTEX).

## Common rules

- Migrations are numbered up front so parallel work does not collide:
  `0032_project_docs.sql`, `0033_report_templates.sql`, `0034_rbac.sql`,
  `0035_mcp_stats.sql`. Named CHECK constraints, `IF NOT EXISTS`.
- UI strings through `t()`, with entries in every locale under
  `web/src/i18n/locales/` (`npm run test:i18n` passes). Chinese text from
  AntiFox is translated to English for the source strings.
- No regression of the sandbox model (`ARTEX_SANDBOX=required`): new server
  code that runs tools or files goes through the existing runner/guard paths;
  new secrets go into `secretEnv` (server/env_scrub.go).
- New routes are registered the way `server/routes_test.go` expects and are
  behind auth.
- Go tests for every new package/route; build only explicit package paths
  (`go build ./...` trips on root-owned data dirs).

## 1. Testing skills

Copy AntiFox's methodology skills that ARTEX lacks into `skills/`:
sql-injection, xss, ssrf, idor, xxe, csrf, file-upload, deserialization,
command-injection, ldap-injection, xpath-injection, business-logic,
api-security-testing (merge with ARTEX `api-security` if overlapping),
cloud-security-audit, container-security, mobile-app-security,
network-penetration, vulnerability-assessment, secure-code-review,
security-automation, incident-response. Skip ones ARTEX already has
(api-recon, playwright-cli, scopesentry) and non-testing ones
(security-awareness-training, report-generation goes with §2). Frontmatter in
ARTEX's skill format; descriptions in English; skill loader tests pass.

## 2. Docx report

AntiFox `report/` (aigen, build, docx, md, reporti18n, defaults, pybuilder,
skillcontent/skillseed) + `skills/report-generation`: AI narrative per
finding, rendered by python-docx into a deliverable `.docx` (cover, TOC, page
numbers, per-finding attribute table and structured reproduction), languages
en / zh-CN / zh-TW (plus vi if cheap). Report templates (issuer, logo, people,
CVSS) and per-task report generation with a chosen finding subset
(`0033_report_templates.sql`). Reuse ARTEX's existing `report/` and finding
data (reproduction steps, evidence, traffic links) instead of AntiFox's
tables. python3 + python-docx: add to Dockerfile; on the host the feature
reports a clear error if python-docx is missing. UI: report management page.

## 3. Project knowledge upload

AntiFox `db/project_docs.go`, `server/project_docs.go`, `knowledge/extract.go`:
when creating a task the user uploads documents (authorization, scope,
scoring rules, credentials; md/txt/csv/json/yaml/docx/pdf), text is extracted
and injected into the task context (planner/worker prompts), size-capped.
`0032_project_docs.sql`. Credentials documents are stored encrypted with the
existing secret key. Optional vector search is out of scope unless ARTEX
already has an embedding store.

## 4. RBAC and self-update

RBAC (AntiFox `db/rbac.go`, `server/rbac.go`, `server/rbac_enforce.go`): roles
with a permission matrix (resource × action), system roles (admin, operator,
viewer), resource-scoped grants, login audit, forced password change on first
admin login. Build on ARTEX's `0029_users.sql` tables (users, sessions) and
move login onto them; the existing ARTEX account becomes the first admin user
so current logins keep working. `0034_rbac.sql`. UI: users/roles pages.

Self-update (AntiFox `selfupdate/`, `server/update.go`): check and install a
release from GitHub (SHA256 check, atomic swap, rollback), exit 75 for the
supervisor to restart. Repo from `ARTEX_UPDATE_REPO` (default
`Kh4ngTh41/artex`); disabled when running in Docker (pull the image instead).

## 5. MCP stats

AntiFox `db/mcp_stats.go`: per (server, tool, agent) call counter with last
call time, bumped best-effort whenever an agent runs an MCP tool;
`GET /api/mcp/stats`; shown on the MCP page (calls per server, per tool, per
agent). `0035_mcp_stats.sql`.
