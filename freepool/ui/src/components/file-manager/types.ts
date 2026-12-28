// Shared file-manager model (v0.14.0).
//
// Every file surface in the app (Files, 最近使用, 已加星标, search
// results, Trash) renders the same item shape through the same
// components. Pages convert their API shapes into FileItem and hand
// behaviour back through onOpen / onAction / onBulkAction — they
// never render their own rows, menus or dialogs.
//
// Starred state lives on the item (FileRow.starred /
// FolderEntry.starred from the API) and flips through
// POST /api/files/:id/star — see lib/api.ts starItem.
import {
  Download,
  Folder as FolderIcon,
  Info,
  Move,
  Pencil,
  RotateCcw,
  Star,
  Trash2,
} from "lucide-react";
import type { LucideIcon } from "lucide-react";

import type { FileRow, FolderEntry, SearchResult } from "@/lib/types";

export type FileSurface = "files" | "trash" | "recent" | "starred" | "search";

// Sort key for the file list. Sorting is done by clicking a
// column header in list view (name / size / time); the toolbar
// carries no sort control.
export type FileSortKey = "name" | "size" | "time";

export type FileMenuAction =
  | "open"
  | "download"
  | "rename"
  | "move"
  | "delete"
  | "restore"
  | "purge"
  | "star"
  | "details";

export interface FileItem {
  id: string;
  kind: "file" | "folder";
  name: string;
  size: number;
  backend: string;
  status: string;
  createdAt: number;
  /** Last upload time (Unix seconds). Equals createdAt until the
      file is overwritten. Absent for folders and for rows written
      before the field existed; callers fall back to createdAt. */
  updatedAt?: number;
  deletedAt?: number | null;
  /** Folder: number of files inside. */
  count?: number;
  contentType?: string;
  starred?: boolean;
  /** Search results only: the containing folder ("" = root). */
  folderId?: string;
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
    // Rows written before updated_at existed (or a stale cached
    // response) omit it or send 0; those were last uploaded when
    // they were created.
    updatedAt: f.updated_at || f.created_at,
    deletedAt: f.deleted_at,
    contentType: f.content_type,
    starred: !!f.starred,
    folderId: f.folder_id,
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
    starred: !!f.starred,
    selectable: true,
  };
}

export function fileItemFromSearch(r: SearchResult): FileItem {
  return {
    id: r.id,
    kind: r.type,
    name: r.name,
    size: r.size,
    backend: r.backend,
    status: "",
    createdAt: r.created_at ?? r.updated_at,
    updatedAt: r.updated_at,
    starred: !!r.starred,
    folderId: r.folder_id,
    selectable: true,
  };
}

// Drop no-op filter: keep only the items that would actually
// change location when dropped on targetId. An item already in
// the target folder, and a folder dropped onto itself, change
// nothing — dropping them must not call the move API at all.
// The parent of an item is its folderId when present (files
// carry it); otherwise it is the folder being viewed
// (currentFolderId, "" = root). Items whose parent is unknown
// are kept: the server is the final check.
export function filterMoveTargets(items: FileItem[], targetId: string, currentFolderId?: string): FileItem[] {
  return items.filter((it) => {
    if (it.kind === "folder" && it.id === targetId) return false;
    const parent = it.folderId ?? currentFolderId;
    if (parent !== undefined && parent === targetId) return false;
    return true;
  });
}

export interface FileMenuItem {
  id: FileMenuAction;
  label: string;
  icon: LucideIcon;
  destructive?: boolean;
  disabled?: boolean;
}

function starMenuItem(item: FileItem, readOnly: boolean): FileMenuItem {
  return {
    id: "star",
    label: item.starred ? "取消星标" : "加星标",
    icon: Star,
    disabled: readOnly,
  };
}

// One menu definition for every file surface. The overflow button
// and the right-click menu render the same items from this builder,
// so the two can never drift apart.
export function fileMenuItems(item: FileItem, surface: FileSurface, readOnly: boolean): FileMenuItem[] {
  if (surface === "trash") {
    if (item.kind === "folder") {
      return [
        { id: "open", label: "打开", icon: FolderIcon },
        starMenuItem(item, readOnly),
      ];
    }
    return [
      { id: "restore", label: "恢复", icon: RotateCcw, disabled: readOnly },
      { id: "purge", label: "彻底删除", icon: Trash2, destructive: true, disabled: readOnly },
      { id: "details", label: "详情", icon: Info },
      starMenuItem(item, readOnly),
    ];
  }
  if (item.kind === "folder") {
    return [
      { id: "open", label: "打开", icon: FolderIcon },
      { id: "rename", label: "重命名", icon: Pencil, disabled: readOnly },
      { id: "move", label: "移动", icon: Move, disabled: readOnly },
      { id: "delete", label: "删除", icon: Trash2, destructive: true, disabled: readOnly },
      starMenuItem(item, readOnly),
    ];
  }
  return [
    { id: "download", label: "下载", icon: Download },
    { id: "details", label: "详情", icon: Info },
    { id: "rename", label: "重命名", icon: Pencil, disabled: readOnly },
    { id: "move", label: "移动", icon: Move, disabled: readOnly },
    { id: "delete", label: "删除", icon: Trash2, destructive: true, disabled: readOnly },
    starMenuItem(item, readOnly),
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
