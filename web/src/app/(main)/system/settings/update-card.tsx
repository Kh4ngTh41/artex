"use client";

// Ported from AntiFox (AGPL-3.0), web/src (update section of the system page).
//
// Self-update: checks the configured GitHub repository for a newer release,
// installs it (verified against the release's SHA256SUMS) and restarts, or
// goes back to the previous binary. Admin only: for anyone else the status
// call answers 403 and the card stays hidden.

import * as React from "react";

import { DownloadIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { t } from "@/i18n";
import { ForbiddenError } from "@/lib/api";
import { type UpdateStatus, updateApi } from "@/lib/rbac-api";

const errText = (err: unknown) => (err instanceof Error ? err.message : String(err));

export function UpdateCard() {
  const [status, setStatus] = React.useState<UpdateStatus | null>(null);
  const [hidden, setHidden] = React.useState(false);
  const [busy, setBusy] = React.useState(false);
  const [restarting, setRestarting] = React.useState(false);
  // While restarting: the version that was running and whether the server
  // has been seen down. The restart is over once it answers again after
  // being down, reports another version, or reports a failed download.
  const restart = React.useRef<{ from: string; wentDown: boolean } | null>(null);

  const refresh = React.useCallback(() => {
    updateApi
      .status()
      .then((st) => {
        setStatus(st);
        const r = restart.current;
        if (r && (r.wentDown || st.current_version !== r.from || st.error)) {
          restart.current = null;
          setRestarting(false);
        }
      })
      .catch((err) => {
        if (err instanceof ForbiddenError) setHidden(true);
        else if (restart.current) restart.current.wentDown = true;
      });
  }, []);

  const beginRestart = React.useCallback(() => {
    restart.current = { from: status?.current_version ?? "", wentDown: false };
    setRestarting(true);
  }, [status?.current_version]);

  React.useEffect(refresh, [refresh]);

  // Poll while a download runs or the server is restarting.
  const polling = Boolean(status?.running) || restarting;
  React.useEffect(() => {
    if (!polling) return;
    const id = window.setInterval(refresh, 1500);
    return () => window.clearInterval(id);
  }, [polling, refresh]);

  function run(action: () => Promise<unknown>, ok?: string) {
    setBusy(true);
    action()
      .then(() => {
        if (ok) toast.success(ok);
        refresh();
      })
      .catch((err) => toast.error(errText(err)))
      .finally(() => setBusy(false));
  }

  function apply() {
    if (
      !window.confirm(
        t("Install {version} and restart ARTEX now? Running tasks are stopped.", {
          version: status?.latest_version ?? "",
        }),
      )
    )
      return;
    run(async () => {
      await updateApi.apply();
      beginRestart();
    });
  }

  function rollback() {
    if (!window.confirm(t("Go back to the previous version and restart ARTEX now?"))) return;
    run(async () => {
      await updateApi.rollback();
      beginRestart();
    }, t("Rolling back, ARTEX restarts shortly"));
  }

  if (hidden) return null;

  const enabled = status?.enabled ?? false;
  const boot = status?.boot;

  return (
    <Card className="mb-4 break-inside-avoid md:mb-6">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <DownloadIcon className="size-4" />
          {t("Software update")}
        </CardTitle>
        <CardDescription>
          {t("Installs releases from {repo} after checking them against the release's SHA256 sums.", {
            repo: status?.repo || "—",
          })}
        </CardDescription>
      </CardHeader>
      <CardContent className="grid gap-3 text-sm">
        <div className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1">
          <span className="text-muted-foreground">{t("Current version")}</span>
          <span className="font-mono">{status?.current_version ?? "—"}</span>
          {status?.latest_version && (
            <>
              <span className="text-muted-foreground">{t("Latest release")}</span>
              <span className="font-mono">
                {status.release_url ? (
                  <a
                    href={status.release_url}
                    target="_blank"
                    rel="noreferrer"
                    className="underline-offset-4 hover:underline"
                  >
                    {status.latest_version}
                  </a>
                ) : (
                  status.latest_version
                )}
              </span>
            </>
          )}
        </div>

        {!enabled && status?.disabled_reason && (
          <p className="rounded-md border bg-muted/40 px-3 py-2 text-muted-foreground">
            {t("Self-update is off: {reason}", { reason: status.disabled_reason })}
          </p>
        )}
        {boot?.rolled_back && (
          <p className="text-destructive">{t("The last update did not start and was rolled back.")}</p>
        )}
        {boot?.failed_stage && (
          <p className="text-destructive">{t("A downloaded update failed verification and was discarded.")}</p>
        )}
        {boot?.pending && <p className="text-muted-foreground">{t("The new version is being confirmed.")}</p>}

        {status?.running && (
          <div className="grid gap-1.5">
            <Progress value={status.progress} />
            <span className="text-muted-foreground text-xs">{status.message}</span>
          </div>
        )}
        {restarting && !status?.running && (
          <p className="text-muted-foreground">{t("ARTEX is restarting; this page reconnects on its own.")}</p>
        )}
        {status?.error && <p className="text-destructive">{status.error}</p>}
        {status?.latest_version && status.update_available === false && (
          <p className="text-muted-foreground">{t("ARTEX is up to date.")}</p>
        )}
        {status?.release_notes && status.update_available && (
          <pre className="max-h-48 overflow-y-auto whitespace-pre-wrap rounded-md border bg-muted/30 p-2 text-xs">
            {status.release_notes}
          </pre>
        )}

        <div className="flex flex-wrap gap-2">
          <Button
            size="sm"
            variant="outline"
            disabled={!enabled || busy || status?.running}
            onClick={() => run(() => updateApi.check())}
          >
            {t("Check for updates")}
          </Button>
          {status?.update_available && (
            <Button size="sm" disabled={!enabled || busy || status.running || restarting} onClick={apply}>
              {t("Install {version}", { version: status.latest_version ?? "" })}
            </Button>
          )}
          {status?.has_backup && (
            <Button
              size="sm"
              variant="ghost"
              disabled={!enabled || busy || status.running || restarting}
              onClick={rollback}
            >
              {t("Roll back")}
            </Button>
          )}
        </div>
      </CardContent>
    </Card>
  );
}
