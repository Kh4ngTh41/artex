// Ported from AntiFox (AGPL-3.0), web/src (users, roles and update API calls).
//
// Users, roles, login audit and self-update API. Kept apart from api.ts.

import { http } from "@/lib/api";

export interface RbacUser {
  id: number;
  username: string;
  display_name: string;
  email?: string;
  source: string;
  is_break_glass: boolean;
  disabled_at?: string;
  created_at: string;
  last_login_at?: string;
  must_change_password: boolean;
  role_ids: string[];
}

export interface RbacRole {
  id: string;
  name: string;
  description: string;
  scope: "all" | "assigned" | "own";
  is_system: boolean;
  permissions: string[];
}

export interface RbacResource {
  name: string;
  actions: string[];
}

export interface RbacMe {
  username: string;
  admin: boolean;
  must_change_password: boolean;
  roles: string[];
  permissions: string[];
  scope: string;
}

export interface AuthAuditEntry {
  id: number;
  created_at: string;
  user_id?: number;
  username: string;
  actor: string;
  action: string;
  result: "success" | "failure";
  client_ip: string;
  message: string;
}

export interface UpdateStatus {
  enabled: boolean;
  disabled_reason: string;
  current_version: string;
  repo: string;
  running: boolean;
  phase: string;
  progress: number;
  message: string;
  error: string;
  has_backup: boolean;
  latest_version?: string;
  release_notes?: string;
  release_url?: string;
  update_available?: boolean;
  boot?: { pending: boolean; rolled_back: boolean; failed_stage: boolean; detail?: string };
}

const json = (method: string, body?: unknown): RequestInit => ({
  method,
  body: body === undefined ? undefined : JSON.stringify(body),
});

export const rbacApi = {
  me: () => http<RbacMe>("/rbac/me"),
  metadata: () => http<{ resources: RbacResource[]; scopes: string[]; roles: RbacRole[] }>("/rbac/metadata"),
  users: () => http<{ users: RbacUser[] | null }>("/rbac/users").then((r) => r.users ?? []),
  createUser: (input: { username: string; display_name: string; password: string; role_ids: string[] }) =>
    http<{ user: RbacUser }>("/rbac/users", json("POST", input)),
  updateUser: (
    id: number,
    patch: { display_name?: string; enabled?: boolean; role_ids?: string[]; password?: string },
  ) => http<{ ok: boolean }>(`/rbac/users/${id}`, json("PUT", patch)),
  deleteUser: (id: number) => http<{ ok: boolean }>(`/rbac/users/${id}`, json("DELETE")),
  roles: () => http<{ roles: RbacRole[] | null }>("/rbac/roles").then((r) => r.roles ?? []),
  createRole: (input: Omit<RbacRole, "id" | "is_system">) =>
    http<{ role: RbacRole }>("/rbac/roles", json("POST", input)),
  updateRole: (id: string, input: Omit<RbacRole, "id" | "is_system">) =>
    http<{ role: RbacRole }>(`/rbac/roles/${encodeURIComponent(id)}`, json("PUT", input)),
  deleteRole: (id: string) => http<{ ok: boolean }>(`/rbac/roles/${encodeURIComponent(id)}`, json("DELETE")),
  audit: (params: { username?: string; result?: string; limit?: number; offset?: number }) => {
    const sp = new URLSearchParams();
    if (params.username) sp.set("username", params.username);
    if (params.result) sp.set("result", params.result);
    sp.set("limit", String(params.limit ?? 50));
    sp.set("offset", String(params.offset ?? 0));
    return http<{ entries: AuthAuditEntry[] | null; total: number }>(`/rbac/audit?${sp}`).then((r) => ({
      entries: r.entries ?? [],
      total: r.total,
    }));
  },
};

export const updateApi = {
  status: () => http<UpdateStatus>("/update/status"),
  check: () => http<UpdateStatus>("/update/check", json("POST")),
  apply: () => http<UpdateStatus>("/update/apply", json("POST")),
  rollback: () => http<{ ok: boolean }>("/update/rollback", json("POST")),
};
