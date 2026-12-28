// Selection bar (Option B — top toolbar swap, Google Drive /
// GitHub / Notion): when files are selected, the page renders
// this in place of the FileToolbar, in the same strip above the
// list. Same row layout (flex, gap-2, 36px buttons) so swapping
// never shifts the list below it. It shows the selection count,
// the bulk actions for the surface (移动 / 删除, or 恢复 /
// 彻底删除 on Trash; the destructive one keeps the destructive
// style), and a 取消选择 button that asks the page to clear the
// selection. The whole normal toolbar is replaced while a
// selection is active — that is the accepted trade-off of this
// option: upload, new folder, scope and the view toggle are
// hidden until the selection is cleared.
//
// Swap animation: this bar and FileToolbar both carry the same
// enter animation on their root div — fade in and slide down 4px
// over 200ms, ease-out, motion-safe — so the toolbar swap
// animates in both directions when the page swaps one bar for
// the other on mount.
import { Button } from "@/components/ui/button";
import {
  fileBulkActions,
  type FileBulkAction,
  type FileItem,
  type FileSurface,
} from "./types";

export function FileSelectionBar({
  items,
  variant,
  readOnly,
  onBulkAction,
  onClearSelection,
}: {
  items: FileItem[];
  variant: FileSurface;
  readOnly?: boolean;
  onBulkAction: (action: FileBulkAction, items: FileItem[]) => void;
  onClearSelection: () => void;
}) {
  const bulkActions = fileBulkActions(variant);
  return (
    <div className="flex flex-wrap items-center gap-2 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-top-1 motion-safe:duration-200 motion-safe:ease-out">
      <span className="text-sm font-medium">已选 {items.length} 项</span>
      {bulkActions.map((a) => {
        const Icon = a.icon;
        return (
          <Button
            key={a.id}
            variant={a.destructive ? "destructive" : "outline"}
            disabled={readOnly}
            onClick={() => onBulkAction(a.id, items)}
          >
            <Icon className="size-4" />
            {a.label}
          </Button>
        );
      })}
      <Button variant="ghost" onClick={onClearSelection}>
        取消选择
      </Button>
    </div>
  );
}
