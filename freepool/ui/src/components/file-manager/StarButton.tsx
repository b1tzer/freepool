// Star toggle button (v0.14.0). Starred = filled amber star,
// always visible. Unstarred = outline star, shown on hover on
// desktop and translucent on touch, so the column never shifts
// layout when the state flips — the button is always rendered.
import { Star } from "lucide-react";

import { cn } from "@/lib/utils";

export function StarButton({
  starred,
  disabled,
  onToggle,
  label,
}: {
  starred?: boolean;
  disabled?: boolean;
  onToggle: (e: React.MouseEvent) => void;
  label: string;
}) {
  return (
    <button
      type="button"
      aria-label={label}
      aria-pressed={!!starred}
      disabled={disabled}
      onClick={(e) => {
        e.stopPropagation();
        onToggle(e);
      }}
      className={cn(
        "flex size-8 shrink-0 items-center justify-center rounded-md transition-opacity hover:bg-accent",
        starred
          ? "text-amber-500 opacity-100"
          : "text-muted-foreground opacity-60 hover:text-foreground md:opacity-0 md:group-hover:opacity-100",
      )}
    >
      <Star className="size-4" fill={starred ? "currentColor" : "none"} />
      <span className="sr-only">{label}</span>
    </button>
  );
}
