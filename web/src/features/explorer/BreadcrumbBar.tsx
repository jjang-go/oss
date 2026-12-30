import { ChevronRight, Copy, Database } from "lucide-react";
import { t } from "@/lib/i18n";

interface BreadcrumbBarProps {
  lang: string;
  bucket: string;
  prefix: string;
  onNavigate: (prefix: string) => void;
  onCopyPath: () => void;
}

export function BreadcrumbBar({ lang, bucket, prefix, onNavigate, onCopyPath }: BreadcrumbBarProps) {
  const segments = prefix.split("/").filter(Boolean);

  return (
    <nav className="flex min-w-0 items-center gap-1 text-xs" aria-label="Breadcrumb">
      <button
        type="button"
        onClick={() => onNavigate("")}
        className="inline-flex shrink-0 items-center gap-1.5 rounded-md px-1.5 py-1 font-medium text-[var(--fg)] transition-colors hover:bg-[var(--surface-hover)] cursor-pointer"
      >
        <Database className="h-3.5 w-3.5 text-[var(--fg-subtle)]" />
        <span className="max-w-[160px] truncate">{bucket}</span>
      </button>

      {segments.map((seg, idx) => {
        const target = `${segments.slice(0, idx + 1).join("/")}/`;
        const isLast = idx === segments.length - 1;
        return (
          <div key={target} className="flex min-w-0 items-center gap-1">
            <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[var(--fg-subtle)]" />
            <button
              type="button"
              onClick={() => onNavigate(target)}
              className={`max-w-[180px] truncate rounded-md px-1.5 py-1 font-mono transition-colors hover:bg-[var(--surface-hover)] cursor-pointer ${
                isLast ? "font-medium text-[var(--fg)]" : "text-[var(--fg-muted)]"
              }`}
            >
              {seg}
            </button>
          </div>
        );
      })}

      <button
        type="button"
        onClick={onCopyPath}
        title={t(lang, "toolbar.copy_path")}
        className="ml-1 shrink-0 rounded-md p-1 text-[var(--fg-subtle)] transition-colors hover:bg-[var(--surface-hover)] hover:text-[var(--fg)] cursor-pointer"
      >
        <Copy className="h-3 w-3" />
      </button>
    </nav>
  );
}
