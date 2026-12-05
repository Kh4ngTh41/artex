"use client";

// Project documents (docs/antifox-port.md §3, ported from AntiFox's new-task
// "project knowledge" upload): shared by the new-task dialog and the task page.

import * as React from "react";

import { FileTextIcon, TrashIcon, UploadIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { t } from "@/i18n";
import type { ProjectDoc, ProjectDocKind } from "@/lib/types";

export const PROJECT_DOC_ACCEPT = ".md,.markdown,.txt,.text,.log,.csv,.json,.yaml,.yml,.docx,.pdf";

export function projectDocKindLabel(kind: ProjectDocKind): string {
  switch (kind) {
    case "authorization":
      return t("Authorization");
    case "scope":
      return t("Scope");
    case "scoring":
      return t("Scoring rules");
    case "credentials":
      return t("Credentials");
    default:
      return t("Other");
  }
}

const KINDS: ProjectDocKind[] = ["authorization", "scope", "scoring", "credentials", "other"];

function formatSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

// ProjectDocUploader picks a kind and one or more files; each file is handed to
// onUpload in turn, and the first error stops the batch.
export function ProjectDocUploader({
  onUpload,
  disabled,
}: {
  onUpload: (file: File, kind: ProjectDocKind) => Promise<void>;
  disabled?: boolean;
}) {
  const [kind, setKind] = React.useState<ProjectDocKind>("scope");
  const [busy, setBusy] = React.useState(false);
  const inputRef = React.useRef<HTMLInputElement>(null);
  const locked = disabled === true || busy;

  async function pick(files: FileList | null) {
    if (!files || files.length === 0) return;
    setBusy(true);
    try {
      for (const f of Array.from(files)) {
        await onUpload(f, kind);
      }
    } finally {
      setBusy(false);
      if (inputRef.current) inputRef.current.value = "";
    }
  }

  return (
    <div className="flex flex-wrap items-center gap-2">
      <NativeSelect
        aria-label={t("Document kind")}
        value={kind}
        onChange={(e) => setKind(e.target.value as ProjectDocKind)}
        disabled={locked}
      >
        {KINDS.map((k) => (
          <NativeSelectOption key={k} value={k}>
            {projectDocKindLabel(k)}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      <input
        ref={inputRef}
        type="file"
        multiple
        accept={PROJECT_DOC_ACCEPT}
        className="hidden"
        onChange={(e) => void pick(e.target.files)}
      />
      <Button type="button" variant="outline" size="sm" disabled={locked} onClick={() => inputRef.current?.click()}>
        <UploadIcon /> {busy ? t("Uploading…") : t("Upload documents")}
      </Button>
      <span className="text-muted-foreground text-xs">
        {t(".md .txt .csv .json .yaml .docx .pdf, up to 10 MB each, 20 per task")}
      </span>
    </div>
  );
}

export function ProjectDocList({ docs, onDelete }: { docs: ProjectDoc[]; onDelete: (doc: ProjectDoc) => void }) {
  if (docs.length === 0) return null;
  return (
    <div className="flex flex-col divide-y rounded-md border">
      {docs.map((d) => (
        <div key={d.id} className="flex flex-col gap-1 px-3 py-2">
          <div className="flex flex-wrap items-center gap-2">
            <FileTextIcon className="size-4 text-muted-foreground" />
            <span className="font-medium text-sm">
              {d.name}
              {d.file_ext}
            </span>
            <Badge variant={d.kind === "credentials" ? "destructive" : "outline"}>{projectDocKindLabel(d.kind)}</Badge>
            <span className="text-muted-foreground text-xs">
              {t("{size}, {chars} characters", { size: formatSize(d.size_bytes), chars: d.chars })}
            </span>
            {d.truncated ? <Badge variant="secondary">{t("cut to the first 256 KB of text")}</Badge> : null}
            <Button
              type="button"
              size="icon"
              variant="ghost"
              className="ml-auto size-7"
              aria-label={t("Delete document")}
              onClick={() => onDelete(d)}
            >
              <TrashIcon />
            </Button>
          </div>
          {d.kind === "credentials" ? (
            <p className="text-muted-foreground text-xs">
              {t("Stored encrypted. Not shown in prompts: workers read it on request.")}
            </p>
          ) : d.preview ? (
            <p className="line-clamp-2 whitespace-pre-wrap text-muted-foreground text-xs">{d.preview}</p>
          ) : null}
          {d.extract_note ? (
            <p className="text-amber-600 text-xs dark:text-amber-400">
              {t(
                "PDF text is extracted best-effort (simple fonts only); check the preview, and upload a .txt or .md copy if text is missing.",
              )}
            </p>
          ) : null}
        </div>
      ))}
    </div>
  );
}
