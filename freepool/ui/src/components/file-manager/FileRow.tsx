// One list row for every file surface. Columns depend on the
// surface; the name cell, icon badge, checkbox and menu are the
// same everywhere. Clicking the row opens the item (folder
// navigates, file downloads); the checkbox toggles selection
// (Shift-click selects a range — handled by FileList).
import { TableCell, TableRow } from "@/components/ui/table";
import { fmtSize, fmtTime } from "@/lib/utils";
import { FileMenuButton } from "./FileContextMenu";
import { FileCheckbox } from "./FileCheckbox";
import { FileTypeIcon, FolderBadge } from "./FileIcon";
import { fileMenuItems, type FileItem, type FileMenuAction, type FileSurface } from "./types";

export function FileRow({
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
  const nameCell = (
    <span className="flex items-center gap-2">
      {item.kind === "folder" ? (
        <FolderBadge size="sm" />
      ) : (
        <FileTypeIcon name={item.name} contentType={item.contentType} size="sm" />
      )}
      <span className="min-w-0">
        <span className="block truncate font-medium">{item.name}</span>
        {item.kind === "folder" && item.count !== undefined && (
          <span className="block text-xs text-muted-foreground">文件夹 · {item.count} 个文件</span>
        )}
        {item.sub && (
          <span className="block truncate text-xs text-muted-foreground" title={item.sub}>
            {item.sub}
          </span>
        )}
      </span>
    </span>
  );
  return (
    <TableRow
      data-state={selected ? "selected" : undefined}
      className="group"
      onContextMenu={(e) => {
        e.preventDefault();
        onContextMenu(item, e.clientX, e.clientY);
      }}
    >
      {/* The checkbox cell always renders (even for non-selectable
          rows) so columns stay aligned with the header. */}
      <TableCell className="w-10">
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
      <TableCell>
        {/* Only folders open from the list row; files open from the
            grid card or the menu's 下载 (as before). */}
        {item.kind === "folder" ? (
          <button className="flex w-full items-center gap-2 text-left hover:underline" onClick={() => onOpen(item)}>
            {nameCell}
          </button>
        ) : (
          nameCell
        )}
      </TableCell>
      <TableCell className="tabular-nums">{fmtSize(item.size)}</TableCell>
      {variant !== "device" && <TableCell>{item.backend}</TableCell>}
      {variant === "files" && <TableCell>{item.kind === "file" ? (item.status === "completed" ? "已完成" : item.status) : ""}</TableCell>}
      {variant === "trash" ? (
        <TableCell>{item.deletedAt ? fmtTime(item.deletedAt) : ""}</TableCell>
      ) : (
        <TableCell>{item.createdAt ? fmtTime(item.createdAt) : ""}</TableCell>
      )}
      <TableCell>
        <span onClick={(e) => e.stopPropagation()}>
          <FileMenuButton items={menuItems} onAction={(a) => onAction(item, a)} />
        </span>
      </TableCell>
    </TableRow>
  );
}
