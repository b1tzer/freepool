// One list row for every file surface. Columns (desktop):
// 34px checkbox, name, 36px star, 100px size, 104px backend,
// 142px time, 70px row-end. Mobile shows only checkbox, name and
// star — the other columns hide and a compact "size · time" line
// appears under the name. The name is a single truncated line;
// the folder's item count sits after the name in muted text, never
// in the size column (folder sizes are the recursive total from
// the server, 0 B when empty).
//
// Interaction: single-click selects, double-click opens a folder
// or renames a file (the page decides), F2 renames (handled in
// FileList). Dragging a row onto a folder or a breadcrumb moves it.
import { useState } from "react";

import { TableCell, TableRow } from "@/components/ui/table";
import { cn } from "@/lib/utils";
import { fmtSize, fmtTime, fmtTimeRelative, fmtTimeShort } from "@/lib/utils";
import { FileMenuButton } from "./FileContextMenu";
import { FileCheckbox } from "./FileCheckbox";
import { FileTypeIcon, FolderBadge } from "./FileIcon";
import { StarButton } from "./StarButton";
import { fileMenuItems, type FileItem, type FileMenuAction, type FileSurface } from "./types";

export function FileRow({
  item,
  variant,
  selectable,
  selected,
  selectionActive,
  onToggleSelect,
  onSelect,
  onDoubleClick,
  onAction,
  onToggleStar,
  onContextMenu,
  onDragStartItem,
  onDragOverFolder,
  onDropOnFolder,
  dropTargetId,
  onTouchStartItem,
  readOnly,
  timeFormat,
}: {
  item: FileItem;
  variant: FileSurface;
  selectable: boolean;
  selected: boolean;
  selectionActive: boolean;
  onToggleSelect: (item: FileItem, e: React.MouseEvent) => void;
  onSelect: (item: FileItem) => void;
  onDoubleClick: (item: FileItem) => void;
  onAction: (item: FileItem, action: FileMenuAction) => void;
  onToggleStar: (item: FileItem) => void;
  onContextMenu: (item: FileItem, x: number, y: number) => void;
  onDragStartItem: (item: FileItem, e: React.DragEvent) => void;
  onDragOverFolder: (id: string) => void;
  onDropOnFolder: (id: string, e: React.DragEvent) => void;
  dropTargetId?: string | null;
  onTouchStartItem: (item: FileItem, e: React.TouchEvent) => void;
  readOnly?: boolean;
  // "relative": "今天 HH:MM" / "昨天 HH:MM" (Recent page only).
  // Unset: the default absolute formats, unchanged.
  timeFormat?: "relative";
}) {
  const menuItems = fileMenuItems(item, variant, !!readOnly);
  const showCheckbox = selectable && (selected || selectionActive);
  const isDropTarget = item.kind === "folder" && dropTargetId === item.id;
  // While this row is being dragged its source dims slightly;
  // the drag ghost itself is the chip set in FileList.
  const [dragging, setDragging] = useState(false);
  // List time is the last upload time; rows written before
  // updated_at existed fall back to the creation time. Trash
  // shows when the file was deleted instead.
  const timeValue =
    variant === "trash" ? item.deletedAt : (item.updatedAt || item.createdAt);
  const fmtTimeCell = (ts: number) =>
    timeFormat === "relative" ? fmtTimeRelative(ts) : fmtTime(ts);
  const fmtTimeCellShort = (ts: number) =>
    timeFormat === "relative" ? fmtTimeRelative(ts) : fmtTimeShort(ts);
  return (
    <TableRow
      data-item-id={item.id}
      data-state={selected ? "selected" : undefined}
      data-drop-folder-id={item.kind === "folder" ? item.id : undefined}
      onDragOver={
        item.kind === "folder"
          ? (e) => {
              e.preventDefault();
              onDragOverFolder(item.id);
            }
          : undefined
      }
      onDragLeave={
        item.kind === "folder"
          ? () => onDragOverFolder("")
          : undefined
      }
      onDrop={
        item.kind === "folder"
          ? (e) => {
              e.preventDefault();
              onDropOnFolder(item.id, e);
            }
          : undefined
      }
      onTouchStart={(e) => onTouchStartItem(item, e)}
      className={cn("group", dragging && "opacity-60", isDropTarget && "bg-primary/10 outline-2 outline-primary/40")}
      onClick={() => onSelect(item)}
      onDoubleClick={() => onDoubleClick(item)}
      onContextMenu={(e) => {
        e.preventDefault();
        onContextMenu(item, e.clientX, e.clientY);
      }}
    >
      {/* The checkbox cell always renders (even for non-selectable
          rows) so columns stay aligned with the header, and its
          space is reserved so selecting never shifts layout. */}
      <TableCell className="w-[34px] px-1">
        {selectable && (
          <span className={showCheckbox ? undefined : "opacity-0 transition-opacity group-hover:opacity-100"}>
            <FileCheckbox
              checked={selected}
              onToggle={(e) => onToggleSelect(item, e)}
              label={`选择 ${item.name}`}
            />
          </span>
        )}
      </TableCell>
      <TableCell className="min-w-0">
        <span className="flex min-w-0 items-center gap-2">
          {item.kind === "folder" ? (
            <FolderBadge size="sm" />
          ) : (
            <FileTypeIcon name={item.name} contentType={item.contentType} size="sm" />
          )}
          <span className="min-w-0">
            {/* Only the file NAME is a drag-to-move handle: pressing
                anywhere else on the row starts a rubber-band box
                (see FileList). */}
            <span
              className={cn(
                "block truncate font-medium",
                !readOnly && selectable && "cursor-grab active:cursor-grabbing",
              )}
              data-drag-handle
              draggable={!readOnly && selectable}
              onDragStart={(e) => {
                setDragging(true);
                onDragStartItem(item, e);
              }}
              onDragEnd={() => setDragging(false)}
            >
              {item.name}
              {item.kind === "folder" && item.count !== undefined && (
                <span className="ml-2 text-xs font-normal text-muted-foreground">{item.count} 个文件</span>
              )}
            </span>
            {/* Mobile narrow view: size · time under the name. */}
            <span className="block text-xs text-muted-foreground tabular-nums md:hidden">
              {fmtSize(item.size)} · {timeValue ? fmtTimeCellShort(timeValue) : ""}
            </span>
          </span>
        </span>
      </TableCell>
      <TableCell className="w-9 px-1">
        <StarButton
          starred={item.starred}
          disabled={readOnly}
          onToggle={() => onToggleStar(item)}
          label={item.starred ? `取消星标 ${item.name}` : `加星标 ${item.name}`}
        />
      </TableCell>
      <TableCell className="hidden w-[100px] tabular-nums md:table-cell">{fmtSize(item.size)}</TableCell>
      <TableCell className="hidden w-[104px] truncate md:table-cell">{item.backend || "—"}</TableCell>
      <TableCell className="hidden w-[142px] tabular-nums md:table-cell">
        {timeValue ? fmtTimeCell(timeValue) : ""}
      </TableCell>
      <TableCell className="w-[70px]">
        <span onClick={(e) => e.stopPropagation()}>
          <FileMenuButton items={menuItems} onAction={(a) => onAction(item, a)} />
        </span>
      </TableCell>
    </TableRow>
  );
}
