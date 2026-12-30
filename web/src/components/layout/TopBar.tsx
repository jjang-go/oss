import { Activity, ArrowRightLeft, Layers, Upload } from "lucide-react";
import type { ProfileSummary } from "@/api/client";
import type { ViewName } from "@/components/layout/Sidebar";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { BreadcrumbBar } from "@/features/explorer/BreadcrumbBar";
import { t } from "@/lib/i18n";

interface TopBarProps {
  lang: string;
  activeView: ViewName;
  profile?: ProfileSummary;
  prefix: string;
  onNavigatePrefix: (prefix: string) => void;
  onCopyPath: () => void;
  canUpload: boolean;
  onTriggerUpload: () => void;
  onOpenMigrate: () => void;
  onOpenMultiparts: () => void;
  onToggleActivity: () => void;
  activeJobsCount: number;
}

export function TopBar({
  lang,
  activeView,
  profile,
  prefix,
  onNavigatePrefix,
  onCopyPath,
  canUpload,
  onTriggerUpload,
  onOpenMigrate,
  onOpenMultiparts,
  onToggleActivity,
  activeJobsCount,
}: TopBarProps) {
  return (
    <header className="flex h-12 shrink-0 items-center justify-between gap-3 border-b border-[var(--border)] bg-[var(--bg)] px-4">
      <div className="flex min-w-0 flex-1 items-center gap-2">
        {activeView === "explorer" && profile ? (
          <BreadcrumbBar
            lang={lang}
            bucket={profile.bucket}
            prefix={prefix}
            onNavigate={onNavigatePrefix}
            onCopyPath={onCopyPath}
          />
        ) : (
          <h1 className="truncate text-sm font-semibold tracking-tight text-[var(--fg)]">
            {t(lang, activeView === "overview" ? "overview.title" : "activity.title")}
          </h1>
        )}
      </div>

      <div className="flex shrink-0 items-center gap-1.5">
        {activeView === "explorer" && profile && (
          <>
            {canUpload && (
              <Button size="sm" onClick={onTriggerUpload}>
                <Upload className="h-3.5 w-3.5" />
                <span className="hidden sm:inline">{t(lang, "toolbar.upload")}</span>
              </Button>
            )}
            <Button size="sm" variant="outline" onClick={onOpenMultiparts}>
              <Layers className="h-3.5 w-3.5" />
              <span className="hidden md:inline">{t(lang, "toolbar.multiparts")}</span>
            </Button>
            <Button size="sm" variant="secondary" onClick={onOpenMigrate}>
              <ArrowRightLeft className="h-3.5 w-3.5" />
              <span className="hidden sm:inline">{t(lang, "toolbar.migrate")}</span>
            </Button>
          </>
        )}
        <Button size="sm" variant="ghost" onClick={onToggleActivity}>
          <Activity className="h-3.5 w-3.5" />
          <span className="hidden lg:inline">{t(lang, "toolbar.activity")}</span>
          {activeJobsCount > 0 && (
            <Badge variant="default" className="ml-0.5 px-1.5 py-0 text-[9px]">
              {activeJobsCount}
            </Badge>
          )}
        </Button>
      </div>
    </header>
  );
}
