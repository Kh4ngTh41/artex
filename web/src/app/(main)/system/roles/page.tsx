"use client";

// Ported from AntiFox (AGPL-3.0), web/src (roles page).
//
// Roles and their resource × action permission matrix. The system roles
// (admin, operator, viewer) are shown read-only; custom roles can be edited.

import * as React from "react";

import { Plus } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { t } from "@/i18n";
import { type RbacResource, type RbacRole, rbacApi } from "@/lib/rbac-api";

const ACTIONS = ["read", "write", "delete"] as const;

const errText = (err: unknown) => (err instanceof Error ? err.message : String(err));

function resourceLabel(name: string): string {
  const labels: Record<string, string> = {
    dashboard: t("Dashboard"),
    task: t("Tasks"),
    finding: t("Findings"),
    traffic: t("Traffic"),
    asset: t("Assets"),
    credential: t("Credentials"),
    workspace: t("Workspace"),
    browser: t("Browser"),
    intercept: t("Interception"),
    notify: t("Notifications"),
    agent: t("Agents"),
    skill: t("Skills"),
    mcp: t("MCP"),
    tool: t("Tools"),
    llm: t("LLM"),
    log: t("Logs"),
    config: t("System Settings"),
    rbac: t("Users and roles"),
  };
  return labels[name] ?? name;
}

function actionLabel(action: string): string {
  if (action === "read") return t("Read");
  if (action === "write") return t("Write");
  if (action === "delete") return t("Delete");
  return action;
}

function scopeLabel(scope: string): string {
  if (scope === "all") return t("All resources");
  if (scope === "assigned") return t("Assigned resources");
  if (scope === "own") return t("Own resources");
  return scope;
}

type Editing = { mode: "create" } | { mode: "edit"; role: RbacRole } | { mode: "view"; role: RbacRole } | null;

export default function RolesPage() {
  const [roles, setRoles] = React.useState<RbacRole[]>([]);
  const [resources, setResources] = React.useState<RbacResource[]>([]);
  const [scopes, setScopes] = React.useState<string[]>([]);
  const [error, setError] = React.useState("");
  const [editing, setEditing] = React.useState<Editing>(null);

  const load = React.useCallback(() => {
    rbacApi
      .metadata()
      .then((m) => {
        setRoles(m.roles ?? []);
        setResources(m.resources ?? []);
        setScopes(m.scopes ?? []);
        setError("");
      })
      .catch((err) => setError(errText(err)));
  }, []);

  React.useEffect(load, [load]);

  function remove(role: RbacRole) {
    if (!window.confirm(t("Delete role {name}? Users lose the permissions it grants.", { name: role.name }))) return;
    rbacApi
      .deleteRole(role.id)
      .then(() => {
        toast.success(t("Role deleted"));
        load();
      })
      .catch((err) => toast.error(errText(err)));
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pb-6">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-muted-foreground text-sm">
          {t("A user's permissions are the union of its roles. The admin role always has full access.")}
        </p>
        <Button size="sm" onClick={() => setEditing({ mode: "create" })}>
          <Plus className="size-4" />
          {t("New role")}
        </Button>
      </div>
      {error && <p className="text-sm text-destructive">{error}</p>}
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{t("Name")}</TableHead>
            <TableHead>{t("Description")}</TableHead>
            <TableHead>{t("Scope")}</TableHead>
            <TableHead>{t("Permissions")}</TableHead>
            <TableHead className="text-right">{t("Actions")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {roles.map((r) => (
            <TableRow key={r.id}>
              <TableCell>
                <span className="font-medium">{r.name}</span>
                {r.is_system && (
                  <Badge variant="secondary" className="ml-2 px-1.5 py-0 text-[10px]">
                    {t("System")}
                  </Badge>
                )}
              </TableCell>
              <TableCell className="text-muted-foreground text-sm">{r.description}</TableCell>
              <TableCell className="text-sm">{scopeLabel(r.scope)}</TableCell>
              <TableCell className="text-sm">{r.permissions.length}</TableCell>
              <TableCell className="text-right">
                <div className="flex justify-end gap-1">
                  {r.is_system ? (
                    <Button size="sm" variant="ghost" onClick={() => setEditing({ mode: "view", role: r })}>
                      {t("View")}
                    </Button>
                  ) : (
                    <>
                      <Button size="sm" variant="ghost" onClick={() => setEditing({ mode: "edit", role: r })}>
                        {t("Edit")}
                      </Button>
                      <Button size="sm" variant="ghost" className="text-destructive" onClick={() => remove(r)}>
                        {t("Delete")}
                      </Button>
                    </>
                  )}
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>

      <RoleDialog
        editing={editing}
        resources={resources}
        scopes={scopes}
        onClose={() => setEditing(null)}
        onSaved={() => {
          setEditing(null);
          load();
        }}
      />
    </div>
  );
}

function RoleDialog({
  editing,
  resources,
  scopes,
  onClose,
  onSaved,
}: {
  readonly editing: Editing;
  readonly resources: RbacResource[];
  readonly scopes: string[];
  readonly onClose: () => void;
  readonly onSaved: () => void;
}) {
  const [name, setName] = React.useState("");
  const [description, setDescription] = React.useState("");
  const [scope, setScope] = React.useState<RbacRole["scope"]>("all");
  const [perms, setPerms] = React.useState<Set<string>>(new Set());
  const [saving, setSaving] = React.useState(false);

  React.useEffect(() => {
    if (!editing) return;
    const r = editing.mode === "create" ? null : editing.role;
    setName(r?.name ?? "");
    setDescription(r?.description ?? "");
    setScope(r?.scope ?? "all");
    setPerms(new Set(r?.permissions ?? []));
  }, [editing]);

  const readOnly = editing?.mode === "view";

  function toggle(key: string) {
    setPerms((cur) => {
      const next = new Set(cur);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  }

  function save(e: React.FormEvent) {
    e.preventDefault();
    if (!editing || readOnly) return;
    setSaving(true);
    const input = { name: name.trim(), description: description.trim(), scope, permissions: [...perms].sort() };
    const req = editing.mode === "edit" ? rbacApi.updateRole(editing.role.id, input) : rbacApi.createRole(input);
    req
      .then(() => {
        toast.success(t("Role saved"));
        onSaved();
      })
      .catch((err) => toast.error(errText(err)))
      .finally(() => setSaving(false));
  }

  let title = "";
  if (editing?.mode === "create") title = t("New role");
  else if (editing?.mode === "edit") title = t("Edit role");
  else if (editing) title = editing.role.name;

  return (
    <Dialog open={editing !== null} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-2xl">
        <form onSubmit={save} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>
              {readOnly
                ? t("System roles cannot be changed. Create a custom role for a different set of permissions.")
                : t("Write lets a role create and change a resource; delete also needs its own grant.")}
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="grid gap-1.5">
              <Label htmlFor="r-name">{t("Name")}</Label>
              <Input id="r-name" value={name} onChange={(e) => setName(e.target.value)} disabled={readOnly} />
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="r-scope">{t("Scope")}</Label>
              <NativeSelect
                id="r-scope"
                className="w-full"
                value={scope}
                disabled={readOnly}
                onChange={(e) => setScope(e.target.value as RbacRole["scope"])}
              >
                {scopes.map((s) => (
                  <NativeSelectOption key={s} value={s}>
                    {scopeLabel(s)}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
            </div>
            <div className="grid gap-1.5 sm:col-span-2">
              <Label htmlFor="r-desc">{t("Description")}</Label>
              <Input
                id="r-desc"
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                disabled={readOnly}
              />
            </div>
          </div>
          <div className="max-h-[45vh] overflow-y-auto rounded-md border">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("Resource")}</TableHead>
                  {ACTIONS.map((a) => (
                    <TableHead key={a} className="text-center">
                      {actionLabel(a)}
                    </TableHead>
                  ))}
                </TableRow>
              </TableHeader>
              <TableBody>
                {resources.map((res) => (
                  <TableRow key={res.name}>
                    <TableCell className="text-sm">{resourceLabel(res.name)}</TableCell>
                    {ACTIONS.map((a) => {
                      const key = `${res.name}:${a}`;
                      return (
                        <TableCell key={a} className="text-center">
                          {res.actions.includes(a) ? (
                            <Checkbox
                              aria-label={`${resourceLabel(res.name)} ${actionLabel(a)}`}
                              checked={perms.has(key)}
                              disabled={readOnly}
                              onCheckedChange={() => toggle(key)}
                            />
                          ) : (
                            <span className="text-muted-foreground">—</span>
                          )}
                        </TableCell>
                      );
                    })}
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              {readOnly ? t("Close") : t("Cancel")}
            </Button>
            {!readOnly && (
              <Button type="submit" disabled={saving || !name.trim()}>
                {saving ? t("Saving…") : t("Save")}
              </Button>
            )}
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
