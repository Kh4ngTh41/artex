"use client";

// Ported from AntiFox (AGPL-3.0), web/src (users page).
//
// Accounts, their roles and the login audit. Admin only: the API answers 403
// to everyone else, and the page then shows the server's message.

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
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { t } from "@/i18n";
import { formatShortDateTime } from "@/lib/format";
import { type AuthAuditEntry, type RbacRole, type RbacUser, rbacApi } from "@/lib/rbac-api";

const AUDIT_PAGE = 50;

const errText = (err: unknown) => (err instanceof Error ? err.message : String(err));

type Editing = { mode: "create" } | { mode: "edit"; user: RbacUser } | null;

export default function UsersPage() {
  const [users, setUsers] = React.useState<RbacUser[]>([]);
  const [roles, setRoles] = React.useState<RbacRole[]>([]);
  const [error, setError] = React.useState("");
  const [editing, setEditing] = React.useState<Editing>(null);

  const load = React.useCallback(() => {
    Promise.all([rbacApi.users(), rbacApi.roles()])
      .then(([u, r]) => {
        setUsers(u);
        setRoles(r);
        setError("");
      })
      .catch((err) => setError(errText(err)));
  }, []);

  React.useEffect(load, [load]);

  const roleName = (id: string) => roles.find((r) => r.id === id)?.name ?? id;

  function toggleEnabled(u: RbacUser) {
    rbacApi
      .updateUser(u.id, { enabled: Boolean(u.disabled_at) })
      .then(() => {
        toast.success(u.disabled_at ? t("User enabled") : t("User disabled"));
        load();
      })
      .catch((err) => toast.error(errText(err)));
  }

  function remove(u: RbacUser) {
    if (!window.confirm(t("Delete user {username}? This cannot be undone.", { username: u.username }))) return;
    rbacApi
      .deleteUser(u.id)
      .then(() => {
        toast.success(t("User deleted"));
        load();
      })
      .catch((err) => toast.error(errText(err)));
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pb-6">
      <Tabs defaultValue="users">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <TabsList>
            <TabsTrigger value="users">{t("Users")}</TabsTrigger>
            <TabsTrigger value="audit">{t("Login audit")}</TabsTrigger>
          </TabsList>
          <Button size="sm" onClick={() => setEditing({ mode: "create" })}>
            <Plus className="size-4" />
            {t("New user")}
          </Button>
        </div>

        <TabsContent value="users" className="mt-4">
          {error && <p className="text-sm text-destructive">{error}</p>}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("Username")}</TableHead>
                <TableHead>{t("Display name")}</TableHead>
                <TableHead>{t("Roles")}</TableHead>
                <TableHead>{t("Status")}</TableHead>
                <TableHead>{t("Last sign-in")}</TableHead>
                <TableHead className="text-right">{t("Actions")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {users.map((u) => (
                <TableRow key={u.id}>
                  <TableCell className="font-mono">
                    {u.username}
                    {u.is_break_glass && (
                      <Badge variant="outline" className="ml-2 px-1.5 py-0 text-[10px]">
                        {t("Built-in")}
                      </Badge>
                    )}
                  </TableCell>
                  <TableCell>{u.display_name}</TableCell>
                  <TableCell>
                    <div className="flex flex-wrap gap-1">
                      {u.role_ids.map((id) => (
                        <Badge key={id} variant="secondary" className="px-1.5 py-0 text-[10px]">
                          {roleName(id)}
                        </Badge>
                      ))}
                    </div>
                  </TableCell>
                  <TableCell>
                    <UserStatus user={u} />
                  </TableCell>
                  <TableCell className="text-muted-foreground text-xs">
                    {formatShortDateTime(u.last_login_at, { year: true, empty: "—" })}
                  </TableCell>
                  <TableCell className="text-right">
                    <div className="flex justify-end gap-1">
                      <Button size="sm" variant="ghost" onClick={() => setEditing({ mode: "edit", user: u })}>
                        {t("Edit")}
                      </Button>
                      <Button size="sm" variant="ghost" onClick={() => toggleEnabled(u)}>
                        {u.disabled_at ? t("Enable") : t("Disable")}
                      </Button>
                      {!u.is_break_glass && (
                        <Button size="sm" variant="ghost" className="text-destructive" onClick={() => remove(u)}>
                          {t("Delete")}
                        </Button>
                      )}
                    </div>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TabsContent>

        <TabsContent value="audit" className="mt-4">
          <AuditLog />
        </TabsContent>
      </Tabs>

      <UserDialog
        editing={editing}
        roles={roles}
        onClose={() => setEditing(null)}
        onSaved={() => {
          setEditing(null);
          load();
        }}
      />
    </div>
  );
}

function UserStatus({ user }: { readonly user: RbacUser }) {
  if (user.disabled_at) return <Badge variant="destructive">{t("Disabled")}</Badge>;
  if (user.must_change_password) return <Badge variant="outline">{t("Must change password")}</Badge>;
  return <Badge variant="secondary">{t("Active")}</Badge>;
}

function UserDialog({
  editing,
  roles,
  onClose,
  onSaved,
}: {
  readonly editing: Editing;
  readonly roles: RbacRole[];
  readonly onClose: () => void;
  readonly onSaved: () => void;
}) {
  const [username, setUsername] = React.useState("");
  const [displayName, setDisplayName] = React.useState("");
  const [password, setPassword] = React.useState("");
  const [roleIds, setRoleIds] = React.useState<string[]>([]);
  const [saving, setSaving] = React.useState(false);

  React.useEffect(() => {
    if (!editing) return;
    const u = editing.mode === "edit" ? editing.user : null;
    setUsername(u?.username ?? "");
    setDisplayName(u?.display_name ?? "");
    setPassword("");
    setRoleIds(u?.role_ids ?? ["viewer"]);
  }, [editing]);

  const creating = editing?.mode === "create";

  function toggleRole(id: string) {
    setRoleIds((cur) => (cur.includes(id) ? cur.filter((r) => r !== id) : [...cur, id]));
  }

  function save(e: React.FormEvent) {
    e.preventDefault();
    if (!editing) return;
    setSaving(true);
    const req =
      editing.mode === "create"
        ? rbacApi.createUser({
            username: username.trim(),
            display_name: displayName.trim(),
            password,
            role_ids: roleIds,
          })
        : rbacApi.updateUser(editing.user.id, {
            display_name: displayName.trim(),
            role_ids: roleIds,
            ...(password ? { password } : {}),
          });
    req
      .then(() => {
        toast.success(creating ? t("User created") : t("User saved"));
        onSaved();
      })
      .catch((err) => toast.error(errText(err)))
      .finally(() => setSaving(false));
  }

  return (
    <Dialog open={editing !== null} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="sm:max-w-md">
        <form onSubmit={save} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{creating ? t("New user") : t("Edit user")}</DialogTitle>
            <DialogDescription>
              {creating
                ? t("A new user with the admin role must change the password at the first sign-in.")
                : t("Leave the password empty to keep it. A new password ends the user's sessions.")}
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-1.5">
            <Label htmlFor="u-name">{t("Username")}</Label>
            <Input
              id="u-name"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              disabled={!creating}
              autoComplete="off"
              spellCheck={false}
            />
          </div>
          <div className="grid gap-1.5">
            <Label htmlFor="u-display">{t("Display name")}</Label>
            <Input id="u-display" value={displayName} onChange={(e) => setDisplayName(e.target.value)} />
          </div>
          <div className="grid gap-1.5">
            <Label htmlFor="u-pass">{creating ? t("Password") : t("New password")}</Label>
            <Input
              id="u-pass"
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              autoComplete="new-password"
            />
          </div>
          <div className="grid gap-2">
            <Label>{t("Roles")}</Label>
            {roles.map((r) => (
              <div key={r.id} className="flex items-start gap-2 text-sm">
                <Checkbox
                  id={`u-role-${r.id}`}
                  checked={roleIds.includes(r.id)}
                  onCheckedChange={() => toggleRole(r.id)}
                  className="mt-0.5"
                />
                <Label htmlFor={`u-role-${r.id}`} className="grid gap-0.5 font-normal">
                  <span>{r.name}</span>
                  {r.description && <span className="text-muted-foreground text-xs">{r.description}</span>}
                </Label>
              </div>
            ))}
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose}>
              {t("Cancel")}
            </Button>
            <Button type="submit" disabled={saving || !username.trim() || (creating && !password)}>
              {saving ? t("Saving…") : t("Save")}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

function AuditLog() {
  const [entries, setEntries] = React.useState<AuthAuditEntry[]>([]);
  const [total, setTotal] = React.useState(0);
  const [offset, setOffset] = React.useState(0);
  const [username, setUsername] = React.useState("");
  const [result, setResult] = React.useState("");
  const [error, setError] = React.useState("");

  React.useEffect(() => {
    rbacApi
      .audit({ username: username.trim(), result, limit: AUDIT_PAGE, offset })
      .then((r) => {
        setEntries(r.entries);
        setTotal(r.total);
        setError("");
      })
      .catch((err) => setError(errText(err)));
  }, [username, result, offset]);

  return (
    <div className="grid gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <Input
          className="h-8 w-56"
          placeholder={t("Filter by username")}
          value={username}
          onChange={(e) => {
            setUsername(e.target.value);
            setOffset(0);
          }}
        />
        <NativeSelect
          size="sm"
          aria-label={t("Result")}
          value={result}
          onChange={(e) => {
            setResult(e.target.value);
            setOffset(0);
          }}
        >
          <NativeSelectOption value="">{t("All results")}</NativeSelectOption>
          <NativeSelectOption value="success">{t("Success")}</NativeSelectOption>
          <NativeSelectOption value="failure">{t("Failure")}</NativeSelectOption>
        </NativeSelect>
      </div>
      {error && <p className="text-sm text-destructive">{error}</p>}
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{t("Time")}</TableHead>
            <TableHead>{t("Username")}</TableHead>
            <TableHead>{t("Action")}</TableHead>
            <TableHead>{t("Result")}</TableHead>
            <TableHead>{t("By")}</TableHead>
            <TableHead>{t("Client IP")}</TableHead>
            <TableHead>{t("Details")}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {entries.map((e) => (
            <TableRow key={e.id}>
              <TableCell className="text-muted-foreground text-xs whitespace-nowrap">
                {formatShortDateTime(e.created_at, { year: true })}
              </TableCell>
              <TableCell className="font-mono">{e.username}</TableCell>
              <TableCell className="font-mono text-xs">{e.action}</TableCell>
              <TableCell>
                <Badge variant={e.result === "success" ? "secondary" : "destructive"}>
                  {e.result === "success" ? t("Success") : t("Failure")}
                </Badge>
              </TableCell>
              <TableCell className="font-mono text-xs">{e.actor}</TableCell>
              <TableCell className="font-mono text-xs">{e.client_ip}</TableCell>
              <TableCell className="text-muted-foreground text-xs">{e.message}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <div className="flex items-center justify-end gap-2 text-sm">
        <span className="text-muted-foreground">
          {t("{from}–{to} of {total}", {
            from: total === 0 ? 0 : offset + 1,
            to: Math.min(offset + AUDIT_PAGE, total),
            total,
          })}
        </span>
        <Button
          size="sm"
          variant="outline"
          disabled={offset === 0}
          onClick={() => setOffset(Math.max(0, offset - AUDIT_PAGE))}
        >
          {t("Previous")}
        </Button>
        <Button
          size="sm"
          variant="outline"
          disabled={offset + AUDIT_PAGE >= total}
          onClick={() => setOffset(offset + AUDIT_PAGE)}
        >
          {t("Next")}
        </Button>
      </div>
    </div>
  );
}
