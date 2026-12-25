// One checkbox for file rows and cards. A plain button (not a
// native input) so it can be styled with the design system's accent
// and show the indeterminate state with a minus icon.
import { Check, Minus } from "lucide-react";

export function FileCheckbox({
  checked,
  indeterminate,
  onToggle,
  label,
}: {
  checked: boolean;
  indeterminate?: boolean;
  onToggle: (e: React.MouseEvent) => void;
  label: string;
}) {
  return (
    <button
      type="button"
      role="checkbox"
      aria-checked={indeterminate ? "mixed" : checked}
      aria-label={label}
      onClick={(e) => {
        e.stopPropagation();
        onToggle(e);
      }}
      className={`flex size-4 shrink-0 items-center justify-center rounded border transition-colors ${
        checked || indeterminate
          ? "border-primary bg-primary text-primary-foreground"
          : "border-input bg-background hover:border-primary/60"
      }`}
    >
      {indeterminate ? <Minus className="size-3" /> : checked ? <Check className="size-3" /> : null}
    </button>
  );
}
