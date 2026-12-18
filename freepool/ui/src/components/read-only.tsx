// Read-only mode helper (v0.8.0): while a migration runs, all writes
// return 503 and the UI must disable write buttons with a tooltip
// explaining why. A disabled <button> never fires hover events, so the
// tooltip trigger is a wrapping <span> around the (disabled) child.
import type { ReactNode } from "react";

import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";

export const READ_ONLY_TIP = "迁移进行中，当前为只读模式，写操作已暂停";

export function RoButton({
  readOnly,
  tip = READ_ONLY_TIP,
  children,
}: {
  readOnly?: boolean;
  tip?: string;
  children: ReactNode;
}) {
  if (!readOnly) return <>{children}</>;
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className="inline-flex cursor-not-allowed">{children}</span>
      </TooltipTrigger>
      <TooltipContent>{tip}</TooltipContent>
    </Tooltip>
  );
}
