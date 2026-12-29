import * as React from "react";
import { cva, type VariantProps } from "class-variance-authority";
import { cn } from "@/lib/utils";

const badgeVariants = cva(
  "inline-flex items-center rounded-md px-2 py-0.5 text-xs font-medium",
  {
    variants: {
      variant: {
        default: "bg-sky-500/20 text-sky-300 border border-sky-500/30",
        secondary: "bg-slate-800 text-slate-300 border border-slate-700",
        success: "bg-emerald-500/20 text-emerald-300 border border-emerald-500/30",
        destructive: "bg-rose-500/20 text-rose-300 border border-rose-500/30",
      },
    },
    defaultVariants: {
      variant: "default",
    },
  },
);

export interface BadgeProps
  extends React.HTMLAttributes<HTMLSpanElement>,
    VariantProps<typeof badgeVariants> {}

export function Badge({ className, variant, ...props }: BadgeProps) {
  return <span className={cn(badgeVariants({ variant }), className)} {...props} />;
}
