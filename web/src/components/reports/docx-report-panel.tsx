"use client";

// Per-task .docx deliverable: pick a template, a language and the findings,
// generate in the background, then download. Lives in the task's Report tab.

import * as React from "react";

import { AlertTriangleIcon, DownloadIcon, FileDownIcon, Loader2Icon, RefreshCwIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Switch } from "@/components/ui/switch";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import { formatBytes, formatShortDateTime } from "@/lib/format";
import {
  REPORT_LOCALES,
  type ReportCapability,
  type ReportLocale,
  type ReportStatus,
  type ReportTemplate,
  reportApi,
  type TaskReport,
} from "@/lib/report-api";
import type { Finding } from "@/lib/types";

// Triage states the report leaves out (the server drops them too).
const EXCLUDED = new Set(["false_positive", "duplicate", "ignored"]);
const POLL_MS = 3000;

export function severityLabel(sev: string): string {
  switch (sev) {
    case "critical":
      return t("Critical");
    case "high":
      return t("High");
    case "medium":
      return t("Medium");
    case "low":
      return t("Low");
    default:
      return t("Info");
  }
}

export function ReportStatusBadge({ status }: { status: ReportStatus }) {
  switch (status) {
    case "done":
      return <Badge variant="secondary">{t("Ready")}</Badge>;
    case "failed":
      return <Badge variant="destructive">{t("Failed")}</Badge>;
    default:
      return (
        <Badge variant="outline" className="gap-1">
          <Loader2Icon className="size-3 animate-spin" />
          {status === "pending" ? t("Queued") : t("Generating")}
        </Badge>
      );
  }
}

// ReportRows lists generated reports with status, warnings and actions.
export function ReportRows({
  reports,
  onDeleted,
  showTask = false,
}: {
  reports: TaskReport[];
  onDeleted: () => void;
  showTask?: boolean;
}) {
  async function download(rep: TaskReport) {
    try {
      await reportApi.download(rep);
    } catch (e) {
      toast.error((e as Error).message);
    }
  }
  async function remove(rep: TaskReport) {
    if (!window.confirm(t("Delete this report?"))) return;
    try {
      await reportApi.deleteReport(rep.id);
      onDeleted();
    } catch (e) {
      toast.error(t("Delete failed: {error}", { error: (e as Error).message }));
    }
  }
  if (reports.length === 0) {
    return <p className="py-4 text-center text-muted-foreground text-sm">{t("No reports generated yet")}</p>;
  }
  return (
    <div className="divide-y rounded-md border">
      {reports.map((rep) => (
        <div key={rep.id} className="flex flex-col gap-1 p-3 text-sm">
          <div className="flex flex-wrap items-center gap-2">
            <ReportStatusBadge status={rep.status} />
            <span className="font-medium">{rep.title || rep.file_name || t("Report #{id}", { id: rep.id })}</span>
            <span className="text-muted-foreground">
              {REPORT_LOCALES.find((l) => l.code === rep.locale)?.label ?? rep.locale}
              {" · "}
              {t("{count} findings", { count: rep.finding_ids.length })}
              {rep.use_ai ? ` · ${t("AI narrative")}` : ""}
              {" · "}
              {formatShortDateTime(rep.created_at)}
              {rep.file_size ? ` · ${formatBytes(rep.file_size)}` : ""}
            </span>
            {showTask && rep.task_name && <span className="text-muted-foreground">· {rep.task_name}</span>}
            <div className="ml-auto flex gap-1">
              {rep.status === "done" && (
                <Button size="sm" variant="outline" onClick={() => download(rep)}>
                  <DownloadIcon /> {t("Download")}
                </Button>
              )}
              <Button size="sm" variant="ghost" onClick={() => remove(rep)} aria-label={t("Delete")}>
                <Trash2Icon />
              </Button>
            </div>
          </div>
          {rep.status === "failed" && rep.error && <p className="text-destructive text-xs">{rep.error}</p>}
          {rep.warnings.length > 0 && (
            <details className="text-muted-foreground text-xs">
              <summary className="cursor-pointer">{t("{count} warnings", { count: rep.warnings.length })}</summary>
              <ul className="mt-1 list-disc pl-5">
                {rep.warnings.map((w, i) => (
                  // biome-ignore lint/suspicious/noArrayIndexKey: warnings have no id and never reorder
                  <li key={i}>
                    {w.finding_id ? `#${w.finding_id}: ` : ""}
                    {w.message}
                  </li>
                ))}
              </ul>
            </details>
          )}
        </div>
      ))}
    </div>
  );
}

export function DocxReportPanel({ taskId }: { taskId: string }) {
  const [capability, setCapability] = React.useState<ReportCapability | null>(null);
  const [templates, setTemplates] = React.useState<ReportTemplate[]>([]);
  const [findings, setFindings] = React.useState<Finding[]>([]);
  const [selected, setSelected] = React.useState<Set<string>>(new Set());
  const [templateId, setTemplateId] = React.useState("");
  const [locale, setLocale] = React.useState<ReportLocale>("en");
  const [title, setTitle] = React.useState("");
  const [useAI, setUseAI] = React.useState(true);
  const [reports, setReports] = React.useState<TaskReport[]>([]);
  const [submitting, setSubmitting] = React.useState(false);

  const loadReports = React.useCallback(() => {
    reportApi
      .reports(taskId)
      .then(setReports)
      .catch(() => {
        // keep the last list; the next poll or refresh retries
      });
  }, [taskId]);

  React.useEffect(() => {
    reportApi
      .capability()
      .then(setCapability)
      .catch(() => setCapability(null));
    reportApi
      .templates()
      .then(setTemplates)
      .catch(() => setTemplates([]));
    api
      .findings(taskId)
      .then((list) => {
        setFindings(list);
        setSelected(
          new Set(list.filter((f) => f.finding_id && !EXCLUDED.has(f.status)).map((f) => f.finding_id as string)),
        );
      })
      .catch(() => setFindings([]));
    loadReports();
  }, [taskId, loadReports]);

  // Poll while a report of this task is still being generated.
  const running = reports.some((r) => r.status === "pending" || r.status === "generating");
  React.useEffect(() => {
    if (!running) return;
    const id = window.setInterval(loadReports, POLL_MS);
    return () => window.clearInterval(id);
  }, [running, loadReports]);

  function pickTemplate(id: string) {
    setTemplateId(id);
    const tpl = templates.find((x) => String(x.id) === id);
    if (tpl) setLocale(tpl.locale);
  }

  function toggle(fid: string, on: boolean) {
    setSelected((prev) => {
      const next = new Set(prev);
      if (on) next.add(fid);
      else next.delete(fid);
      return next;
    });
  }

  const selectable = findings.filter((f) => f.finding_id);
  const allOn = selectable.length > 0 && selectable.every((f) => selected.has(f.finding_id as string));

  async function generate() {
    if (selected.size === 0) {
      toast.error(t("Choose at least one finding"));
      return;
    }
    setSubmitting(true);
    try {
      await reportApi.createReport(taskId, {
        template_id: templateId ? Number(templateId) : undefined,
        finding_ids: [...selected].map(Number),
        locale,
        title: title.trim() || undefined,
        use_ai: useAI,
      });
      toast.success(t("Report generation started"));
      loadReports();
    } catch (e) {
      toast.error(t("Report generation failed: {error}", { error: (e as Error).message }));
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Card>
      <CardHeader className="flex-row items-center justify-between">
        <CardTitle className="flex items-center gap-2 text-sm">
          <FileDownIcon className="size-4" /> {t("Deliverable report (.docx)")}
        </CardTitle>
        <Button size="sm" variant="ghost" onClick={loadReports} aria-label={t("Refresh")}>
          <RefreshCwIcon />
        </Button>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {capability && !capability.docx && (
          <div className="flex items-start gap-2 rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-sm">
            <AlertTriangleIcon className="mt-0.5 size-4 shrink-0 text-amber-600" />
            <div>
              <p className="font-medium">{t("The .docx renderer is not available on this server")}</p>
              <p className="text-muted-foreground text-xs">{capability.error}</p>
            </div>
          </div>
        )}
        {capability?.docx && !capability.llm && useAI && (
          <p className="text-muted-foreground text-xs">
            {t("No usable LLM profile: reports use the recorded finding text without AI narrative.")}
          </p>
        )}
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="report-template">{t("Template")}</Label>
            <NativeSelect
              id="report-template"
              value={templateId}
              onChange={(e) => pickTemplate(e.target.value)}
              className="w-full"
            >
              <NativeSelectOption value="">{t("No template (defaults)")}</NativeSelectOption>
              {templates.map((tpl) => (
                <NativeSelectOption key={tpl.id} value={String(tpl.id)}>
                  {tpl.name}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="report-locale">{t("Report language")}</Label>
            <NativeSelect
              id="report-locale"
              value={locale}
              onChange={(e) => setLocale(e.target.value as ReportLocale)}
              className="w-full"
            >
              {REPORT_LOCALES.map((l) => (
                <NativeSelectOption key={l.code} value={l.code}>
                  {l.label}
                </NativeSelectOption>
              ))}
            </NativeSelect>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="report-title">{t("Report title")}</Label>
            <Input
              id="report-title"
              value={title}
              maxLength={300}
              placeholder={t("Default: <project> Penetration Test Report")}
              onChange={(e) => setTitle(e.target.value)}
            />
          </div>
          <div className="flex items-end gap-2 pb-1.5">
            <Switch id="report-ai" checked={useAI} onCheckedChange={setUseAI} />
            <Label htmlFor="report-ai">{t("AI narrative per finding")}</Label>
          </div>
        </div>

        <div className="flex flex-col gap-2">
          <div className="flex items-center gap-2 text-sm">
            <Checkbox
              id="report-all"
              checked={allOn}
              onCheckedChange={(v) =>
                setSelected(v ? new Set(selectable.map((f) => f.finding_id as string)) : new Set())
              }
            />
            <Label htmlFor="report-all">
              {t("Findings ({selected} of {total} selected)", { selected: selected.size, total: selectable.length })}
            </Label>
          </div>
          <div className="max-h-64 overflow-auto rounded-md border">
            {findings.length === 0 ? (
              <p className="p-3 text-muted-foreground text-sm">{t("This task has no findings yet")}</p>
            ) : (
              findings.map((f) => {
                const fid = f.finding_id;
                const boxId = `report-finding-${f.id}`;
                return (
                  <label
                    key={f.id}
                    htmlFor={boxId}
                    className="flex cursor-pointer items-center gap-2 border-b px-3 py-1.5 text-sm last:border-b-0 hover:bg-muted/40"
                  >
                    <Checkbox
                      id={boxId}
                      disabled={!fid}
                      checked={!!fid && selected.has(fid)}
                      onCheckedChange={(v) => fid && toggle(fid, !!v)}
                    />
                    <Badge variant="outline" className="w-20 justify-center">
                      {severityLabel(f.severity)}
                    </Badge>
                    <span className="truncate">{f.name || f.vulnclass}</span>
                    {EXCLUDED.has(f.status) && (
                      <span className="text-muted-foreground text-xs">
                        {t("(triaged out, left out of the report)")}
                      </span>
                    )}
                  </label>
                );
              })
            )}
          </div>
        </div>

        <div>
          <Button onClick={generate} disabled={submitting || selected.size === 0 || capability?.docx === false}>
            {submitting ? <Loader2Icon className="animate-spin" /> : <FileDownIcon />} {t("Generate report")}
          </Button>
        </div>

        <ReportRows reports={reports} onDeleted={loadReports} />
      </CardContent>
    </Card>
  );
}
