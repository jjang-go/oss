import { useState } from "react";
import { ArrowRightLeft, Upload } from "lucide-react";
import type { JobInfo } from "@/api/client";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Progress } from "@/components/ui/progress";
import { Sheet } from "@/components/ui/sheet";
import { Tabs } from "@/components/ui/tabs";
import type { UploadTransfer } from "@/hooks/useTransfers";
import { formatBytes, formatRelativeDate } from "@/lib/format";
import { t } from "@/lib/i18n";

interface ActivityContentProps {
  lang: string;
  uploads: UploadTransfer[];
  jobs: JobInfo[];
  onClearUploads: () => void;
}

export function ActivityContent({ lang, uploads, jobs, onClearUploads }: ActivityContentProps) {
  const [tab, setTab] = useState("migrations");

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <Tabs
        value={tab}
        onChange={setTab}
        items={[
          {
            id: "migrations",
            label: `${t(lang, "activity.migrations")} (${jobs.length})`,
            icon: <ArrowRightLeft className="h-3.5 w-3.5" />,
          },
          {
            id: "uploads",
            label: `${t(lang, "activity.uploads")} (${uploads.length})`,
            icon: <Upload className="h-3.5 w-3.5" />,
          },
        ]}
      />

      {tab === "migrations" && (
        <div className="flex-1 space-y-2 overflow-y-auto p-4">
          {jobs.length === 0 ? (
            <p className="py-10 text-center text-xs text-[var(--fg-subtle)]">
              {t(lang, "activity.no_jobs")}
            </p>
          ) : (
            jobs.map((j) => (
              <div
                key={j.id}
                className="space-y-2 rounded-lg border border-[var(--border)] bg-[var(--surface-elevated)] p-3"
              >
                <div className="flex items-center justify-between gap-2">
                  <div className="flex min-w-0 items-center gap-1.5">
                    <span className="truncate font-mono text-xs font-medium text-[var(--fg)]">
                      {j.strategy || j.type}
                    </span>
                    <Badge variant="secondary">
                      {t(lang, j.relaysThroughLocal ? "activity.relay_yes" : "activity.relay_no")}
                    </Badge>
                  </div>
                  <Badge
                    variant={
                      j.status === "completed"
                        ? "success"
                        : j.status === "failed"
                          ? "destructive"
                          : "default"
                    }
                  >
                    {j.status}
                  </Badge>
                </div>
                <div className="flex items-center justify-between text-[11px] text-[var(--fg-muted)]">
                  <span>
                    {t(lang, "activity.job_stats", {
                      migrated: j.migrated,
                      skipped: j.skipped,
                      saved: formatBytes(j.bytesSaved),
                    })}
                  </span>
                  <span className="text-[var(--fg-subtle)]">{formatRelativeDate(j.startedAt)}</span>
                </div>
                {j.error && (
                  <p className="break-all rounded bg-[var(--danger-soft)] px-2 py-1 font-mono text-[10px] text-[var(--danger)]">
                    {j.error}
                  </p>
                )}
              </div>
            ))
          )}
        </div>
      )}

      {tab === "uploads" && (
        <div className="flex min-h-0 flex-1 flex-col">
          {uploads.some((u) => u.status !== "uploading") && (
            <div className="flex justify-end border-b border-[var(--border)] px-4 py-2">
              <Button size="sm" variant="ghost" onClick={onClearUploads}>
                {t(lang, "activity.clear_done")}
              </Button>
            </div>
          )}
          <div className="flex-1 space-y-2 overflow-y-auto p-4">
            {uploads.length === 0 ? (
              <p className="py-10 text-center text-xs text-[var(--fg-subtle)]">
                {t(lang, "activity.no_uploads")}
              </p>
            ) : (
              uploads.map((u) => {
                const pct = u.total > 0 ? Math.round((u.loaded / u.total) * 100) : u.status === "completed" ? 100 : 0;
                return (
                  <div
                    key={u.id}
                    className="space-y-2 rounded-lg border border-[var(--border)] bg-[var(--surface-elevated)] p-3"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="truncate font-mono text-xs text-[var(--fg)]">{u.key}</span>
                      <Badge
                        variant={
                          u.status === "completed"
                            ? "success"
                            : u.status === "failed"
                              ? "destructive"
                              : "default"
                        }
                      >
                        {u.status === "uploading" ? `${pct}%` : u.status}
                      </Badge>
                    </div>
                    <Progress
                      value={pct}
                      variant={
                        u.status === "completed"
                          ? "success"
                          : u.status === "failed"
                            ? "danger"
                            : "default"
                      }
                    />
                    <div className="flex items-center justify-between text-[10px] text-[var(--fg-subtle)]">
                      <span>
                        {formatBytes(u.loaded)} / {formatBytes(u.total)}
                      </span>
                      <span>{u.profile}</span>
                    </div>
                    {u.error && (
                      <p className="break-all text-[10px] text-[var(--danger)]">{u.error}</p>
                    )}
                  </div>
                );
              })
            )}
          </div>
        </div>
      )}
    </div>
  );
}

interface ActivityDrawerProps extends ActivityContentProps {
  open: boolean;
  onClose: () => void;
}

export function ActivityDrawer({ open, onClose, lang, uploads, jobs, onClearUploads }: ActivityDrawerProps) {
  return (
    <Sheet open={open} onClose={onClose} title={t(lang, "activity.title")}>
      <ActivityContent lang={lang} uploads={uploads} jobs={jobs} onClearUploads={onClearUploads} />
    </Sheet>
  );
}
