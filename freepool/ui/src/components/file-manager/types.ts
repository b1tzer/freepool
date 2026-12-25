// Shared file-manager model (v0.13.0).
//
// Every file surface in the app (Files, per-device files, Trash)
// renders the same item shape through the same components. Pages
// convert their API shapes into FileItem and hand behaviour back
// through onOpen / onAction / onBulkAction — they never render
// their own rows, menus or dialogs.
import {
  Download,
  Folder as FolderIcon,
  Move,
  Pencil,
  RotateCcw,
  Trash2,
} from "lucide-react";
import type { LucideIcon } from "lucide-react";

import type { BackendFileView, FileRow, FolderEntry } from "@/lib/types";

export type FileSurface = "files" | "device" | "trash";

export type FileMenuAction = "open" | "download" | "rename" | "move" | "delete" | "restore" | "purge";

export interface FileItem {
  id: string;
  kind: "file" | "folder";
  name: string;
  size: number;
  backend: string;
  status: string;
  createdAt: number;
  deletedAt?: number | null;
  /** Folder: number of files inside. */
  count?: number;
  /** Second line under the name (device view: virtual path). */
  sub?: string;
  contentType?: string;
  /** Trash folders cannot be selected for bulk restore/purge. */
  selectable?: boolean;
}

export function fileItemFromRow(f: FileRow): FileItem {
  return {
    id: f.id,
    kind: "file",
    name: f.name,
    size: f.size,
    backend: f.backend,
    status: f.status,
    createdAt: f.created_at,
    deletedAt: f.deleted_at,
    contentType: f.content_type,
    selectable: true,
  };
}

export function folderItemFromEntry(f: FolderEntry): FileItem {
  return {
    id: f.id,
    kind: "folder",
    name: f.name,
    size: f.size,
    backend: "",
    status: "",
    createdAt: 0,
    count: f.count,
    selectable: true,
  };
}

export function fileItemFromBackend(f: BackendFileView): FileItem {
  return {
    id: f.id,
    kind: "file",
    name: f.name,
    size: f.size,
    backend: f.backend,
    status: f.status,
    createdAt: f.created_at,
    sub: f.path,
    contentType: f.content_type,
    selectable: true,
  };
}

export interface FileMenuItem {
  id: FileMenuAction;
  label: string;
  icon: LucideIcon;
  destructive?: boolean;
  disabled?: boolean;
}

// One menu definition for every file surface. The overflow button
// and the right-click menu render the same items from this builder,
// so the two can never drift apart.
export function fileMenuItems(item: FileItem, surface: FileSurface, readOnly: boolean): FileMenuItem[] {
  if (surface === "trash") {
    if (item.kind === "folder") {
      return [{ id: "open", label: "打开", icon: FolderIcon }];
    }
    return [
      { id: "restore", label: "恢复", icon: RotateCcw, disabled: readOnly },
      { id: "purge", label: "彻底删除", icon: Trash2, destructive: true, disabled: readOnly },
    ];
  }
  if (item.kind === "folder") {
    return [
      { id: "open", label: "打开", icon: FolderIcon },
      { id: "rename", label: "重命名", icon: Pencil, disabled: readOnly },
      { id: "move", label: "移动", icon: Move, disabled: readOnly },
      { id: "delete", label: "删除", icon: Trash2, destructive: true, disabled: readOnly },
    ];
  }
  return [
    { id: "download", label: "下载", icon: Download },
    { id: "rename", label: "重命名", icon: Pencil, disabled: readOnly },
    { id: "move", label: "移动", icon: Move, disabled: readOnly },
    { id: "delete", label: "删除", icon: Trash2, destructive: true, disabled: readOnly },
  ];
}

export type FileBulkAction = "move" | "delete" | "restore" | "purge";

export function fileBulkActions(surface: FileSurface): { id: FileBulkAction; label: string; icon: LucideIcon; destructive?: boolean }[] {
  if (surface === "trash") {
    return [
      { id: "restore", label: "恢复", icon: RotateCcw },
      { id: "purge", label: "彻底删除", icon: Trash2, destructive: true },
    ];
  }
  return [
    { id: "move", label: "移动", icon: Move },
    { id: "delete", label: "删除", icon: Trash2, destructive: true },
  ];
}
