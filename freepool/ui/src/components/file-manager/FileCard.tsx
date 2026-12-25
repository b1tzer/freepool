// One grid card for every file surface. Same data, actions and
// states as FileRow — the list/grid toggle only changes the
// layout, never what an item can do.
import { fmtSize } from "@/lib/utils";
import { FileMenuButton } from "./FileContextMenu";
import { FileCheckbox } from "./FileCheckbox";
import { FileTypeIcon, FolderBadge } from "./FileIcon";
import { fileMenuItems, type FileItem, type FileMenuAction, type FileSurface } from "./types";

export function FileCard({
  item,
  variant,
  selectable,
  selected,
  selectionActive,
  onToggleSelect,
  onOpen,
  onAction,
  onContextMenu,
  readOnly,
}: {
  item: FileItem;
  variant: FileSurface;
  selectable: boolean;
  selected: boolean;
  selectionActive: boolean;
  onToggleSelect: (item: FileItem, e: React.MouseEvent) => void;
  onOpen: (item: FileItem) => void;
  onAction: (item: FileItem, action: FileMenuAction) => void;
  onContextMenu: (item: FileItem, x: number, y: number) => void;
  readOnly?: boolean;
}) {
  const menuItems = fileMenuItems(item, variant, !!readOnly);
  const showCheckbox = selectable && (selected || selectionActive);
  const meta =
    item.kind === "folder"
      ? `文件夹 · ${item.count ?? 0} 个文件`
      : item.backend
        ? `${fmtSize(item.size)} · ${item.backend}`
        : fmtSize(item.size);
  return (
    <div
      className="group relative flex cursor-pointer flex-col gap-2 rounded-xl border p-3 transition-colors hover:border-primary/40 hover:bg-accent/40"
      onClick={() => onOpen(item)}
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
      <span className="absolute top-2 right-2" onClick={(e) => e.stopPropagation()}>
        <FileMenuButton items={menuItems} onAction={(a) => onAction(item, a)} />
      </span>
      {item.kind === "folder" ? <FolderBadge size="lg" /> : <FileTypeIcon name={item.name} contentType={item.contentType} size="lg" />}
      <span className="w-full truncate text-sm font-medium" title={item.name}>
        {item.name}
      </span>
      <span className="text-xs text-muted-foreground tabular-nums">{meta}</span>
    </div>
  );
}
