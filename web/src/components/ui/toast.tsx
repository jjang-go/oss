import { CheckCircle2, Info, X, XCircle } from "lucide-react";
import { cn } from "@/lib/utils";

export interface ToastItem {
  id: string;
  message: string;
  variant: "info" | "success" | "error";
}

interface ToastStackProps {
  items: ToastItem[];
  onDismiss: (id: string) => void;
}

export function ToastStack({ items, onDismiss }: ToastStackProps) {
  if (items.length === 0) return null;
  return (
    <div className="fixed bottom-4 right-4 z-[60] flex w-full max-w-xs flex-col gap-2">
      {items.map((toast) => (
        <div
          key={toast.id}
          className={cn(
            "oss-fade-enter flex items-start gap-2.5 rounded-lg border px-3 py-2.5 text-xs",
            toast.variant === "error"
              ? "border-[var(--danger)]/40 bg-[var(--surface-elevated)] text-[var(--fg)]"
              : toast.variant === "success"
                ? "border-[var(--success)]/40 bg-[var(--surface-elevated)] text-[var(--fg)]"
                : "border-[var(--border)] bg-[var(--surface-elevated)] text-[var(--fg)]",
          )}
          style={{ boxShadow: "var(--shadow)" }}
        >
          {toast.variant === "success" ? (
            <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--success)]" />
          ) : toast.variant === "error" ? (
            <XCircle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--danger)]" />
          ) : (
            <Info className="mt-0.5 h-3.5 w-3.5 shrink-0 text-[var(--brand)]" />
          )}
          <span className="min-w-0 flex-1 break-words leading-relaxed">{toast.message}</span>
          <button
            type="button"
            onClick={() => onDismiss(toast.id)}
            className="text-[var(--fg-subtle)] hover:text-[var(--fg)] cursor-pointer"
          >
            <X className="h-3.5 w-3.5" />
          </button>
        </div>
      ))}
    </div>
  );
}
