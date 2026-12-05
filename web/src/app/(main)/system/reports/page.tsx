"use client";

// Report management: report templates (issuer, client, logo, people, CVSS
// version, default language) and every generated .docx report. Reports are
// created from a task's Report tab.

import * as React from "react";

import { FileTextIcon, ImageIcon, PencilIcon, PlusIcon, RefreshCwIcon, Trash2Icon, XIcon } from "lucide-react";
import { toast } from "sonner";

import { ReportRows } from "@/components/reports/docx-report-panel";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { t } from "@/i18n";
import {
  REPORT_LOCALES,
  type ReportCapability,
  type ReportLocale,
  type ReportPerson,
  type ReportTemplate,
  type ReportTemplateInput,
  readLogoFile,
  reportApi,
  type TaskReport,
} from "@/lib/report-api";

interface TemplateForm {
  id: number | null;
  name: string;
  issuer: string;
  client_name: string;
  people: ReportPerson[];
  cvss_version: "3.1" | "4.0";
  locale: ReportLocale;
  logo: string; // new logo as a data URL; "" = unchanged
  removeLogo: boolean;
  hasLogo: boolean;
}

function emptyForm(): TemplateForm {
  return {
    id: null,
    name: "",
    issuer: "",
    client_name: "",
    people: [],
    cvss_version: "3.1",
    locale: "en",
    logo: "",
    removeLogo: false,
    hasLogo: false,
  };
}

function formFrom(tpl: ReportTemplate): TemplateForm {
  return {
    id: tpl.id,
    name: tpl.name,
    issuer: tpl.issuer,
    client_name: tpl.client_name,
    people: tpl.people.map((p) => ({ ...p })),
    cvss_version: tpl.cvss_version,
    locale: tpl.locale,
    logo: "",
    removeLogo: false,
    hasLogo: tpl.has_logo,
  };
}

function TemplateLogo({ tpl }: { tpl: ReportTemplate }) {
  const [url, setUrl] = React.useState("");
  React.useEffect(() => {
    if (!tpl.has_logo) return;
    let active = true;
    let made = "";
    void reportApi
      .logoBlobUrl(tpl.id)
      .then((u) => {
        made = u;
        if (active) setUrl(u);
        else if (u) URL.revokeObjectURL(u);
      })
      .catch(() => setUrl(""));
    return () => {
      active = false;
      if (made) URL.revokeObjectURL(made);
    };
  }, [tpl.id, tpl.has_logo]);
  if (!tpl.has_logo || !url) return <ImageIcon className="size-8 text-muted-foreground/40" />;
  // biome-ignore lint/performance/noImgElement: an object URL from an authenticated fetch, not a static asset
  return <img src={url} alt={t("Logo")} className="h-8 max-w-24 object-contain" />;
}

export default function ReportsPage() {
  const [templates, setTemplates] = React.useState<ReportTemplate[]>([]);
  const [reports, setReports] = React.useState<TaskReport[]>([]);
  const [capability, setCapability] = React.useState<ReportCapability | null>(null);
  const [form, setForm] = React.useState<TemplateForm | null>(null);
  const [saving, setSaving] = React.useState(false);

  const loadTemplates = React.useCallback(() => {
    reportApi
      .templates()
      .then(setTemplates)
      .catch((e) => toast.error(t("Failed to load report templates: {error}", { error: (e as Error).message })));
  }, []);
  const loadReports = React.useCallback(() => {
    reportApi
      .reports()
      .then(setReports)
      .catch(() => {
        // keep the last list; the next poll or refresh retries
      });
  }, []);

  React.useEffect(() => {
    loadTemplates();
    loadReports();
    reportApi
      .capability()
      .then(setCapability)
      .catch(() => setCapability(null));
  }, [loadTemplates, loadReports]);

  const running = reports.some((r) => r.status === "pending" || r.status === "generating");
  React.useEffect(() => {
    if (!running) return;
    const id = window.setInterval(loadReports, 3000);
    return () => window.clearInterval(id);
  }, [running, loadReports]);

  function patch(p: Partial<TemplateForm>) {
    setForm((f) => (f ? { ...f, ...p } : f));
  }
  function patchPerson(i: number, p: Partial<ReportPerson>) {
    setForm((f) => (f ? { ...f, people: f.people.map((x, j) => (j === i ? { ...x, ...p } : x)) } : f));
  }

  async function pickLogo(file: File | undefined) {
    if (!file) return;
    try {
      patch({ logo: await readLogoFile(file), removeLogo: false });
    } catch (e) {
      toast.error((e as Error).message);
    }
  }

  async function save() {
    if (!form) return;
    if (!form.name.trim()) {
      toast.error(t("The template needs a name"));
      return;
    }
    const input: ReportTemplateInput = {
      name: form.name.trim(),
      issuer: form.issuer.trim(),
      client_name: form.client_name.trim(),
      people: form.people.filter((p) => p.name.trim() || p.role.trim() || p.contact.trim()),
      cvss_version: form.cvss_version,
      locale: form.locale,
      ...(form.logo ? { logo: form.logo } : {}),
      ...(form.removeLogo ? { remove_logo: true } : {}),
    };
    setSaving(true);
    try {
      if (form.id == null) await reportApi.createTemplate(input);
      else await reportApi.updateTemplate(form.id, input);
      toast.success(t("Template saved"));
      setForm(null);
      loadTemplates();
    } catch (e) {
      toast.error(t("Save failed: {error}", { error: (e as Error).message }));
    } finally {
      setSaving(false);
    }
  }

  async function remove(tpl: ReportTemplate) {
    if (!window.confirm(t('Delete template "{name}"? Reports already generated are kept.', { name: tpl.name }))) return;
    try {
      await reportApi.deleteTemplate(tpl.id);
      loadTemplates();
    } catch (e) {
      toast.error(t("Delete failed: {error}", { error: (e as Error).message }));
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="font-semibold text-xl">{t("Reports")}</h1>
        <p className="text-muted-foreground text-sm">
          {t(
            "Templates set the issuer, client, logo, people and CVSS version of .docx reports. Generate a report from a task's Report tab.",
          )}
        </p>
      </div>

      {capability && !capability.docx && (
        <div className="rounded-md border border-amber-500/40 bg-amber-500/10 p-3 text-sm">
          <p className="font-medium">{t("The .docx renderer is not available on this server")}</p>
          <p className="text-muted-foreground text-xs">{capability.error}</p>
        </div>
      )}

      <Card>
        <CardHeader className="flex-row items-center justify-between">
          <CardTitle className="text-sm">{t("Report templates")}</CardTitle>
          <Button size="sm" onClick={() => setForm(emptyForm())}>
            <PlusIcon /> {t("New template")}
          </Button>
        </CardHeader>
        <CardContent>
          {templates.length === 0 ? (
            <p className="py-4 text-center text-muted-foreground text-sm">{t("No report templates yet")}</p>
          ) : (
            <div className="divide-y rounded-md border">
              {templates.map((tpl) => (
                <div key={tpl.id} className="flex items-center gap-3 p-3 text-sm">
                  <TemplateLogo key={`${tpl.id}-${tpl.updated_at}`} tpl={tpl} />
                  <div className="flex min-w-0 flex-col">
                    <span className="font-medium">{tpl.name}</span>
                    <span className="truncate text-muted-foreground text-xs">
                      {[tpl.issuer, tpl.client_name].filter(Boolean).join(" → ") || t("No issuer or client set")}
                    </span>
                  </div>
                  <Badge variant="outline">
                    {REPORT_LOCALES.find((l) => l.code === tpl.locale)?.label ?? tpl.locale}
                  </Badge>
                  <Badge variant="outline">CVSS {tpl.cvss_version}</Badge>
                  <span className="text-muted-foreground text-xs">
                    {t("{count} people", { count: tpl.people.length })}
                  </span>
                  <div className="ml-auto flex gap-1">
                    <Button size="sm" variant="ghost" onClick={() => setForm(formFrom(tpl))} aria-label={t("Edit")}>
                      <PencilIcon />
                    </Button>
                    <Button size="sm" variant="ghost" onClick={() => remove(tpl)} aria-label={t("Delete")}>
                      <Trash2Icon />
                    </Button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="flex-row items-center justify-between">
          <CardTitle className="flex items-center gap-2 text-sm">
            <FileTextIcon className="size-4" /> {t("Generated reports")}
          </CardTitle>
          <Button size="sm" variant="ghost" onClick={loadReports} aria-label={t("Refresh")}>
            <RefreshCwIcon />
          </Button>
        </CardHeader>
        <CardContent>
          <ReportRows reports={reports} onDeleted={loadReports} showTask />
        </CardContent>
      </Card>

      <Dialog open={form != null} onOpenChange={(open) => !open && setForm(null)}>
        <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
          <DialogHeader>
            <DialogTitle>{form?.id == null ? t("New report template") : t("Edit report template")}</DialogTitle>
          </DialogHeader>
          {form && (
            <div className="grid gap-3">
              <div className="grid gap-1.5">
                <Label htmlFor="tpl-name">{t("Name")}</Label>
                <Input
                  id="tpl-name"
                  value={form.name}
                  maxLength={200}
                  onChange={(e) => patch({ name: e.target.value })}
                />
              </div>
              <div className="grid gap-3 sm:grid-cols-2">
                <div className="grid gap-1.5">
                  <Label htmlFor="tpl-issuer">{t("Issuer (your organisation)")}</Label>
                  <Input
                    id="tpl-issuer"
                    value={form.issuer}
                    maxLength={300}
                    onChange={(e) => patch({ issuer: e.target.value })}
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="tpl-client">{t("Client")}</Label>
                  <Input
                    id="tpl-client"
                    value={form.client_name}
                    maxLength={300}
                    onChange={(e) => patch({ client_name: e.target.value })}
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="tpl-locale">{t("Default report language")}</Label>
                  <NativeSelect
                    id="tpl-locale"
                    value={form.locale}
                    onChange={(e) => patch({ locale: e.target.value as ReportLocale })}
                    className="w-full"
                  >
                    {REPORT_LOCALES.map((l) => (
                      <NativeSelectOption key={l.code} value={l.code}>
                        {l.label}
                      </NativeSelectOption>
                    ))}
                  </NativeSelect>
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="tpl-cvss">{t("CVSS version")}</Label>
                  <NativeSelect
                    id="tpl-cvss"
                    value={form.cvss_version}
                    onChange={(e) => patch({ cvss_version: e.target.value as "3.1" | "4.0" })}
                    className="w-full"
                  >
                    <NativeSelectOption value="3.1">CVSS 3.1</NativeSelectOption>
                    <NativeSelectOption value="4.0">CVSS 4.0</NativeSelectOption>
                  </NativeSelect>
                </div>
              </div>

              <div className="grid gap-1.5">
                <Label htmlFor="tpl-logo">{t("Logo (PNG or JPEG, at most 2 MB)")}</Label>
                <div className="flex items-center gap-2">
                  <Input
                    id="tpl-logo"
                    type="file"
                    accept="image/png,image/jpeg"
                    onChange={(e) => pickLogo(e.target.files?.[0])}
                  />
                  {(form.logo || (form.hasLogo && !form.removeLogo)) && (
                    <Button size="sm" variant="outline" onClick={() => patch({ logo: "", removeLogo: true })}>
                      <XIcon /> {t("Remove logo")}
                    </Button>
                  )}
                </div>
                {form.logo && (
                  // biome-ignore lint/performance/noImgElement: a local data URL preview
                  <img src={form.logo} alt={t("Logo")} className="h-12 max-w-40 object-contain" />
                )}
              </div>

              <div className="grid gap-1.5">
                <div className="flex items-center justify-between">
                  <Label>{t("People listed in the report")}</Label>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => patch({ people: [...form.people, { name: "", role: "", contact: "" }] })}
                  >
                    <PlusIcon /> {t("Add person")}
                  </Button>
                </div>
                {form.people.length === 0 && (
                  <p className="text-muted-foreground text-xs">
                    {t("No people: the report lists a generic lead consultant.")}
                  </p>
                )}
                {form.people.map((p, i) => (
                  // biome-ignore lint/suspicious/noArrayIndexKey: rows are edited in place and have no id
                  <div key={i} className="flex gap-2">
                    <Input
                      placeholder={t("Name")}
                      value={p.name}
                      maxLength={200}
                      onChange={(e) => patchPerson(i, { name: e.target.value })}
                    />
                    <Input
                      placeholder={t("Role")}
                      value={p.role}
                      maxLength={200}
                      onChange={(e) => patchPerson(i, { role: e.target.value })}
                    />
                    <Input
                      placeholder={t("Contact")}
                      value={p.contact}
                      maxLength={200}
                      onChange={(e) => patchPerson(i, { contact: e.target.value })}
                    />
                    <Button
                      size="sm"
                      variant="ghost"
                      aria-label={t("Remove")}
                      onClick={() => patch({ people: form.people.filter((_, j) => j !== i) })}
                    >
                      <XIcon />
                    </Button>
                  </div>
                ))}
              </div>
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setForm(null)}>
              {t("Cancel")}
            </Button>
            <Button onClick={save} disabled={saving}>
              {t("Save")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
