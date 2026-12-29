import {
  Activity,
  FolderOpen,
  Globe,
  HardDrive,
  KeyRound,
  LayoutDashboard,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Sun,
} from "lucide-react";
import type { ProfileSummary } from "@/api/client";
import { Badge } from "@/components/ui/badge";
import { getDriverBadgeVariant } from "@/lib/format";
import { t } from "@/lib/i18n";
import { cn } from "@/lib/utils";
import type { ThemeMode } from "@/hooks/useTheme";

export type ViewName = "overview" | "explorer" | "activity";

interface SidebarProps {
  lang: string;
  mode: "web" | "desktop";
  theme: ThemeMode;
  collapsed: boolean;
  onToggleCollapse: () => void;
  activeView: ViewName;
  onSelectView: (view: ViewName) => void;
  profiles: ProfileSummary[];
  selectedProfile: string;
  onSelectProfile: (name: string) => void;
  activeJobsCount: number;
  connected: boolean;
  onOpenTokenModal: () => void;
  onToggleLang: () => void;
  onToggleTheme: () => void;
}

export function Sidebar({
  lang,
  mode,
  theme,
  collapsed,
  onToggleCollapse,
  activeView,
  onSelectView,
  profiles,
  selectedProfile,
  onSelectProfile,
  activeJobsCount,
  connected,
  onOpenTokenModal,
  onToggleLang,
  onToggleTheme,
}: SidebarProps) {
  const navItems: { id: ViewName; label: string; icon: React.ReactNode; badge?: number }[] = [
    { id: "overview", label: t(lang, "nav.overview"), icon: <LayoutDashboard className="h-4 w-4 shrink-0" /> },
    { id: "explorer", label: t(lang, "nav.explorer"), icon: <FolderOpen className="h-4 w-4 shrink-0" /> },
    {
      id: "activity",
      label: t(lang, "nav.activity"),
      icon: <Activity className="h-4 w-4 shrink-0" />,
      badge: activeJobsCount > 0 ? activeJobsCount : undefined,
    },
  ];

  return (
    <aside
      className={cn(
        "flex h-full shrink-0 flex-col border-r border-[var(--border)] bg-[var(--surface)] transition-[width] duration-200",
        collapsed ? "w-[60px]" : "w-[236px]",
      )}
    >
      {/* 브랜드 헤더 */}
      <div className="flex h-12 shrink-0 items-center justify-between border-b border-[var(--border)] px-3">
        {!collapsed && (
          <div className="flex min-w-0 items-center gap-2">
            <div className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md bg-[var(--accent)] text-[var(--accent-fg)]">
              <HardDrive className="h-3.5 w-3.5" />
            </div>
            <span className="truncate text-xs font-semibold tracking-tight text-[var(--fg)]">
              {t(lang, "app.title")}
            </span>
          </div>
        )}
        <button
          type="button"
          onClick={onToggleCollapse}
          className={cn(
            "flex h-7 w-7 items-center justify-center rounded-md text-[var(--fg-subtle)] hover:bg-[var(--surface-hover)] hover:text-[var(--fg)] cursor-pointer",
            collapsed && "mx-auto",
          )}
          title={t(lang, collapsed ? "nav.expand" : "nav.collapse")}
        >
          {collapsed ? <PanelLeftOpen className="h-4 w-4" /> : <PanelLeftClose className="h-4 w-4" />}
        </button>
      </div>

      {/* 네비게이션 */}
      <div className="space-y-0.5 px-2 py-3">
        {navItems.map((item) => {
          const active = activeView === item.id;
          return (
            <button
              key={item.id}
              type="button"
              onClick={() => onSelectView(item.id)}
              className={cn(
                "flex w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-xs font-medium transition-colors cursor-pointer",
                active
                  ? "bg-[var(--surface-hover)] text-[var(--fg)]"
                  : "text-[var(--fg-muted)] hover:bg-[var(--surface-hover)]/60 hover:text-[var(--fg)]",
                collapsed && "justify-center px-0",
              )}
              title={collapsed ? item.label : undefined}
            >
              {item.icon}
              {!collapsed && <span className="flex-1 truncate text-left">{item.label}</span>}
              {!collapsed && item.badge !== undefined && (
                <Badge variant="default" className="px-1.5 py-0 text-[10px]">
                  {item.badge}
                </Badge>
              )}
            </button>
          );
        })}
      </div>

      {/* 프로파일 목록 */}
      <div className="flex min-h-0 flex-1 flex-col border-t border-[var(--border)] px-2 py-3">
        {!collapsed && (
          <div className="mb-2 flex items-center justify-between px-2">
            <span className="text-[10px] font-semibold uppercase tracking-wider text-[var(--fg-subtle)]">
              {t(lang, "nav.profiles")}
            </span>
            <span className="text-[10px] text-[var(--fg-subtle)]">{profiles.length}</span>
          </div>
        )}
        <div className="flex-1 space-y-1 overflow-y-auto">
          {profiles.length === 0 ? (
            !collapsed && (
              <p className="px-2 py-2 text-[11px] text-[var(--fg-subtle)]">
                {t(lang, "nav.profiles_empty")}
              </p>
            )
          ) : (
            profiles.map((p) => {
              const active = activeView === "explorer" && p.name === selectedProfile;
              return (
                <button
                  key={p.name}
                  type="button"
                  onClick={() => onSelectProfile(p.name)}
                  className={cn(
                    "flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left transition-colors cursor-pointer",
                    active
                      ? "bg-[var(--brand-soft)] text-[var(--fg)]"
                      : "text-[var(--fg-muted)] hover:bg-[var(--surface-hover)] hover:text-[var(--fg)]",
                    collapsed && "justify-center px-0",
                  )}
                  title={`${p.name} (${p.bucket})`}
                >
                  <span
                    className={cn(
                      "flex h-6 w-6 shrink-0 items-center justify-center rounded border text-[9px] font-bold uppercase",
                      active
                        ? "border-[var(--brand)]/40 bg-[var(--brand-soft)] text-[var(--brand)]"
                        : "border-[var(--border)] bg-[var(--surface-elevated)] text-[var(--fg-muted)]",
                    )}
                  >
                    {p.driver.slice(0, 2)}
                  </span>
                  {!collapsed && (
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center justify-between gap-1">
                        <span className="truncate text-xs font-medium">{p.name}</span>
                        <Badge variant={getDriverBadgeVariant(p.driver)} className="shrink-0 px-1.5 py-0 text-[9px]">
                          {p.driver}
                        </Badge>
                      </div>
                      <div className="truncate text-[10px] text-[var(--fg-subtle)]">{p.bucket}</div>
                    </div>
                  )}
                </button>
              );
            })
          )}
        </div>
      </div>

      {/* 하단 설정 바 */}
      <div className="shrink-0 space-y-1 border-t border-[var(--border)] p-2">
        {mode === "web" && (
          <button
            type="button"
            onClick={onOpenTokenModal}
            className={cn(
              "flex w-full items-center gap-2 rounded-md px-2.5 py-1.5 text-[11px] font-medium transition-colors cursor-pointer",
              connected
                ? "text-[var(--fg-muted)] hover:bg-[var(--surface-hover)] hover:text-[var(--fg)]"
                : "bg-[var(--warning-soft)] text-[var(--warning)]",
              collapsed && "justify-center px-0",
            )}
            title={t(lang, "nav.connection")}
          >
            <KeyRound className="h-3.5 w-3.5 shrink-0" />
            {!collapsed && (
              <span className="flex-1 truncate text-left">
                {t(lang, connected ? "nav.connected" : "nav.disconnected")}
              </span>
            )}
          </button>
        )}
        <div className={cn("flex items-center gap-1", collapsed ? "flex-col" : "justify-between")}>
          <button
            type="button"
            onClick={onToggleLang}
            className="flex h-7 flex-1 items-center justify-center gap-1.5 rounded-md border border-[var(--border)] bg-[var(--surface-elevated)] px-2 text-[11px] font-medium text-[var(--fg-muted)] hover:bg-[var(--surface-hover)] hover:text-[var(--fg)] cursor-pointer"
            title="Switch language"
          >
            <Globe className="h-3.5 w-3.5 shrink-0" />
            {!collapsed && <span>{lang.toUpperCase()}</span>}
          </button>
          <button
            type="button"
            onClick={onToggleTheme}
            className="flex h-7 flex-1 items-center justify-center gap-1.5 rounded-md border border-[var(--border)] bg-[var(--surface-elevated)] px-2 text-[11px] font-medium text-[var(--fg-muted)] hover:bg-[var(--surface-hover)] hover:text-[var(--fg)] cursor-pointer"
            title={t(lang, theme === "dark" ? "nav.theme_light" : "nav.theme_dark")}
          >
            {theme === "dark" ? (
              <Sun className="h-3.5 w-3.5 shrink-0" />
            ) : (
              <Moon className="h-3.5 w-3.5 shrink-0" />
            )}
            {!collapsed && (
              <span>{t(lang, theme === "dark" ? "nav.theme_light" : "nav.theme_dark")}</span>
            )}
          </button>
        </div>
      </div>
    </aside>
  );
}
