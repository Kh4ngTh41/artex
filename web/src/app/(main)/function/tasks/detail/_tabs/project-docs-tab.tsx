"use client";

import * as React from "react";

import { ProjectDocList, ProjectDocUploader } from "@/components/project-docs";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Empty, EmptyDescription, EmptyHeader, EmptyTitle } from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import type { ProjectDoc, ProjectDocKind } from "@/lib/types";

// Project documents tab: the authorization, scope, scoring and credentials
// documents attached to this task. Their text reaches the planner and workers
// as a size-capped digest; credentials documents only by reference.
export function ProjectDocsTab({ taskId }: { taskId: string }) {
  const [docs, setDocs] = React.useState<ProjectDoc[] | null>(null);
  const [error, setError] = React.useState("");

  const load = React.useCallback(() => {
    api
      .taskProjectDocs(taskId)
      .then((r) => setDocs(r))
      .catch((e) => setError((e as Error).message));
  }, [taskId]);

  React.useEffect(() => {
    load();
  }, [load]);

  async function upload(file: File, kind: ProjectDocKind) {
    setError("");
    try {
      await api.uploadTaskProjectDoc(taskId, file, kind);
    } catch (e) {
      setError(`${file.name}: ${(e as Error).message}`);
      throw e;
    } finally {
      load();
    }
  }

  async function remove(doc: ProjectDoc) {
    setError("");
    try {
      await api.deleteTaskProjectDoc(taskId, doc.id);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      load();
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t("Project documents")}</CardTitle>
        <CardDescription>
          {t(
            "Authorization letters, scope, scoring rules and credentials for this task. Their text is given to the planner and workers (capped in size); credentials documents are stored encrypted and read by workers only on request.",
          )}
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {error ? <p className="text-destructive text-sm">{error}</p> : null}
        {docs === null ? (
          <Skeleton className="h-24 w-full" />
        ) : docs.length === 0 ? (
          <Empty>
            <EmptyHeader>
              <EmptyTitle>{t("No project documents")}</EmptyTitle>
              <EmptyDescription>{t("Upload documents below, or attach them when creating the task.")}</EmptyDescription>
            </EmptyHeader>
          </Empty>
        ) : (
          <ProjectDocList docs={docs} onDelete={(d) => void remove(d)} />
        )}
        <ProjectDocUploader onUpload={(f, k) => upload(f, k).catch(() => undefined)} />
      </CardContent>
    </Card>
  );
}
