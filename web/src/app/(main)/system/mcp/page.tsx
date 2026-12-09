"use client";

import * as React from "react";

import { ExternalLinkIcon, LibraryBigIcon, PlusIcon, RefreshCwIcon, ServerIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { intlLocale, t } from "@/i18n";
import { api } from "@/lib/api";
import type { MCPCatalogEntry, MCPServer, MCPStat } from "@/lib/types";

import { type FormState, initialMCPPageState, type MCPEditorTab, mcpPageReducer } from "./_state/mcp-page.reducer";

const RISK_CLASS: Record<string, string> = {
  passive: "border-transparent bg-muted text-muted-foreground",
  safe: "border-transparent bg-blue-500/15 text-blue-700 dark:text-blue-300",
  intrusive: "border-transparent bg-amber-500/20 text-amber-800 dark:bg-red-500/20 dark:text-red-300",
};

function riskLabel(tier: string): string {
  if (tier === "passive") return t("Passive");
  if (tier === "safe") return t("Safe");
  if (tier === "intrusive") return t("Intrusive");
  return tier;
}

function RiskBadge({ tier }: { tier?: string }) {
  if (!tier) return null;
  return (
    <Badge variant="outline" className={`font-normal ${RISK_CLASS[tier] ?? ""}`} title={t("Risk tier")}>
      {riskLabel(tier)}
    </Badge>
  );
}

export default function MCPPage() {
  const [state, dispatch] = React.useReducer(mcpPageReducer, initialMCPPageState);
  const { servers, agents, visibility } = state;

  const { open, editing, tab, form } = state.editor; // editing null = add mode
  const saving = state.requests.save.pending;
  const { items: tools, loading: toolsLoading } = state.tools;
  const refreshing = state.requests.refresh.pending;

  const [catalogOpen, setCatalogOpen] = React.useState(false);
  const [catalog, setCatalog] = React.useState<MCPCatalogEntry[]>([]);
  const [installedIds, setInstalledIds] = React.useState<string[]>([]);
  const [catalogLoading, setCatalogLoading] = React.useState(false);
  const [installing, setInstalling] = React.useState<string | null>(null);
  const [justInstalled, setJustInstalled] = React.useState<string | null>(null);

  const [stats, setStats] = React.useState<Record<string, MCPStat>>({});

  const load = React.useCallback(() => {
    api
      .mcpStats()
      .then((list) => setStats(Object.fromEntries(list.map((st) => [st.server_name, st]))))
      .catch((error) => console.error("Failed to load MCP usage stats:", error));
    api
      .agents()
      .then((agents) => dispatch({ type: "agentsLoaded", agents }))
      .catch((error) => console.error("Failed to load agents for MCP server visibility:", error));
    api
      .mcpServers()
      .then((ss) => {
        dispatch({ type: "serversLoaded", servers: ss });
        ss.forEach((s) => {
          void api
            .resourceVisibility("mcp", s.id)
            .then((ids) => dispatch({ type: "visibilityLoaded", serverId: s.id, agentIds: ids }))
            .catch((error) => console.error(`Failed to load visibility for MCP server ${s.id}:`, error));
        });
      })
      .catch((error) => console.error("Failed to load MCP servers:", error));
  }, []);
  React.useEffect(() => {
    load();
  }, [load]);

  function setF(patch: Partial<FormState>) {
    dispatch({ type: "formFieldChanged", patch });
  }

  function parseEnv(text: string): Record<string, string> {
    const out: Record<string, string> = {};
    for (const line of text.split("\n")) {
      const trimmed = line.trim();
      if (!trimmed) continue;
      const idx = trimmed.indexOf("=");
      if (idx > 0) {
        const key = trimmed.slice(0, idx).trim();
        if (key) out[key] = trimmed.slice(idx + 1).trim();
      }
    }
    return out;
  }
  function envToText(env: Record<string, string> | undefined): string {
    return Object.entries(env ?? {})
      .map(([k, v]) => `${k}=${v}`)
      .join("\n");
  }

  async function openCatalog() {
    setCatalogOpen(true);
    setJustInstalled(null);
    setCatalogLoading(true);
    try {
      const res = await api.mcpCatalog();
      setCatalog(res.entries);
      setInstalledIds(res.installed_catalog_ids);
    } catch (e) {
      toast.error(t("Failed to load catalog: {error}", { error: (e as Error).message }));
    } finally {
      setCatalogLoading(false);
    }
  }

  async function installEntry(entry: MCPCatalogEntry) {
    setInstalling(entry.id);
    try {
      await api.installMcpFromCatalog(entry.id);
      setInstalledIds((ids) => (ids.includes(entry.id) ? ids : [...ids, entry.id]));
      setJustInstalled(entry.name);
      toast.success(t("Installed: {name}", { name: entry.name }));
      load();
    } catch (e) {
      toast.error(t("Install failed: {error}", { error: (e as Error).message }));
    } finally {
      setInstalling(null);
    }
  }

  function openAdd() {
    dispatch({ type: "newServerOpened" });
  }

  function openEdit(s: MCPServer) {
    dispatch({
      type: "editServerOpened",
      server: s,
      form: {
        name: s.name,
        transport: s.transport,
        command: s.command ?? "",
        args: (s.args ?? []).join(" "),
        url: s.url ?? "",
        env: envToText(s.env),
        insecure: s.insecure ?? false,
        timeoutSeconds: s.timeout_seconds ? String(s.timeout_seconds) : "",
      },
    });
    void loadTools(s.id);
  }

  async function loadTools(id: number) {
    dispatch({ type: "list/loadStarted" });
    try {
      dispatch({ type: "list/loaded", items: await api.mcpTools(id) });
    } catch {
      dispatch({ type: "list/loaded", items: [] });
    } finally {
      dispatch({ type: "list/loadFinished" });
    }
  }

  async function saveForm() {
    if (!form.name.trim()) {
      toast.error(t("Please fill in the name"));
      return;
    }
    if (form.transport === "stdio" && !form.command.trim()) {
      toast.error(t("Please fill in the command"));
      return;
    }
    if (form.transport !== "stdio" && !form.url.trim()) {
      toast.error(t("Please fill in the remote URL"));
      return;
    }
    dispatch({ type: "request/started", key: "save" });
    try {
      const base =
        form.transport !== "stdio"
          ? {
              transport: form.transport,
              url: form.url.trim(),
              command: "",
              args: [] as string[],
              env: parseEnv(form.env), // in remote mode env holds request headers
              insecure: form.insecure,
              ...(Number.isFinite(Number(form.timeoutSeconds)) && Number(form.timeoutSeconds) > 0
                ? { timeout_seconds: Number(form.timeoutSeconds) }
                : {}),
            }
          : {
              transport: "stdio" as const,
              command: form.command.trim(),
              args: form.args.trim() ? form.args.trim().split(/\s+/) : [],
              env: parseEnv(form.env),
              insecure: false,
            };
      await api.saveMcpServer({
        ...(editing ? { id: editing.id } : {}),
        name: form.name.trim(),
        enabled: editing ? editing.enabled : true,
        ...base,
      });
      toast.success(editing ? t("Saved") : t("MCP server added"));
      if (!editing) dispatch({ type: "editorChanged", patch: { open: false } });
      load();
    } catch (e) {
      toast.error(t("Save failed: {error}", { error: (e as Error).message }));
    } finally {
      dispatch({ type: "request/finished", key: "save" });
    }
  }

  async function refreshTools() {
    if (!editing) return;
    dispatch({ type: "request/started", key: "refresh" });
    try {
      const found = await api.refreshMcpServer(editing.id);
      dispatch({ type: "list/loaded", items: found });
      toast.success(t("Found {count} tools", { count: found.length }));
      load();
    } catch (e) {
      toast.error(t("Refresh failed: {error}", { error: (e as Error).message }));
    } finally {
      dispatch({ type: "request/finished", key: "refresh" });
    }
  }

  async function removeServer(s: MCPServer) {
    try {
      await api.deleteMcpServer(s.id);
      toast.success(t("Deleted: {name}", { name: s.name }));
      dispatch({ type: "editorChanged", patch: { open: false } });
      load();
    } catch (e) {
      toast.error(t("Delete failed: {error}", { error: (e as Error).message }));
    }
  }

  async function toggleEnabled(s: MCPServer) {
    try {
      await api.saveMcpServer({ ...s, enabled: !s.enabled });
      load();
    } catch (e) {
      toast.error(t("Operation failed: {error}", { error: (e as Error).message }));
    }
  }

  async function toggleVisibility(serverId: number, agentId: string, agentName: string) {
    const on = (visibility[serverId] ?? []).includes(agentId);
    try {
      await api.toggleVisibility(agentId, "mcp", serverId, !on);
      toast.success(
        on
          ? t('Revoked visibility from "{agent}"', { agent: agentName })
          : t('Granted visibility to "{agent}"', { agent: agentName }),
      );
      load();
    } catch (e) {
      toast.error(t("Operation failed: {error}", { error: (e as Error).message }));
    }
  }

  function renderForm() {
    return (
      <div className="grid gap-4 py-4">
        <div className="grid gap-2">
          <Label>{t("Transport")}</Label>
          <div className="flex gap-2">
            <Button
              type="button"
              variant={form.transport === "stdio" ? "default" : "outline"}
              onClick={() => setF({ transport: "stdio" })}
            >
              {t("stdio (local)")}
            </Button>
            <Button
              type="button"
              variant={form.transport === "http" ? "default" : "outline"}
              onClick={() => setF({ transport: "http" })}
            >
              {t("http (remote)")}
            </Button>
            <Button
              type="button"
              variant={form.transport === "sse" ? "default" : "outline"}
              onClick={() => setF({ transport: "sse" })}
            >
              {t("sse (legacy)")}
            </Button>
          </div>
        </div>
        <div className="grid gap-2">
          <Label htmlFor="m-name">{t("Name")}</Label>
          <Input
            id="m-name"
            placeholder="filesystem"
            value={form.name}
            onChange={(e) => setF({ name: e.target.value })}
          />
        </div>
        {form.transport === "stdio" ? (
          <>
            <div className="grid gap-2">
              <Label htmlFor="m-cmd">{t("Command")}</Label>
              <Input
                id="m-cmd"
                className="font-mono"
                placeholder="npx"
                value={form.command}
                onChange={(e) => setF({ command: e.target.value })}
              />
            </div>
            <div className="grid gap-2">
              <Label htmlFor="m-args">{t("Arguments (space-separated)")}</Label>
              <Input
                id="m-args"
                className="font-mono"
                placeholder="-y @modelcontextprotocol/server-filesystem /data"
                value={form.args}
                onChange={(e) => setF({ args: e.target.value })}
              />
            </div>
          </>
        ) : (
          <div className="grid gap-2">
            <Label htmlFor="m-url">{t("Remote URL")}</Label>
            <Input
              id="m-url"
              className="font-mono"
              placeholder="https://mcp.example.com/mcp"
              value={form.url}
              onChange={(e) => setF({ url: e.target.value })}
            />
            <div className="flex items-center gap-2 text-sm">
              <Checkbox
                aria-label={t("Skip TLS certificate verification (self-signed certs)")}
                checked={form.insecure}
                onCheckedChange={(v) => setF({ insecure: v === true })}
              />
              {t("Skip TLS certificate verification (self-signed certs)")}
            </div>
            <Label htmlFor="m-timeout">{t("Request timeout (seconds, default 120)")}</Label>
            <Input
              id="m-timeout"
              type="number"
              min={5}
              placeholder="120"
              value={form.timeoutSeconds}
              onChange={(e) => setF({ timeoutSeconds: e.target.value })}
            />
          </div>
        )}
        <div className="grid gap-2">
          <Label htmlFor="m-env">
            {form.transport !== "stdio"
              ? t("Request headers (one KEY=VALUE per line, e.g. Authorization=Bearer xxx)")
              : t("Environment variables (one KEY=VALUE per line)")}
          </Label>
          <Textarea
            id="m-env"
            className="font-mono"
            placeholder={form.transport !== "stdio" ? "Authorization=Bearer xxxx" : "API_KEY=xxxx\nFOO=bar"}
            value={form.env}
            onChange={(e) => setF({ env: e.target.value })}
          />
        </div>
      </div>
    );
  }

  function renderUsage(serverName: string) {
    const st = stats[serverName];
    const rows = (counts: Record<string, number>) => Object.entries(counts).sort((a, b) => b[1] - a[1]);
    const section = (title: string, counts: Record<string, number>) => (
      <div className="grid gap-1">
        <span className="text-muted-foreground text-xs">{title}</span>
        <div className="flex flex-col divide-y">
          {rows(counts).map(([name, n]) => (
            <div key={name} className="flex items-center justify-between py-1.5 text-sm">
              <code className="font-mono">{name}</code>
              <span className="text-muted-foreground tabular-nums">{n.toLocaleString(intlLocale)}</span>
            </div>
          ))}
        </div>
      </div>
    );
    if (!st || st.calls === 0) {
      return <p className="text-muted-foreground py-4 text-sm">{t("No calls recorded yet")}</p>;
    }
    return (
      <div className="flex flex-col gap-4 py-4">
        <p className="text-muted-foreground text-sm">
          {t("{count} calls · last call {time}", {
            count: st.calls.toLocaleString(intlLocale),
            time: st.last_at ? new Date(st.last_at).toLocaleString(intlLocale) : "",
          })}
        </p>
        {section(t("Calls per tool"), st.by_tool)}
        {Object.keys(st.by_agent).length > 0 && section(t("Calls per agent"), st.by_agent)}
      </div>
    );
  }

  function renderTools() {
    return (
      <div className="flex flex-col gap-3 py-4">
        <div className="flex items-center justify-between">
          <span className="text-muted-foreground text-sm">{t("{count} tools", { count: tools.length })}</span>
          <Button size="sm" variant="outline" disabled={refreshing} onClick={refreshTools}>
            <RefreshCwIcon className={refreshing ? "animate-spin" : ""} /> {t("Refresh")}
          </Button>
        </div>
        {toolsLoading ? (
          <p className="text-muted-foreground text-sm">{t("Loading…")}</p>
        ) : tools.length === 0 ? (
          <p className="text-muted-foreground text-sm">{t("No tools discovered yet; click refresh to fetch again.")}</p>
        ) : (
          <div className="flex flex-col divide-y">
            {tools.map((tool) => (
              <div key={tool.name} className="py-2.5">
                <code className="font-mono text-sm">{tool.name}</code>
                {tool.description && (
                  <p className="text-muted-foreground mt-0.5 text-xs leading-relaxed">{tool.description}</p>
                )}
              </div>
            ))}
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">MCP</h1>
        <p className="text-muted-foreground text-sm">{t("External MCP tool servers · visibility granted per agent")}</p>
      </div>

      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <button
          type="button"
          onClick={openAdd}
          className="text-foreground/70 border-foreground/70 hover:bg-muted/60 hover:shadow-sm flex min-h-[116px] flex-col items-center justify-center gap-2 rounded-xl border border-dashed transition"
        >
          <PlusIcon className="size-6" />
          <span className="text-sm">{t("Add MCP")}</span>
        </button>
        <button
          type="button"
          onClick={() => void openCatalog()}
          className="text-foreground/70 border-foreground/70 hover:bg-muted/60 hover:shadow-sm flex min-h-[116px] flex-col items-center justify-center gap-2 rounded-xl border border-dashed transition"
        >
          <LibraryBigIcon className="size-6" />
          <span className="text-sm">{t("Add from catalog")}</span>
        </button>

        {servers.map((s) => (
          <Card
            key={s.id}
            onClick={(e) => {
              if (e.target instanceof Element && e.target.closest("[data-card-click-ignore]")) return;
              openEdit(s);
            }}
            className="hover:border-primary/60 cursor-pointer gap-3 transition hover:shadow-sm"
          >
            <CardHeader>
              <div className="flex items-center gap-2">
                <ServerIcon className="text-muted-foreground size-4 shrink-0" />
                <CardTitle className="truncate text-base">{s.name}</CardTitle>
                <Badge variant="outline" className="uppercase" lang="en">
                  {s.transport}
                </Badge>
                <RiskBadge tier={s.risk_tier} />
                {s.last_connect_ok === false ? (
                  <Badge
                    variant="destructive"
                    className="max-w-55 truncate font-normal"
                    title={s.last_connect_err ?? t("connect failed")}
                  >
                    {t("down: {error}", {
                      error: s.last_connect_err ? s.last_connect_err.slice(0, 60) : t("connect failed"),
                    })}
                  </Badge>
                ) : s.last_connect_ok === true ? (
                  <Badge variant="secondary" className="font-normal">
                    {t("ok {time}", {
                      time: s.last_connect_at ? new Date(s.last_connect_at).toLocaleTimeString(intlLocale) : "",
                    })}
                  </Badge>
                ) : (
                  <Badge variant="outline" className="text-muted-foreground font-normal">
                    {t("not connected yet")}
                  </Badge>
                )}
                <div className="ml-auto flex items-center gap-2" data-card-click-ignore>
                  <Switch checked={s.enabled} onCheckedChange={() => toggleEnabled(s)} aria-label={t("Enable")} />
                  <Button size="icon" variant="outline" aria-label={t("Delete")} onClick={() => removeServer(s)}>
                    <Trash2Icon className="text-destructive" />
                  </Button>
                </div>
              </div>
            </CardHeader>
            <CardContent className="grid gap-3">
              <p className="text-muted-foreground text-sm">
                {s.tools && s.tools.length > 0
                  ? t("{count} tools", { count: s.tools.length })
                  : t("No tools discovered yet")}
              </p>
              <p className="text-muted-foreground text-xs">
                {stats[s.name]?.calls
                  ? t("{count} calls · last call {time}", {
                      count: stats[s.name].calls.toLocaleString(intlLocale),
                      time: stats[s.name].last_at
                        ? new Date(stats[s.name].last_at as string).toLocaleString(intlLocale)
                        : "",
                    })
                  : t("No calls recorded yet")}
              </p>
              <div className="grid gap-2" data-card-click-ignore>
                <span className="text-muted-foreground text-xs">{t("Visibility (granted per agent)")}</span>
                <div className="flex flex-wrap gap-x-4 gap-y-2">
                  {agents.map((a) => (
                    <div key={a.key} className="flex items-center gap-2 text-sm">
                      <Checkbox
                        aria-label={a.name}
                        checked={(visibility[s.id] ?? []).includes(a.id)}
                        onCheckedChange={() => toggleVisibility(s.id, a.id, a.name)}
                      />
                      {a.name}
                    </div>
                  ))}
                </div>
              </div>
            </CardContent>
          </Card>
        ))}
      </div>

      <Dialog open={catalogOpen} onOpenChange={setCatalogOpen}>
        <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{t("Add from catalog")}</DialogTitle>
            <DialogDescription>
              {t("Pre-configured MCP servers. Installed servers start disabled until you review and enable them.")}
            </DialogDescription>
          </DialogHeader>
          {justInstalled && (
            <p className="bg-muted rounded-md p-3 text-sm" role="status">
              {t("{name} was added disabled. Open it, fill in its environment variables or API keys, then enable it.", {
                name: justInstalled,
              })}
            </p>
          )}
          {catalogLoading ? (
            <p className="text-muted-foreground text-sm">{t("Loading…")}</p>
          ) : catalog.length === 0 ? (
            <p className="text-muted-foreground text-sm">{t("No catalog entries available")}</p>
          ) : (
            <div className="flex flex-col divide-y">
              {catalog.map((entry) => {
                const installed = installedIds.includes(entry.id);
                return (
                  <div key={entry.id} className="flex items-start gap-3 py-3">
                    <div className="grid min-w-0 flex-1 gap-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="font-medium">{entry.name}</span>
                        <Badge variant="outline" className="uppercase" lang="en">
                          {entry.transport}
                        </Badge>
                        <RiskBadge tier={entry.risk_tier} />
                      </div>
                      <p className="text-muted-foreground text-sm">{entry.description}</p>
                      {entry.requires_key && (
                        <p className="text-xs text-amber-700 dark:text-amber-300">{t("Needs an API key")}</p>
                      )}
                      {entry.notes && <p className="text-muted-foreground text-xs">{entry.notes}</p>}
                      {entry.homepage && (
                        <a
                          href={entry.homepage}
                          target="_blank"
                          rel="noopener noreferrer"
                          className="text-primary inline-flex w-fit items-center gap-1 text-xs hover:underline"
                        >
                          {t("Homepage")} <ExternalLinkIcon className="size-3" />
                        </a>
                      )}
                    </div>
                    <Button
                      size="sm"
                      variant={installed ? "outline" : "default"}
                      disabled={installed || installing !== null}
                      onClick={() => void installEntry(entry)}
                    >
                      {installed ? t("Installed") : installing === entry.id ? t("Installing…") : t("Install")}
                    </Button>
                  </div>
                );
              })}
            </div>
          )}
        </DialogContent>
      </Dialog>

      <Sheet open={open} onOpenChange={(next) => dispatch({ type: "editorChanged", patch: { open: next } })}>
        <SheetContent side="right" className="w-full data-[side=right]:sm:max-w-lg">
          <SheetHeader>
            <SheetTitle>{editing ? editing.name : t("Add MCP server")}</SheetTitle>
            <SheetDescription>{t("stdio (local process) or http (remote Streamable HTTP)")}</SheetDescription>
          </SheetHeader>

          {editing ? (
            <Tabs
              value={tab}
              onValueChange={(v) => dispatch({ type: "editorChanged", patch: { tab: v as MCPEditorTab } })}
              className="flex min-h-0 flex-1 flex-col px-4"
            >
              <TabsList>
                <TabsTrigger value="config">{t("Config")}</TabsTrigger>
                <TabsTrigger value="tools">
                  {tools.length ? t("Tools ({count})", { count: tools.length }) : t("Tools")}
                </TabsTrigger>
                <TabsTrigger value="usage">{t("Usage")}</TabsTrigger>
              </TabsList>
              <TabsContent value="config" className="min-h-0 flex-1 overflow-y-auto">
                {renderForm()}
                <div className="flex gap-2 pt-2 pb-6">
                  <Button onClick={saveForm} disabled={saving}>
                    {t("Save")}
                  </Button>
                </div>
              </TabsContent>
              <TabsContent value="tools" className="min-h-0 flex-1 overflow-y-auto">
                {renderTools()}
              </TabsContent>
              <TabsContent value="usage" className="min-h-0 flex-1 overflow-y-auto">
                {renderUsage(editing.name)}
              </TabsContent>
            </Tabs>
          ) : (
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4">
              {renderForm()}
              <div className="pt-2 pb-6">
                <Button onClick={saveForm} disabled={saving}>
                  <PlusIcon /> {t("Add")}
                </Button>
              </div>
            </div>
          )}
        </SheetContent>
      </Sheet>
    </div>
  );
}
