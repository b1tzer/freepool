// Capacity bar (v0.14.0). Colour by threshold — <70% accent,
// ≥70% amber, ≥85% red — and NO vertical line at the write-stop:
// the write-stop fraction is a setting (default 100%) used for
// available-capacity math and the read-only decision. Over-limit
// backends render red with a 只读 badge (see Storage).
//
// v0.14.5: heightClassName and ariaLabel (overview bar exposes
// role="img" + 已用容量占比). v0.14.9: all bars are 8px (h-2); the
// overview h-3 override was removed.
import { cn } from "@/lib/utils";

export function capacityBarClass(pct: number): string {
  if (pct >= 85) return "bg-red-500";
  if (pct >= 70) return "bg-amber-500";
  return "bg-primary";
}

export function CapacityBar({
  pct,
  className,
  heightClassName = "h-2",
  ariaLabel,
}: {
  pct: number;
  className?: string;
  heightClassName?: string;
  ariaLabel?: string;
}) {
  return (
    <div
      className={cn("w-full overflow-hidden rounded-full bg-primary/15", heightClassName, className)}
      {...(ariaLabel ? { role: "img", "aria-label": ariaLabel } : {})}
    >
      <div className={cn("h-full transition-all", capacityBarClass(pct))} style={{ width: `${Math.min(100, pct)}%` }} />
    </div>
  );
}
