// The file-list sort controls as one unit: the sort-rule Select
// (name / size / time) and the sort-order Button (descending /
// ascending). Extracted from FileToolbar so every file surface
// shares the same controls; FileToolbar renders it only when the
// sort props are passed, and Recent does not pass them (no sorting
// there). Renders exactly what FileToolbar rendered inline: the
// two controls as siblings (a fragment, so the toolbar's flex
// gap-2 spacing is unchanged).
import { ArrowDownWideNarrow } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";

export type FileSortKey = "name" | "size" | "time";

export function FileSortControl({
  sortKey,
  onSortKeyChange,
  sortDesc,
  onSortDescChange,
}: {
  sortKey?: FileSortKey;
  onSortKeyChange?: (v: FileSortKey) => void;
  sortDesc?: boolean;
  onSortDescChange?: (v: boolean) => void;
}) {
  return (
    <>
      {sortKey !== undefined && onSortKeyChange && (
        <Select value={sortKey} onValueChange={(v) => onSortKeyChange(v as FileSortKey)}>
          <SelectTrigger className="w-32">
            <ArrowDownWideNarrow className="size-4 text-muted-foreground" />
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="name">按名称</SelectItem>
            <SelectItem value="size">按大小</SelectItem>
            <SelectItem value="time">按时间</SelectItem>
          </SelectContent>
        </Select>
      )}
      {sortDesc !== undefined && onSortDescChange && (
        <Button variant="outline" onClick={() => onSortDescChange(!sortDesc)}>
          {sortDesc ? "降序" : "升序"}
        </Button>
      )}
    </>
  );
}
