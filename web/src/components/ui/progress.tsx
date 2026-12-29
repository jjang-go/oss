import { cn } from "@/lib/utils";

interface ProgressProps {
  value: number;
  className?: string;
  variant?: "default" | "success" | "danger";
}

export function Progress({ value, className, variant = "default" }: ProgressProps) {
  const clamped = Math.max(0, Math.min(100, value));
  const barColor =
    variant === "success"
      ? "bg-[var(--success)]"
      : variant === "danger"
        ? "bg-[var(--danger)]"
        : "bg-[var(--brand)]";

  return (
    <div className={cn("h-1.5 w-full overflow-hidden rounded-full bg-[var(--surface-hover)]", className)}>
      <div
        className={cn("h-full rounded-full transition-all duration-200", barColor)}
        style={{ width: `${clamped}%` }}
      />
    </div>
  );
}
