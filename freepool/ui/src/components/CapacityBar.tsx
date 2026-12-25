// Capacity bar (v0.14.0). Colour by threshold — <70% accent,
// ≥70% amber, ≥85% red — and NO 85% vertical line: the 85% value
// is only used for available-capacity math and the read-only
// decision. Over-limit backends render red with a 只读 badge
// (see Storage).
import { cn } from "@/lib/utils";

export function capacityBarClass(pct: number): string {
  if (pct >= 85) return "bg-red-500";
  if (pct >= 70) return "bg-amber-500";
  return "bg-primary";
}

export function CapacityBar({ pct, className }: { pct: number; className?: string }) {
  return (
    <div className={cn("h-2 w-full overflow-hidden rounded-full bg-primary/15", className)}>
      <div className={cn("h-full transition-all", capacityBarClass(pct))} style={{ width: `${Math.min(100, pct)}%` }} />
    </div>
  );
}
