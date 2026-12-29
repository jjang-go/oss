import * as React from "react";
import { X } from "lucide-react";
import { cn } from "@/lib/utils";

interface SheetProps {
  open: boolean;
  onClose: () => void;
  title: string;
  subtitle?: string;
  headerExtra?: React.ReactNode;
  className?: string;
  children: React.ReactNode;
}

export function Sheet({
  open,
  onClose,
  title,
  subtitle,
  headerExtra,
  className,
  children,
}: SheetProps) {
  React.useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);

  if (!open) return null;
  return (
    <aside
      className={cn(
        "oss-sheet-enter flex h-full w-full shrink-0 flex-col border-l border-[var(--border)] bg-[var(--surface)] lg:w-[420px]",
        className,
      )}
    >
      <div className="flex items-start justify-between gap-2 border-b border-[var(--border)] px-4 py-3">
        <div className="min-w-0 flex-1">
          <h3 className="truncate font-mono text-xs font-semibold text-[var(--fg)]">{title}</h3>
          {subtitle && (
            <p className="mt-0.5 truncate text-[11px] text-[var(--fg-subtle)]">{subtitle}</p>
          )}
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {headerExtra}
          <button
            type="button"
            onClick={onClose}
            className="rounded-md p-1 text-[var(--fg-subtle)] transition-colors hover:bg-[var(--surface-hover)] hover:text-[var(--fg)] cursor-pointer"
            aria-label="Close"
          >
            <X className="h-4 w-4" />
          </button>
        </div>
      </div>
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">{children}</div>
    </aside>
  );
}
