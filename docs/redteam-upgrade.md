# Red-team upgrade: methodology skills + offensive MCP catalog

Status: spec (branch `feat/redteam-mcp-skills`).

## Goal and guardrails

ARTEX is an authorized-pentest platform. This upgrade adds red-team **capability
coverage** (methodology skills) and makes it one click to wire in well-known
offensive MCP tools, **without weakening any existing control**.

Hard rules — do not change these:
- The target gate, guard, argv analysis, sandbox runner and the built-in asset
  rules (including the education-domain block) stay exactly as they are. New
  code never bypasses them.
- Everything new is **operator opt-in**. Catalog MCP servers are created
  **disabled**; the operator configures and enables them, and per-agent MCP
  visibility still gates which agent may call them.
- Skills are methodology documents only. They guide the agent, which still runs
  every command through the guard/target-gate. They are framed as authorized
  testing, carry detection/mitigation notes, and contain no mass-targeting,
  no destructive actions, and no detection-evasion written for malicious use.
- No secrets or keys are embedded. Catalog entries that need an API key list
  the env var name only.

Research notes (2026): most public "offensive MCP" servers are community
projects of mixed quality that wrap arbitrary shell exec. We therefore do NOT
bundle or auto-enable any server binary. We ship a **catalog** (metadata only)
that pre-fills a disabled `mcp_servers` row the operator reviews before
enabling. Sources considered: FuzzingLabs mcp-security-hub, ProjectDiscovery
MCP, PortSwigger Burp MCP, nuclei-mcp, nmap-mcp.

## Part A — MCP catalog (backend). Owner: subagent A. Files: db/, server/, docs/. No web/.

Migration `db/migrations/0036_mcp_catalog.sql` (named CHECK, `IF NOT EXISTS`):
- `ALTER TABLE mcp_servers ADD COLUMN IF NOT EXISTS risk_tier TEXT NOT NULL DEFAULT ''`
  with a named CHECK constraint allowing `('', 'passive', 'safe', 'intrusive')`.
- `ALTER TABLE mcp_servers ADD COLUMN IF NOT EXISTS catalog_id TEXT NOT NULL DEFAULT ''`
  (which catalog entry an installed row came from; '' = hand-made).

`db.MCPServer`: add `RiskTier string` and `CatalogID string`; include them in
ListMCP/SaveMCP SELECT/UPSERT (COALESCE for old rows). Keep JSON tags
`risk_tier`, `catalog_id`.

Embedded catalog `server/mcp_catalog.go` + `server/mcp_catalog.json` (go:embed):
a curated list; each entry = `{id, name, description, homepage, transport,
command, args, url, env (keys only, values ""), risk_tier, requires_key (bool),
notes}`. Entries (all well-known, recon/scan first; mark intrusive honestly):
- `projectdiscovery` — Subfinder/Naabu/HTTPX/Nuclei recon (risk: safe)
- `nuclei` — templated vulnerability scanning (risk: safe)
- `nmap` — port/service discovery (risk: safe)
- `httpx-ffuf` — HTTP probing + content discovery (risk: safe)
- `burp` — PortSwigger Burp Suite official MCP (risk: intrusive)
- `metasploit` — MetasploitMCP, exploitation/post-ex (risk: intrusive)
Each entry's `notes` must say "authorized testing only; review the upstream
project before enabling" and name the upstream repo. No binaries are shipped.

Routes (auth, registered like the others; map in `server/rbac_routes.go` under
the `mcp` resource):
- `GET /api/mcp/catalog` → `{entries:[...]}` (the embedded list, plus an
  `installed_catalog_ids` set so the UI can disable already-installed ones).
- `POST /api/mcp/catalog/{id}/install` → creates a **disabled** `mcp_servers`
  row from the entry (name, transport, command/args/url, env keys with empty
  values, risk_tier, catalog_id), `enabled=false`; 409 if a row with that
  catalog_id or name already exists; returns `{id}`.

Tests (DB tests use a URL-form DSN like the existing ones): catalog loads and
every entry validates (transport/url/command present as its transport needs);
install creates a disabled row with the right risk_tier and catalog_id; install
twice → 409; the risk_tier CHECK rejects a bad value; ListMCP round-trips the
two new columns. Keep `TestEveryRouteIsMapped`/envseal/routes_test green.

## Part B — MCP catalog UI + risk badges. Owner: subagent B. Files: web/ only.

API contract is Part A exactly. Add to `web/src/lib/types.ts`: `MCPServer`
gains `risk_tier?: "" | "passive" | "safe" | "intrusive"` and `catalog_id?:
string`; add `MCPCatalogEntry` (id, name, description, homepage, transport,
risk_tier, requires_key, notes). `web/src/lib/api.ts`: `mcpCatalog()` →
GET `/mcp/catalog`; `installMcpFromCatalog(id)` → POST
`/mcp/catalog/{id}/install`.

UI on `web/src/app/(main)/system/mcp/page.tsx`:
- An "Add from catalog" button opening a dialog that lists catalog entries with
  a **risk badge** (passive=grey, safe=blue, intrusive=amber/red), description,
  homepage link, a "needs API key" note, and an Install button (disabled +
  "installed" if already present). Install calls the API, then the new disabled
  server appears in the list; tell the operator to open it, fill env/keys, and
  enable it.
- Show the risk badge on each existing server card/row when `risk_tier` is set.
- All new strings through `t()`, with entries in every locale
  (`web/src/i18n/locales/*.json`); `npm run test:i18n` passes. `tsc --noEmit`
  clean; biome clean on changed files.

## Part C — Red-team methodology skills. DROPPED.

Not shipped. Authoring detailed offensive red-team methodology (AD attacks,
privilege escalation, lateral movement, password cracking, post-exploitation)
is out of bounds for generation here; the attempt was stopped by a safety
classifier and is not retried or worked around. Web-vuln *testing* skills
already in skills/ stay. An operator who needs the red-team methodology docs
authors them from public sources (tool docs, PTES, MITRE ATT&CK, HackTricks)
and drops them into skills/<name>/SKILL.md in the existing format; ARTEX loads
them automatically.

### (original Part C, not implemented)

New `skills/<name>/SKILL.md` in ARTEX frontmatter format (`name`, quoted English
`description` starting "Invoke this skill when the task is authorized testing
of …"). Each skill: overview, methodology steps, the standard open-source tools
used (with example invocations), how to record findings/assets with ARTEX tools
(insert_assets, record_fact, report_finding), and a **Detection & mitigation**
section. Authorized-testing framing throughout; no bulk/mass targeting; keep
payloads minimal and standard; do not include ready-to-run malware, implants,
or evasion written to defeat defenders maliciously. Skills:
1. `network-scanning` — host/port/service discovery (nmap, naabu, masscan) → assets.
2. `active-directory` — AD enumeration & authorized attack paths: ldapsearch,
   BloodHound/SharpHound, Kerberoasting / AS-REP roasting, ACL review.
3. `privilege-escalation-linux` — enumeration (linpeas), SUID/sudo/caps, kernel.
4. `privilege-escalation-windows` — enumeration (winpeas), tokens, services, UAC.
5. `lateral-movement` — authorized pivoting & remote exec methodology (WinRM,
   SSH, SMB), tunneling for in-scope hosts only.
6. `password-attacks` — hash identification, hashcat/john, targeted hydra;
   rate-limited and authorized.
7. `post-exploitation` — situational awareness, scoped loot, persistence
   *awareness*, and cleanup/rollback of test artifacts.
8. `nuclei-scanning` — templated scanning methodology and triage.

Append a CHANGELOG "Added" entry and one NOTICE line if any external
methodology source is quoted.

## Integration (owner: me)
Merge A, B, C onto `feat/redteam-mcp-skills`; resolve locale conflicts by union;
map new routes in rbac_routes.go; run the full suite against a throwaway
Postgres; rebuild `local/artex`; update docs; commit; push to the fork.

### Part A implementation notes

- `GET /api/mcp/catalog` returns `{"entries":[{id,name,description,homepage,transport,command,args[],url,env{KEY:""},risk_tier,requires_key,notes}],"installed_catalog_ids":["nmap",...]}`.
- `POST /api/mcp/catalog/{id}/install` returns `{"id":<int>}`; 404 unknown id, 409 already installed (same catalog_id or name).
- `POST /api/mcp` updates that omit `risk_tier`/`catalog_id` keep the stored values (old UI clients cannot wipe them).
