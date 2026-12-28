// One grid card for every file surface. Same data, actions and
// states as FileRow — the list/grid toggle only changes the
// layout, never what an item can do. The star button sits fixed
// at the card top-right, left of the menu button, and is always
// rendered so starring never shifts layout. Size stays under the
// name (no columns here, no duplication).
import { useState } from "react";

import { cn } from "@/lib/utils";
import { fmtSize } from "@/lib/utils";
import { FileMenuButton } from "./FileContextMenu";
import { FileCheckbox } from "./FileCheckbox";
import { FileTypeIcon, FolderBadge } from "./FileIcon";
import { StarButton } from "./StarButton";
import { fileMenuItems, type FileItem, type FileMenuAction, type FileSurface } from "./types";

export function FileCard({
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
}) {
  const menuItems = fileMenuItems(item, variant, !!readOnly);
  const showCheckbox = selectable && (selected || selectionActive);
  const isDropTarget = item.kind === "folder" && dropTargetId === item.id;
  // While this card is being dragged its source dims slightly;
  // the drag ghost itself is the chip set in FileList.
  const [dragging, setDragging] = useState(false);
  const meta =
    item.kind === "folder"
      ? `${fmtSize(item.size)} · ${item.count ?? 0} 个文件`
      : item.backend
        ? `${fmtSize(item.size)} · ${item.backend}`
        : fmtSize(item.size);
  return (
    <div
      data-item-id={item.id}
      data-drop-folder-id={item.kind === "folder" ? item.id : undefined}
      onDragOver={
        item.kind === "folder"
          ? (e) => {
              e.preventDefault();
              onDragOverFolder(item.id);
            }
          : undefined
      }
      onDragLeave={item.kind === "folder" ? () => onDragOverFolder("") : undefined}
      onDrop={
        item.kind === "folder"
          ? (e) => {
              e.preventDefault();
              onDropOnFolder(item.id, e);
            }
          : undefined
      }
      onTouchStart={(e) => onTouchStartItem(item, e)}
      className={cn(
        "group relative flex cursor-pointer flex-col gap-2 rounded-xl border p-3 transition-colors hover:border-primary/40 hover:bg-accent/40",
        selected && "border-primary/60 bg-primary/5",
        dragging && "opacity-60",
        isDropTarget && "border-primary/60 bg-primary/10 outline-2 outline-primary/40",
      )}
      onClick={() => onSelect(item)}
      onDoubleClick={() => onDoubleClick(item)}
      onContextMenu={(e) => {
        e.preventDefault();
        onContextMenu(item, e.clientX, e.clientY);
      }}
    >
      {selectable && (
        <span
          className={`absolute top-2 left-2 z-10 ${showCheckbox ? "" : "opacity-0 transition-opacity group-hover:opacity-100"}`}
        >
          <FileCheckbox
            checked={selected}
            onToggle={(e) => onToggleSelect(item, e)}
            label={`选择 ${item.name}`}
          />
        </span>
      )}
      <span className="absolute top-2 right-11 z-10" onClick={(e) => e.stopPropagation()}>
        <StarButton
          starred={item.starred}
          disabled={readOnly}
          onToggle={() => onToggleStar(item)}
          label={item.starred ? `取消星标 ${item.name}` : `加星标 ${item.name}`}
        />
      </span>
      <span className="absolute top-2 right-2" onClick={(e) => e.stopPropagation()}>
        <FileMenuButton items={menuItems} onAction={(a) => onAction(item, a)} />
      </span>
      {item.kind === "folder" ? <FolderBadge size="lg" /> : <FileTypeIcon name={item.name} contentType={item.contentType} size="lg" />}
      {/* Only the file NAME is a drag-to-move handle: pressing
          anywhere else on the card starts a rubber-band box
          (see FileList). */}
      <span
        className={cn(
          "w-full truncate text-sm font-medium",
          !readOnly && selectable && "cursor-grab active:cursor-grabbing",
        )}
        title={item.name}
        data-drag-handle
        draggable={!readOnly && selectable}
        onDragStart={(e) => {
          setDragging(true);
          onDragStartItem(item, e);
        }}
        onDragEnd={() => setDragging(false)}
      >
        {item.name}
      </span>
      <span className="text-xs text-muted-foreground tabular-nums">{meta}</span>
    </div>
  );
}
