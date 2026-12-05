// Client for the .docx report deliverable (server/report_docx.go): report
// templates and per-task report generation.

import { t } from "@/i18n";
import { http } from "@/lib/api";
import { apiFetch, errorMessage } from "@/lib/api-fetch";
import { MOCK } from "@/lib/mock/enabled";

export type ReportLocale = "en" | "zh-CN" | "zh-TW" | "vi";
export type ReportStatus = "pending" | "generating" | "done" | "failed";

export const REPORT_LOCALES: { code: ReportLocale; label: string }[] = [
  { code: "en", label: "English" },
  { code: "zh-CN", label: "简体中文" },
  { code: "zh-TW", label: "繁體中文" },
  { code: "vi", label: "Tiếng Việt" },
];

export interface ReportPerson {
  name: string;
  role: string;
  contact: string;
}

export interface ReportTemplate {
  id: number;
  name: string;
  issuer: string;
  client_name: string;
  people: ReportPerson[];
  cvss_version: "3.1" | "4.0";
  locale: ReportLocale;
  has_logo: boolean;
  logo_mime?: string;
  created_at: string;
  updated_at: string;
}

export interface ReportTemplateInput {
  name: string;
  issuer: string;
  client_name: string;
  people: ReportPerson[];
  cvss_version: "3.1" | "4.0";
  locale: ReportLocale;
  logo?: string; // data URL; omitted = keep the current logo
  remove_logo?: boolean;
}

export interface ReportWarning {
  finding_id?: number;
  message: string;
}

export interface TaskReport {
  id: number;
  task_id: number | null;
  task_name: string;
  template_id: number | null;
  title: string;
  locale: ReportLocale;
  finding_ids: number[];
  use_ai: boolean;
  status: ReportStatus;
  error: string;
  warnings: ReportWarning[];
  file_name: string;
  file_size: number;
  created_at: string;
  finished_at: string | null;
}

export interface ReportCapability {
  docx: boolean;
  error: string;
  llm: boolean;
}

export interface CreateTaskReportInput {
  template_id?: number;
  finding_ids: number[];
  locale?: ReportLocale;
  title?: string;
  version?: string;
  client_name?: string;
  project_name?: string;
  use_ai: boolean;
}

export const reportApi = {
  templates: () => http<{ templates: ReportTemplate[] }>("/report-templates").then((r) => r.templates ?? []),
  createTemplate: (input: ReportTemplateInput) =>
    http<ReportTemplate>("/report-templates", { method: "POST", body: JSON.stringify(input) }),
  updateTemplate: (id: number, input: ReportTemplateInput) =>
    http<ReportTemplate>(`/report-templates/${id}`, { method: "PUT", body: JSON.stringify(input) }),
  deleteTemplate: (id: number) => http<{ deleted: number }>(`/report-templates/${id}`, { method: "DELETE" }),
  capability: () => http<ReportCapability>("/reports/capability"),
  reports: (taskId?: string) =>
    http<{ reports: TaskReport[] }>(`/reports${taskId ? `?task=${encodeURIComponent(taskId)}` : ""}`).then(
      (r) => r.reports ?? [],
    ),
  report: (id: number) => http<TaskReport>(`/reports/${id}`),
  createReport: (taskId: string, input: CreateTaskReportInput) =>
    http<TaskReport>(`/tasks/${encodeURIComponent(taskId)}/reports`, { method: "POST", body: JSON.stringify(input) }),
  deleteReport: (id: number) => http<{ deleted: number }>(`/reports/${id}`, { method: "DELETE" }),
  // logoBlobUrl fetches a template logo with the session header and returns an object URL.
  logoBlobUrl: async (id: number) => {
    if (MOCK) return "";
    const r = await apiFetch(`/report-templates/${id}/logo`);
    if (!r.ok) return "";
    return URL.createObjectURL(await r.blob());
  },
  download: async (rep: TaskReport) => {
    if (MOCK) throw new Error(t("Blob download is not available in mock mode"));
    const r = await apiFetch(`/reports/${rep.id}/download`);
    if (!r.ok) throw new Error(await errorMessage(r, t("Download failed: {error}", { error: r.status })));
    const url = URL.createObjectURL(await r.blob());
    const a = document.createElement("a");
    a.href = url;
    a.download = rep.file_name || `report-${rep.id}.docx`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  },
};

// readLogoFile turns a chosen image file into a data URL after checking type and size.
export function readLogoFile(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    if (!["image/png", "image/jpeg"].includes(file.type)) {
      reject(new Error(t("The logo must be a PNG or JPEG image")));
      return;
    }
    if (file.size > 2 * 1024 * 1024) {
      reject(new Error(t("The logo must be at most 2 MB")));
      return;
    }
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => reject(reader.error ?? new Error(t("Could not read the file")));
    reader.readAsDataURL(file);
  });
}
