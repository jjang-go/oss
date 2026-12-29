import {
  Activity,
  ArrowRight,
  ArrowRightLeft,
  Cloud,
  Database,
  FolderOpen,
  Layers,
  TrendingDown,
} from "lucide-react";
import type { JobInfo, ProfileSummary } from "@/api/client";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import {
  formatBytes,
  formatRelativeDate,
  getDriverBadgeVariant,
  getDriverLabel,
} from "@/lib/format";
import { t } from "@/lib/i18n";

interface OverviewPageProps {
  lang: string;
  profiles: ProfileSummary[];
  jobs: JobInfo[];
  onBrowseProfile: (name: string) => void;
  onMigrateFromProfile: (name: string) => void;
  onMultipartsForProfile: (name: string) => void;
  onOpenActivity: () => void;
}

export function OverviewPage({
  lang,
  profiles,
  jobs,
  onBrowseProfile,
  onMigrateFromProfile,
  onMultipartsForProfile,
  onOpenActivity,
}: OverviewPageProps) {
  const uniqueProviders = new Set(profiles.map((p) => p.driver)).size;
  const activeJobs = jobs.filter((j) => j.status === "running").length;
  const totalSaved = jobs.reduce((acc, j) => acc + (j.bytesSaved || 0), 0);

  const kpis = [
    {
      label: t(lang, "overview.kpi_profiles"),
      value: String(profiles.length),
      icon: <Database className="h-4 w-4 text-[var(--fg-subtle)]" />,
    },
    {
      label: t(lang, "overview.kpi_providers"),
      value: String(uniqueProviders),
      icon: <Cloud className="h-4 w-4 text-[var(--fg-subtle)]" />,
    },
    {
      label: t(lang, "overview.kpi_jobs"),
      value: String(jobs.length),
      sub: activeJobs > 0 ? t(lang, "overview.kpi_jobs_active", { count: activeJobs }) : undefined,
      icon: <Activity className="h-4 w-4 text-[var(--fg-subtle)]" />,
    },
    {
      label: t(lang, "overview.kpi_saved"),
      value: formatBytes(totalSaved),
      icon: <TrendingDown className="h-4 w-4 text-[var(--success)]" />,
    },
  ];

  return (
    <div className="mx-auto w-full max-w-6xl space-y-8 p-6">
      <div>
        <h2 className="text-lg font-semibold tracking-tight text-[var(--fg)]">
          {t(lang, "overview.title")}
        </h2>
        <p className="mt-1 text-xs text-[var(--fg-muted)]">{t(lang, "overview.subtitle")}</p>
      </div>

      {/* KPI 카드 */}
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {kpis.map((kpi) => (
          <Card key={kpi.label} className="bg-[var(--surface)]">
            <CardContent className="p-4">
              <div className="flex items-center justify-between">
                <span className="text-[11px] font-medium text-[var(--fg-muted)]">{kpi.label}</span>
                {kpi.icon}
              </div>
              <div className="mt-2 flex items-baseline gap-2">
                <span className="text-2xl font-semibold tracking-tight text-[var(--fg)]">
                  {kpi.value}
                </span>
                {kpi.sub && (
                  <span className="text-[11px] font-medium text-[var(--brand)]">{kpi.sub}</span>
                )}
              </div>
            </CardContent>
          </Card>
        ))}
      </div>

      {/* 프로파일 그리드 */}
      <section className="space-y-3">
        <div className="flex items-center justify-between">
          <h3 className="text-xs font-semibold uppercase tracking-wider text-[var(--fg-subtle)]">
            {t(lang, "overview.profiles_title")}
          </h3>
        </div>
        {profiles.length === 0 ? (
          <Card>
            <CardContent className="py-10 text-center text-xs text-[var(--fg-muted)]">
              {t(lang, "nav.profiles_empty")}
            </CardContent>
          </Card>
        ) : (
          <div className="grid grid-cols-1 gap-3 md:grid-cols-2 xl:grid-cols-3">
            {profiles.map((p) => (
              <Card
                key={p.name}
                className="group transition-colors hover:border-[var(--border-strong)]"
              >
                <CardContent className="space-y-4 p-4">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <span className="truncate text-sm font-semibold text-[var(--fg)]">
                          {p.name}
                        </span>
                        {p.isDefault && (
                          <Badge variant="secondary">{t(lang, "overview.default_badge")}</Badge>
                        )}
                      </div>
                      <p className="mt-0.5 truncate font-mono text-[11px] text-[var(--fg-muted)]">
                        {p.bucket}
                      </p>
                    </div>
                    <Badge variant={getDriverBadgeVariant(p.driver)}>
                      {getDriverLabel(p.driver)}
                    </Badge>
                  </div>

                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-[var(--fg-subtle)]">
                    {p.region && <span>{p.region}</span>}
                    {p.authMode && <span className="font-mono">auth:{p.authMode}</span>}
                    {p.endpoint && <span className="max-w-full truncate font-mono">{p.endpoint}</span>}
                  </div>

                  <div className="flex items-center gap-1.5 border-t border-[var(--border)] pt-3">
                    <Button
                      size="sm"
                      className="flex-1"
                      onClick={() => onBrowseProfile(p.name)}
                    >
                      <FolderOpen className="h-3.5 w-3.5" />
                      {t(lang, "overview.browse")}
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="outline"
                      title={t(lang, "toolbar.migrate")}
                      onClick={() => onMigrateFromProfile(p.name)}
                    >
                      <ArrowRightLeft className="h-3.5 w-3.5" />
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="outline"
                      title={t(lang, "toolbar.multiparts")}
                      onClick={() => onMultipartsForProfile(p.name)}
                    >
                      <Layers className="h-3.5 w-3.5" />
                    </Button>
                  </div>
                </CardContent>
              </Card>
            ))}
          </div>
        )}
      </section>

      {/* 최근 작업 */}
      <section className="space-y-3">
        <div className="flex items-center justify-between">
          <h3 className="text-xs font-semibold uppercase tracking-wider text-[var(--fg-subtle)]">
            {t(lang, "overview.recent_jobs")}
          </h3>
          {jobs.length > 0 && (
            <button
              type="button"
              onClick={onOpenActivity}
              className="inline-flex items-center gap-1 text-[11px] font-medium text-[var(--fg-muted)] hover:text-[var(--fg)] cursor-pointer"
            >
              {t(lang, "overview.view_all")}
              <ArrowRight className="h-3 w-3" />
            </button>
          )}
        </div>
        <Card>
          {jobs.length === 0 ? (
            <CardContent className="py-8 text-center text-xs text-[var(--fg-subtle)]">
              {t(lang, "activity.no_jobs")}
            </CardContent>
          ) : (
            <div className="divide-y divide-[var(--border)]">
              {jobs.slice(0, 6).map((j) => (
                <button
                  key={j.id}
                  type="button"
                  onClick={onOpenActivity}
                  className="flex w-full items-center justify-between gap-4 px-4 py-3 text-left transition-colors hover:bg-[var(--surface-hover)] cursor-pointer"
                >
                  <div className="flex min-w-0 items-center gap-2.5">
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
                    <span className="truncate font-mono text-xs text-[var(--fg)]">
                      {j.strategy || j.type}
                    </span>
                    <Badge variant="secondary">
                      {t(lang, j.relaysThroughLocal ? "activity.relay_yes" : "activity.relay_no")}
                    </Badge>
                  </div>
                  <div className="flex shrink-0 items-center gap-3 text-[11px] text-[var(--fg-muted)]">
                    <span className="hidden sm:inline">
                      {t(lang, "activity.job_stats", {
                        migrated: j.migrated,
                        skipped: j.skipped,
                        saved: formatBytes(j.bytesSaved),
                      })}
                    </span>
                    <span className="text-[var(--fg-subtle)]">
                      {formatRelativeDate(j.startedAt)}
                    </span>
                  </div>
                </button>
              ))}
            </div>
          )}
        </Card>
      </section>
    </div>
  );
}
