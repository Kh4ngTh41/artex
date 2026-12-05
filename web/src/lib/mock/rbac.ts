// Mock demo answers for the users, roles, login audit and self-update API.

import type { AuthAuditEntry, RbacResource, RbacRole, RbacUser, UpdateStatus } from "@/lib/rbac-api";

const resources: RbacResource[] = [
  { name: "dashboard", actions: ["read"] },
  { name: "task", actions: ["read", "write", "delete"] },
  { name: "finding", actions: ["read", "write", "delete"] },
  { name: "traffic", actions: ["read", "write", "delete"] },
  { name: "asset", actions: ["read", "write", "delete"] },
  { name: "credential", actions: ["read", "write"] },
  { name: "workspace", actions: ["read", "write", "delete"] },
  { name: "browser", actions: ["read", "write"] },
  { name: "intercept", actions: ["read", "write"] },
  { name: "notify", actions: ["read", "write"] },
  { name: "agent", actions: ["read", "write"] },
  { name: "skill", actions: ["read", "write", "delete"] },
  { name: "mcp", actions: ["read", "write"] },
  { name: "tool", actions: ["read", "write"] },
  { name: "llm", actions: ["read", "write"] },
  { name: "log", actions: ["read"] },
  { name: "config", actions: ["read", "write"] },
  { name: "rbac", actions: ["read"] },
];

const all = resources.flatMap((r) => r.actions.map((a) => `${r.name}:${a}`));

let roles: RbacRole[] = [
  { id: "admin", name: "Admin", description: "Full access", scope: "all", is_system: true, permissions: all },
  {
    id: "operator",
    name: "Operator",
    description: "Runs tasks; no system configuration",
    scope: "all",
    is_system: true,
    permissions: all.filter((p) => !p.startsWith("rbac:") && !/^(llm|mcp|tool|config):write$/.test(p)),
  },
  {
    id: "viewer",
    name: "Viewer",
    description: "Read-only access to tasks and results",
    scope: "all",
    is_system: true,
    permissions: ["dashboard", "task", "finding", "traffic", "asset", "browser", "intercept", "agent", "skill"].map(
      (r) => `${r}:read`,
    ),
  },
];

let users: RbacUser[] = [
  {
    id: 1,
    username: "ARTEX",
    display_name: "ARTEX",
    source: "local",
    is_break_glass: true,
    created_at: "2026-11-01T08:00:00Z",
    last_login_at: "2026-11-14T03:50:00Z",
    must_change_password: false,
    role_ids: ["admin"],
  },
];

const audit: AuthAuditEntry[] = [
  {
    id: 2,
    created_at: "2026-11-14T03:50:00Z",
    username: "ARTEX",
    actor: "ARTEX",
    action: "login",
    result: "success",
    client_ip: "127.0.0.1",
    message: "",
  },
  {
    id: 1,
    created_at: "2026-11-14T03:49:40Z",
    username: "ARTEX",
    actor: "",
    action: "login",
    result: "failure",
    client_ip: "127.0.0.1",
    message: "bad password",
  },
];

const update: UpdateStatus = {
  enabled: false,
  disabled_reason: "self-update is not available in the demo",
  current_version: "v0.6.0",
  repo: "Kh4ngTh41/artex",
  running: false,
  phase: "",
  progress: 0,
  message: "",
  error: "",
  has_backup: false,
};

let nextUser = 2;
let nextRole = 1;

function mockUsers(m: string, id: string | undefined, b: Record<string, unknown>): unknown {
  if (m === "GET") return { users };
  if (m === "POST") {
    const roleIds = (b.role_ids as string[]) ?? [];
    const user: RbacUser = {
      id: nextUser++,
      username: String(b.username ?? ""),
      display_name: String(b.display_name ?? ""),
      source: "local",
      is_break_glass: false,
      created_at: new Date().toISOString(),
      must_change_password: roleIds.includes("admin"),
      role_ids: roleIds,
    };
    users = [...users, user];
    return { user };
  }
  if (m === "PUT") {
    users = users.map((u) => {
      if (String(u.id) !== id) return u;
      const next = { ...u };
      if (typeof b.display_name === "string") next.display_name = b.display_name;
      if (Array.isArray(b.role_ids)) next.role_ids = b.role_ids as string[];
      if (typeof b.enabled === "boolean") next.disabled_at = b.enabled ? undefined : new Date().toISOString();
      return next;
    });
    return { ok: true };
  }
  if (m === "DELETE") {
    users = users.filter((u) => String(u.id) !== id || u.is_break_glass);
    return { ok: true };
  }
  return undefined;
}

function mockRoles(m: string, id: string | undefined, b: Record<string, unknown>): unknown {
  if (m === "GET") return { roles };
  const input = {
    name: String(b.name ?? ""),
    description: String(b.description ?? ""),
    scope: (b.scope as RbacRole["scope"]) ?? "all",
    permissions: (b.permissions as string[]) ?? [],
  };
  if (m === "POST") {
    const role: RbacRole = { id: `custom-${nextRole++}`, is_system: false, ...input };
    roles = [...roles, role];
    return { role };
  }
  if (m === "PUT") {
    roles = roles.map((r) => (r.id === id && !r.is_system ? { ...r, ...input } : r));
    return { role: roles.find((r) => r.id === id) };
  }
  if (m === "DELETE") {
    roles = roles.filter((r) => r.id !== id || r.is_system);
    return { ok: true };
  }
  return undefined;
}

// mockRbac answers /rbac/* and /update/*; undefined means the path is not one of them.
export function mockRbac(m: string, path: string, seg: string[], b: Record<string, unknown>): unknown {
  if (seg[0] === "update") {
    if (m === "GET" && path === "/update/status") return update;
    throw new Error(update.disabled_reason);
  }
  if (seg[0] !== "rbac") return undefined;
  if (path === "/rbac/me") {
    return {
      username: "ARTEX",
      admin: true,
      must_change_password: false,
      roles: ["admin"],
      permissions: all,
      scope: "all",
    };
  }
  if (path === "/rbac/metadata") return { resources, scopes: ["all", "assigned", "own"], roles };
  if (path === "/rbac/audit") return { entries: audit, total: audit.length };
  if (seg[1] === "users") return mockUsers(m, seg[2], b);
  if (seg[1] === "roles") return mockRoles(m, seg[2], b);
  return undefined;
}
