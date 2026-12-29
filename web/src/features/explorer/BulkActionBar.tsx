import { Copy, Trash2, X } from "lucide-react";
import { Button } from "@/components/ui/button";
import { t } from "@/lib/i18n";

interface BulkActionBarProps {
  lang: string;
  count: number;
  onCopy: () => void;
  onDelete: () => void;
  onClear: () => void;
}

export function BulkActionBar({ lang, count, onCopy, onDelete, onClear }: BulkActionBarProps) {
  if (count === 0) return null;
  return (
    <div
      className="oss-fade-enter flex flex-wrap items-center justify-between gap-2 rounded-lg border border-[var(--border-strong)] bg-[var(--surface-elevated)] px-3 py-2"
      style={{ boxShadow: "var(--shadow)" }}
    >
      <span className="text-xs font-medium text-[var(--fg)]">
        {t(lang, "bulk.selected", { count })}
      </span>
      <div className="flex items-center gap-1.5">
        <Button size="sm" variant="outline" onClick={onCopy}>
          <Copy className="h-3.5 w-3.5" />
          {t(lang, "bulk.copy")}
        </Button>
        <Button size="sm" variant="destructive" onClick={onDelete}>
          <Trash2 className="h-3.5 w-3.5" />
          {t(lang, "bulk.delete")}
        </Button>
        <Button size="sm" variant="ghost" onClick={onClear}>
          <X className="h-3.5 w-3.5" />
          {t(lang, "bulk.clear")}
        </Button>
      </div>
    </div>
  );
}
