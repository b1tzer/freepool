// The listing surface: table (list) or grid, with multi-select,
// a right-click context menu, drag-drop upload, drag-to-move,
// rubber-band selection and loading skeletons. Pages pass
// already-sorted items and handle open / action / bulk; this
// component owns only presentation and selection state, and
// reports the selection to the page (onSelectionChange) so the
// page can swap the toolbar above the list for the selection
// bar while anything is selected (Option B).
//
// Selection: checkboxes on rows/cards (visible on hover, always
// visible once anything is selected), Shift-click selects a range,
// header checkbox selects all, single-click selects one item.
// Drag draws a rubber-band box (plain drag replaces the
// selection, Ctrl/⌘ appends, Shift range-appends, Esc cancels);
// the box can start anywhere on a row/card except on the file
// NAME — dragging a name is drag-to-move instead. There is no
// floating bulk bar: the page swaps the toolbar above the list
// for the selection bar while anything is selected, so the
// list layout never shifts either.
import { ArrowDown, ArrowUp, ArrowUpDown, Upload } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { cn } from "@/lib/utils";
import { FileCard } from "./FileCard";
import { FileCheckbox } from "./FileCheckbox";
import { FileContextMenu, type ContextMenuState } from "./FileContextMenu";
import { FileRow } from "./FileRow";
import {
  fileMenuItems,
  filterMoveTargets,
  type FileItem,
  type FileMenuAction,
  type FileSortKey,
  type FileSurface,
} from "./types";

interface BoxRect {
  x0: number;
  y0: number;
  x1: number;
  y1: number;
}

// Compact drag ghost: a small chip (icon + name, or "N 个项目"
// for a multi-selection) that tracks the pointer tightly. The
// browser's default ghost is a snapshot of the whole row and
// feels detached; this replaces it. The element is created on
// dragstart, snapshotted by setDragImage, and removed on
// dragend (plus a safety timeout). Fixed dark colours read in
// both light and dark mode; the label is set via textContent so
// file names are never interpreted as HTML.
const DRAG_CHIP_FILE_ICON =
  '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"/><path d="M14 2v6h6"/></svg>';
const DRAG_CHIP_FOLDER_ICON =
  '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M22 19a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h5l2 3h9a2 2 0 0 1 2 2z"/></svg>';

function createDragChip(label: string, isFolder: boolean): HTMLDivElement {
  const el = document.createElement("div");
  el.setAttribute("aria-hidden", "true");
  el.style.cssText = [
    "position: fixed",
    "left: -9999px",
    "top: 0",
    "display: inline-flex",
    "align-items: center",
    "gap: 6px",
    "max-width: 320px",
    "padding: 6px 12px",
    "border-radius: 9999px",
    "background: rgba(17, 24, 39, 0.95)",
    "color: #fff",
    "border: 1px solid rgba(255, 255, 255, 0.15)",
    "box-shadow: 0 8px 24px rgba(0, 0, 0, 0.35)",
    "font: 500 13px/1.4 system-ui, sans-serif",
    "white-space: nowrap",
    "pointer-events: none",
  ].join(";");
  const icon = document.createElement("span");
  icon.style.cssText = "display: inline-flex; flex: none;";
  icon.innerHTML = isFolder ? DRAG_CHIP_FOLDER_ICON : DRAG_CHIP_FILE_ICON;
  const text = document.createElement("span");
  text.style.cssText = "overflow: hidden; text-overflow: ellipsis; white-space: nowrap;";
  text.textContent = label;
  el.append(icon, text);
  document.body.appendChild(el);
  return el;
}

export function FileList({
  items,
  variant,
  viewMode,
  loading,
  empty,
  dragHint,
  onDropFiles,
  readOnly,
  onDoubleClick,
  onAction,
  onToggleStar,
  onMoveItems,
  onDragTargetChange,
  dropTargetId,
  preselect,
  onSelectionChange,
  clearSelectionNonce,
  timeFormat,
  currentFolderId,
  sortKey,
  sortDesc,
  onSortChange,
}: {
  items: FileItem[];
  variant: FileSurface;
  viewMode: "list" | "grid";
  loading: boolean;
  empty: ReactNode;
  dragHint?: string;
  onDropFiles?: (files: File[]) => void;
  readOnly?: boolean;
  onDoubleClick: (item: FileItem) => void;
  onAction: (item: FileItem, action: FileMenuAction) => void;
  onToggleStar: (item: FileItem) => void;
  onMoveItems?: (items: FileItem[], targetFolderId: string) => void;
  onDragTargetChange?: (id: string | null) => void;
  dropTargetId?: string | null;
  preselect?: { ids: string[]; nonce: number };
  // The page swaps the toolbar above the list for the selection
  // bar (Option B) while anything is selected, so FileList
  // reports its selection up. A page passes its setter directly;
  // Recent aggregates its per-group selections.
  onSelectionChange?: (items: FileItem[]) => void;
  // When the page increments this, FileList clears its selection
  // (the selection bar's 取消选择). Same nonce pattern as
  // preselect.
  clearSelectionNonce?: number;
  // Relative time ("今天 HH:MM" / "昨天 HH:MM") — only honoured on
  // the Recent surface; every other page keeps the default format.
  timeFormat?: "relative";
  // The folder being viewed ("" = root). Files passes it so a
  // folder — which carries no folderId of its own — can be
  // recognised as already in its current folder on a no-op drop.
  // Other surfaces leave it unset and rely on item.folderId.
  currentFolderId?: string;
  // Column-header sorting (list view only). Pages pass these and
  // the 文件名 / 大小 / 上传时间 headers become clickable, with an
  // arrow on the active column. Surfaces that do not sort (最近使用)
  // pass none of them and their headers stay plain text.
  sortKey?: FileSortKey;
  sortDesc?: boolean;
  onSortChange?: (key: FileSortKey, desc: boolean) => void;
}) {
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [lastIndex, setLastIndex] = useState<number | null>(null);
  const [lastActiveId, setLastActiveId] = useState<string | null>(null);
  const [ctx, setCtx] = useState<(ContextMenuState & { item: FileItem }) | null>(null);
  const [dragOver, setDragOver] = useState(false);
  const [box, setBox] = useState<BoxRect | null>(null);
  const [touchDrag, setTouchDrag] = useState<{ ids: string[]; x: number; y: number; targetId: string | null } | null>(null);
  const containerRef = useRef<HTMLDivElement>(null);
  const boxStartRef = useRef<{ x: number; y: number; append: boolean } | null>(null);
  // Set when a real rubber-band drag finishes: the click that fires
  // after mouseup on the row under the pointer must not collapse
  // the box selection to that one row.
  const suppressNextSelectRef = useRef(false);
  const touchTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const touchStartRef = useRef<{ x: number; y: number; item: FileItem } | null>(null);
  const touchDragRef = useRef<typeof touchDrag>(null);
  touchDragRef.current = touchDrag;
  const selectedRef = useRef(selected);
  selectedRef.current = selected;

  // Drop selected ids that are no longer in the list (after a
  // reload, a move, or navigating to another folder).
  useEffect(() => {
    const ids = new Set(items.map((i) => i.id));
    setSelected((prev) => {
      if ([...prev].every((id) => ids.has(id))) return prev;
      return new Set([...prev].filter((id) => ids.has(id)));
    });
  }, [items]);

  // A navigation (search result, Recent/Starred open) can ask for
  // an item to arrive selected. Apply once per nonce, as soon as
  // the items are loaded (the folder fetch lands after the
  // navigation itself).
  const appliedPreselectNonce = useRef<number | null>(null);
  useEffect(() => {
    if (!preselect) return;
    if (appliedPreselectNonce.current === preselect.nonce) return;
    const ids = preselect.ids.filter((id) => items.some((i) => i.id === id));
    if (ids.length === 0) return;
    appliedPreselectNonce.current = preselect.nonce;
    setSelected(new Set(ids));
    setLastActiveId(ids[0]);
  }, [preselect, items]);

  // Report the selection to the page so it can swap the toolbar
  // above the list for the selection bar. The list is filtered
  // against the current items, so a reload that drops moved or
  // deleted rows reports the corrected selection even before the
  // cleanup above updates the set. The identity guard avoids
  // notifying when a reload re-creates the same selection —
  // without it the page would setState on every items change.
  const prevSelectedRef = useRef<FileItem[]>([]);
  useEffect(() => {
    const next = items.filter((i) => selected.has(i.id));
    const prev = prevSelectedRef.current;
    if (next.length === prev.length && next.every((it, k) => it === prev[k])) return;
    prevSelectedRef.current = next;
    onSelectionChange?.(next);
  }, [selected, items, onSelectionChange]);

  // The page's 取消选择 increments this nonce; clear the
  // selection once per nonce (same pattern as preselect).
  const appliedClearNonce = useRef<number | null>(null);
  useEffect(() => {
    if (clearSelectionNonce === undefined) return;
    if (appliedClearNonce.current === clearSelectionNonce) return;
    appliedClearNonce.current = clearSelectionNonce;
    setSelected(new Set());
  }, [clearSelectionNonce]);

  const selectableItems = items.filter((i) => i.selectable !== false);
  const selectionActive = selected.size > 0;
  const selectedItems = items.filter((i) => selected.has(i.id));

  const toggleSelect = (item: FileItem, index: number, e: React.MouseEvent) => {
    if (item.selectable === false) return;
    setSelected((prev) => {
      const next = new Set(prev);
      if (e.shiftKey && lastIndex !== null) {
        const [a, b] = [Math.min(lastIndex, index), Math.max(lastIndex, index)];
        const shouldSelect = !prev.has(item.id);
        for (let k = a; k <= b; k++) {
          const it = items[k];
          if (!it || it.selectable === false) continue;
          if (shouldSelect) next.add(it.id);
          else next.delete(it.id);
        }
      } else if (next.has(item.id)) {
        next.delete(item.id);
      } else {
        next.add(item.id);
      }
      return next;
    });
    setLastIndex(index);
    setLastActiveId(item.id);
  };

  // Single-click selects just this item (double-click opens it).
  const selectOne = useCallback((item: FileItem) => {
    if (item.selectable === false) return;
    setSelected(new Set([item.id]));
    setLastActiveId(item.id);
    const idx = items.findIndex((i) => i.id === item.id);
    if (idx >= 0) setLastIndex(idx);
  }, [items]);

  const toggleAll = () => {
    if (selected.size >= selectableItems.length && selectableItems.length > 0) {
      setSelected(new Set());
    } else {
      setSelected(new Set(selectableItems.map((i) => i.id)));
    }
  };

  // Column-header sorting (list view only). Clicking a header
  // that is not the current sort key sorts by it with the
  // sensible default direction (上传时间/大小 → 降序, 名称 → 升序);
  // clicking the active column flips the direction. Only
  // present when the page passes onSortChange — 最近使用 does
  // not, so its headers stay plain text.
  const sortable = onSortChange !== undefined;
  // The time column shows the last upload time; Trash shows the
  // delete time instead. The grid sort menu reuses the same label.
  const timeLabel = variant === "trash" ? "删除时间" : "上传时间";
  const sortLabelMap: Record<FileSortKey, string> = {
    name: "名称",
    size: "大小",
    time: timeLabel,
  };
  const curSortKey = sortKey ?? "name";
  const curSortDesc = sortDesc ?? false;
  const handleSortClick = (key: FileSortKey) => {
    if (!onSortChange) return;
    if (key === sortKey) onSortChange(key, !sortDesc);
    else onSortChange(key, key === "name" ? false : true);
  };
  const sortHead = (key: FileSortKey, label: string, className?: string) => {
    const active = sortable && sortKey === key;
    return (
      <TableHead
        className={className}
        aria-sort={active ? (sortDesc ? "descending" : "ascending") : undefined}
      >
        {sortable ? (
          <button
            type="button"
            onClick={() => handleSortClick(key)}
            title={active ? (sortDesc ? "点击改为升序" : "点击改为降序") : `按${label}排序`}
            className={cn(
              "inline-flex items-center gap-1 rounded px-1 py-0.5 text-left hover:text-foreground",
              active && "font-semibold text-foreground",
            )}
          >
            {label}
            {active && (sortDesc ? <ArrowDown className="size-3.5" /> : <ArrowUp className="size-3.5" />)}
          </button>
        ) : (
          label
        )}
      </TableHead>
    );
  };

  // F2 renames the last active item (never while typing).
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "F2") return;
      const ae = document.activeElement as HTMLElement | null;
      if (ae && (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA" || ae.tagName === "SELECT" || ae.isContentEditable)) return;
      const id = lastActiveId ?? [...selectedRef.current][0];
      const item = items.find((i) => i.id === id);
      if (!item) return;
      e.preventDefault();
      onAction(item, "rename");
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [items, lastActiveId, onAction]);

  const handleDrop = (e: React.DragEvent) => {
    e.preventDefault();
    setDragOver(false);
    if (readOnly || !onDropFiles) return;
    const dropped = Array.from(e.dataTransfer.files || []);
    if (dropped.length > 0) onDropFiles(dropped);
  };

  // ---- drag-to-move (mouse) ----
  const handleDragStartItem = (item: FileItem, e: React.DragEvent) => {
    if (readOnly) {
      e.preventDefault();
      return;
    }
    // The drop handler resolves the dragged items from the
    // selection, so make sure the dragged item is selected first
    // (a multi-selection drags together).
    if (!selectedRef.current.has(item.id)) {
      setSelected(new Set([item.id]));
      setLastActiveId(item.id);
    }
    const ids = selectedRef.current.has(item.id) ? [...selectedRef.current] : [item.id];
    // Custom drag ghost: a compact chip (icon + name, or "N 个项目")
    // that follows the pointer tightly, instead of the browser's
    // default snapshot of the whole row. The pointer sits just
    // inside the chip's left edge, vertically centred — the
    // natural grab point. Native HTML5 DnD is unchanged: the
    // drop targets still read the ids from dataTransfer.
    const multi = ids.length > 1;
    const chip = createDragChip(multi ? `${ids.length} 个项目` : item.name, item.kind === "folder" && !multi);
    const chipRect = chip.getBoundingClientRect();
    e.dataTransfer.setDragImage(chip, 14, Math.round(chipRect.height / 2));
    const cleanupChip = () => chip.remove();
    (e.currentTarget as HTMLElement | null)?.addEventListener("dragend", cleanupChip, { once: true });
    window.setTimeout(cleanupChip, 10000);
    e.dataTransfer.setData("text/freepool-items", JSON.stringify(ids));
    e.dataTransfer.effectAllowed = "move";
  };

  // Drop targets (rows, cards, breadcrumbs) read the dragged ids
  // from the drag event; the selection is the fallback.
  const draggedFromEvent = (e: React.DragEvent): FileItem[] => {
    try {
      const ids = JSON.parse(e.dataTransfer.getData("text/freepool-items") || "[]") as string[];
      const found = items.filter((i) => ids.includes(i.id));
      if (found.length > 0) return found;
    } catch {
      // fall through to the selection
    }
    return selectedItems;
  };

  const handleDropOnFolder = (targetId: string, e?: React.DragEvent) => {
    onDragTargetChange?.(null);
    if (!onMoveItems) return;
    const dragged = e ? draggedFromEvent(e) : selectedItems;
    // A drop that changes nothing (already in the target folder,
    // or a folder onto itself) makes no request at all.
    const toMove = filterMoveTargets(dragged, targetId, currentFolderId);
    if (toMove.length > 0) onMoveItems(toMove, targetId);
  };

  // ---- rubber-band selection ----
  const boxFor = (start: { x: number; y: number }, cur: { x: number; y: number }): BoxRect => ({
    x0: Math.min(start.x, cur.x),
    y0: Math.min(start.y, cur.y),
    x1: Math.max(start.x, cur.x),
    y1: Math.max(start.y, cur.y),
  });

  const onContainerMouseDown = (e: React.MouseEvent) => {
    // Fallback: a stale suppression flag (e.g. the drag ended on
    // blank area, so no row click consumed it) must never stick.
    suppressNextSelectRef.current = false;
    if (e.button !== 0 || boxStartRef.current) return;
    const t = e.target as HTMLElement;
    // Only the file NAME is a drag-to-move handle; pressing
    // anywhere else on a row/card (icon, size, time,
    // empty row space) starts a rubber-band box. Interactive
    // elements keep their own behaviour.
    if (t.closest("[data-drag-handle], button, input, a, select, textarea, th, [role='menu'], [role='menuitem']")) return;
    const rect = containerRef.current?.getBoundingClientRect();
    if (!rect) return;
    boxStartRef.current = {
      x: e.clientX - rect.left,
      y: e.clientY - rect.top,
      append: e.ctrlKey || e.metaKey || e.shiftKey,
    };
    setBox(boxFor({ x: e.clientX - rect.left, y: e.clientY - rect.top }, { x: e.clientX - rect.left, y: e.clientY - rect.top }));
  };

  useEffect(() => {
    if (!box) return;
    const onMove = (e: MouseEvent) => {
      const start = boxStartRef.current;
      const rect = containerRef.current?.getBoundingClientRect();
      if (!start || !rect) return;
      e.preventDefault();
      setBox(boxFor({ x: start.x, y: start.y }, { x: e.clientX - rect.left, y: e.clientY - rect.top }));
    };
    const finish = () => {
      const start = boxStartRef.current;
      const cur = box;
      boxStartRef.current = null;
      setBox(null);
      if (!start || !cur) return;
      // A click-sized box is just a click on blank area: clear the
      // selection (plain) or leave it (with a modifier).
      if (Math.abs(cur.x1 - cur.x0) < 4 && Math.abs(cur.y1 - cur.y0) < 4) {
        if (!start.append) setSelected(new Set());
        return;
      }
      // A real selection drag: suppress the row click-select that
      // fires after this mouseup, or it would collapse the box
      // selection to the row under the pointer.
      suppressNextSelectRef.current = true;
      const host = containerRef.current;
      if (!host) return;
      const hostRect = host.getBoundingClientRect();
      const r = {
        left: hostRect.left + cur.x0,
        top: hostRect.top + cur.y0,
        right: hostRect.left + cur.x1,
        bottom: hostRect.top + cur.y1,
      };
      const hit: string[] = [];
      host.querySelectorAll("[data-item-id]").forEach((el) => {
        const b = el.getBoundingClientRect();
        if (b.left < r.right && b.right > r.left && b.top < r.bottom && b.bottom > r.top) {
          const id = el.getAttribute("data-item-id");
          if (id) hit.push(id);
        }
      });
      setSelected((prev) => {
        if (start.append) {
          const next = new Set(prev);
          hit.forEach((id) => next.add(id));
          return next;
        }
        return new Set(hit.filter((id) => items.some((i) => i.id === id && i.selectable !== false)));
      });
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        boxStartRef.current = null;
        setBox(null);
      }
    };
    window.addEventListener("mousemove", onMove);
    window.addEventListener("mouseup", finish);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("mousemove", onMove);
      window.removeEventListener("mouseup", finish);
      window.removeEventListener("keydown", onKey);
    };
  }, [box, items]);

  // ---- touch long-press drag-to-move ----
  const clearTouchTimer = () => {
    if (touchTimerRef.current) {
      clearTimeout(touchTimerRef.current);
      touchTimerRef.current = null;
    }
  };

  const onTouchStartItem = (item: FileItem, e: React.TouchEvent) => {
    if (readOnly || item.selectable === false) return;
    const t = e.touches[0];
    if (!t) return;
    touchStartRef.current = { x: t.clientX, y: t.clientY, item };
    clearTouchTimer();
    touchTimerRef.current = setTimeout(() => {
      const s = touchStartRef.current;
      if (!s) return;
      const ids = selectedRef.current.has(item.id) ? [...selectedRef.current] : [item.id];
      setTouchDrag({ ids, x: s.x, y: s.y, targetId: null });
      setSelected(new Set(ids));
    }, 450);
  };

  useEffect(() => {
    if (!touchDrag) return;
    const onMove = (e: TouchEvent) => {
      e.preventDefault();
      const t = e.touches[0];
      if (!t) return;
      const el = document.elementFromPoint(t.clientX, t.clientY)?.closest?.("[data-drop-folder-id]");
      const targetId = el?.getAttribute("data-drop-folder-id") || null;
      // Never highlight the dragged item itself.
      const drag = touchDragRef.current;
      if (!drag) return;
      const target = targetId && !drag.ids.includes(targetId) ? targetId : null;
      setTouchDrag({ ...drag, x: t.clientX, y: t.clientY, targetId: target });
      onDragTargetChange?.(target);
    };
    const onEnd = () => {
      const drag = touchDragRef.current;
      setTouchDrag(null);
      onDragTargetChange?.(null);
      if (drag?.targetId && onMoveItems) {
        const dragged = items.filter((i) => drag.ids.includes(i.id));
        // A drop that changes nothing (already in the target
        // folder, or a folder onto itself) makes no request at all.
        const toMove = filterMoveTargets(dragged, drag.targetId, currentFolderId);
        if (toMove.length > 0) onMoveItems(toMove, drag.targetId);
      }
    };
    window.addEventListener("touchmove", onMove, { passive: false });
    window.addEventListener("touchend", onEnd);
    window.addEventListener("touchcancel", onEnd);
    return () => {
      window.removeEventListener("touchmove", onMove);
      window.removeEventListener("touchend", onEnd);
      window.removeEventListener("touchcancel", onEnd);
    };
  }, [touchDrag !== null, items, onMoveItems, onDragTargetChange, currentFolderId]);

  // Cancel a pending long-press when the finger moves (scroll) or lifts.
  useEffect(() => {
    const onMove = (e: TouchEvent) => {
      const s = touchStartRef.current;
      if (!s || touchDragRef.current) return;
      const t = e.touches[0];
      if (t && Math.hypot(t.clientX - s.x, t.clientY - s.y) > 10) {
        clearTouchTimer();
        touchStartRef.current = null;
      }
    };
    const onEnd = () => {
      clearTouchTimer();
      touchStartRef.current = null;
    };
    window.addEventListener("touchmove", onMove, { passive: true });
    window.addEventListener("touchend", onEnd);
    window.addEventListener("touchcancel", onEnd);
    return () => {
      window.removeEventListener("touchmove", onMove);
      window.removeEventListener("touchend", onEnd);
      window.removeEventListener("touchcancel", onEnd);
    };
  }, []);

  const allSelected = selectableItems.length > 0 && selected.size >= selectableItems.length;
  const someSelected = selected.size > 0 && !allSelected;

  const rowProps = (item: FileItem, i: number) => ({
    item,
    variant,
    selectable: item.selectable !== false,
    selected: selected.has(item.id),
    selectionActive,
    timeFormat: variant === "recent" ? timeFormat : undefined,
    onToggleSelect: (_it: FileItem, e: React.MouseEvent) => toggleSelect(item, i, e),
    // After a real rubber-band drag, the click that fires on the
    // row under the pointer is swallowed here (and the flag
    // cleared) so the box selection is not collapsed to one row.
    // A plain click never sets the flag, so it still selects just
    // this row.
    onSelect: (it: FileItem) => {
      if (suppressNextSelectRef.current) {
        suppressNextSelectRef.current = false;
        return;
      }
      selectOne(it);
    },
    onDoubleClick,
    onAction,
    onToggleStar,
    onContextMenu: (it: FileItem, x: number, y: number) => setCtx({ x, y, item: it }),
    onDragStartItem: handleDragStartItem,
    onDragOverFolder: (id: string) => onDragTargetChange?.(id || null),
    onDropOnFolder: handleDropOnFolder,
    dropTargetId,
    onTouchStartItem,
    readOnly,
  });

  return (
    <div className="flex flex-col gap-4">
      <Card
        className="relative py-0"
        onDragOver={(e) => {
          e.preventDefault();
          if (!readOnly && onDropFiles) setDragOver(true);
        }}
        onDragLeave={() => setDragOver(false)}
        onDrop={handleDrop}
      >
        {dragOver && dragHint && (
          <div className="pointer-events-none absolute inset-0 z-10 flex flex-col items-center justify-center gap-2 rounded-xl border-2 border-dashed border-primary bg-primary/5">
            <Upload className="size-8 text-primary" />
            <p className="text-sm font-medium text-primary">{dragHint}</p>
          </div>
        )}
        <CardContent
          className={cn("relative px-0", box && "select-none")}
          ref={containerRef as React.RefObject<HTMLDivElement>}
          onMouseDown={onContainerMouseDown}
        >
          {loading ? (
            <div className="flex flex-col gap-3 p-4">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          ) : items.length === 0 ? (
            empty
          ) : viewMode === "grid" ? (
            <div className="flex flex-col gap-3 p-4">
              {/* Grid-view sort control (list view sorts via the
                  column headers; surfaces without sorting — 最近使用 —
                  pass no sort props, so no control appears here). */}
              {sortable && (
                <div className="flex items-center">
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <Button variant="outline" aria-label="排序">
                        <ArrowUpDown className="size-4" />
                        按{sortLabelMap[curSortKey]} {curSortDesc ? "↓" : "↑"}
                      </Button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="start" className="w-56">
                      <DropdownMenuGroup>
                        <DropdownMenuLabel>排序方式</DropdownMenuLabel>
                        <DropdownMenuRadioGroup
                          value={curSortKey}
                          onValueChange={(v) => {
                            const key = v as FileSortKey;
                            if (key === sortKey || !onSortChange) return;
                            onSortChange(key, key === "name" ? false : true);
                          }}
                        >
                          <DropdownMenuRadioItem value="name">名称</DropdownMenuRadioItem>
                          <DropdownMenuRadioItem value="size">大小</DropdownMenuRadioItem>
                          <DropdownMenuRadioItem value="time">{timeLabel}</DropdownMenuRadioItem>
                        </DropdownMenuRadioGroup>
                      </DropdownMenuGroup>
                      <DropdownMenuSeparator />
                      <DropdownMenuGroup>
                        <DropdownMenuLabel>顺序</DropdownMenuLabel>
                        <DropdownMenuRadioGroup
                          value={curSortDesc ? "desc" : "asc"}
                          onValueChange={(v) => {
                            if (onSortChange) onSortChange(curSortKey, v === "desc");
                          }}
                        >
                          <DropdownMenuRadioItem value="asc">升序</DropdownMenuRadioItem>
                          <DropdownMenuRadioItem value="desc">降序</DropdownMenuRadioItem>
                        </DropdownMenuRadioGroup>
                      </DropdownMenuGroup>
                    </DropdownMenuContent>
                  </DropdownMenu>
                </div>
              )}
              <div className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4">
                {items.map((item, i) => (
                  <FileCard key={`${item.kind}-${item.id}`} {...rowProps(item, i)} />
                ))}
              </div>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-[34px] px-1">
                    <FileCheckbox
                      checked={allSelected}
                      indeterminate={someSelected}
                      onToggle={toggleAll}
                      label="全选"
                    />
                  </TableHead>
                  {sortHead("name", "文件名")}
                  <TableHead className="w-9 px-1">
                    <span className="sr-only">星标</span>
                  </TableHead>
                  {sortHead("size", "大小", "hidden w-[100px] md:table-cell")}
                  {sortHead("time", timeLabel, "hidden w-[142px] md:table-cell")}
                  <TableHead className="w-[70px]">
                    <span className="sr-only">操作</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((item, i) => (
                  <FileRow key={`${item.kind}-${item.id}`} {...rowProps(item, i)} />
                ))}
              </TableBody>
            </Table>
          )}
          {/* Rubber-band selection box */}
          {box && (
            <div
              aria-hidden
              className="pointer-events-none absolute z-20 border border-primary bg-primary/10"
              style={{
                left: box.x0,
                top: box.y0,
                width: box.x1 - box.x0,
                height: box.y1 - box.y0,
              }}
            />
          )}
        </CardContent>
      </Card>

      {/* Touch drag ghost */}
      {touchDrag && (
        <div
          aria-hidden
          className="pointer-events-none fixed z-50 -translate-x-1/2 -translate-y-1/2 rounded-full bg-primary px-4 py-2 text-sm font-medium text-primary-foreground shadow-lg"
          style={{ left: touchDrag.x, top: touchDrag.y - 40 }}
        >
          移动 {touchDrag.ids.length} 个项目
        </div>
      )}

      <FileContextMenu
        state={ctx ? { x: ctx.x, y: ctx.y } : null}
        items={ctx ? fileMenuItems(ctx.item, variant, !!readOnly) : []}
        onAction={(a) => {
          if (ctx) onAction(ctx.item, a);
          setCtx(null);
        }}
        onClose={() => setCtx(null)}
      />
    </div>
  );
}
