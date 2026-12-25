// The listing surface: table (list) or grid, with multi-select,
// a bulk action bar, a right-click context menu, drag-drop upload
// and loading skeletons. Pages pass already-sorted items and handle
// open / action / bulk; this component owns only presentation and
// selection state.
//
// Selection: checkboxes on rows/cards (visible on hover, always
// visible once anything is selected), Shift-click selects a range,
// header checkbox selects all. The bulk bar offers 移动 / 删除
// (Files, device) or 恢复 / 彻底删除 (Trash) for the selection.
import { Upload } from "lucide-react";
import { useEffect, useState } from "react";
import type { ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { FileCard } from "./FileCard";
import { FileCheckbox } from "./FileCheckbox";
import { FileContextMenu, type ContextMenuState } from "./FileContextMenu";
import { FileRow } from "./FileRow";
import {
  fileBulkActions,
  fileMenuItems,
  type FileBulkAction,
  type FileItem,
  type FileMenuAction,
  type FileSurface,
} from "./types";

export function FileList({
  items,
  variant,
  viewMode,
  loading,
  empty,
  dragHint,
  onDropFiles,
  readOnly,
  onOpen,
  onAction,
  onBulkAction,
}: {
  items: FileItem[];
  variant: FileSurface;
  viewMode: "list" | "grid";
  loading: boolean;
  empty: ReactNode;
  dragHint?: string;
  onDropFiles?: (files: File[]) => void;
  readOnly?: boolean;
  onOpen: (item: FileItem) => void;
  onAction: (item: FileItem, action: FileMenuAction) => void;
  onBulkAction: (action: FileBulkAction, items: FileItem[]) => void;
}) {
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [lastIndex, setLastIndex] = useState<number | null>(null);
  const [ctx, setCtx] = useState<(ContextMenuState & { item: FileItem }) | null>(null);
  const [dragOver, setDragOver] = useState(false);

  // Drop selected ids that are no longer in the list (after a
  // reload, a move, or navigating to another folder).
  useEffect(() => {
    const ids = new Set(items.map((i) => i.id));
    setSelected((prev) => {
      if ([...prev].every((id) => ids.has(id))) return prev;
      return new Set([...prev].filter((id) => ids.has(id)));
    });
  }, [items]);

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
  };

  const toggleAll = () => {
    if (selected.size >= selectableItems.length && selectableItems.length > 0) {
      setSelected(new Set());
    } else {
      setSelected(new Set(selectableItems.map((i) => i.id)));
    }
  };

  const handleDrop = (e: React.DragEvent) => {
    e.preventDefault();
    setDragOver(false);
    if (readOnly || !onDropFiles) return;
    const dropped = Array.from(e.dataTransfer.files || []);
    if (dropped.length > 0) onDropFiles(dropped);
  };

  const bulkActions = fileBulkActions(variant);
  const allSelected = selectableItems.length > 0 && selected.size >= selectableItems.length;
  const someSelected = selected.size > 0 && !allSelected;

  return (
    <div className="flex flex-col gap-4">
      {selectionActive && (
        <div className="flex flex-wrap items-center gap-2 rounded-xl border bg-muted/40 px-3 py-2">
          <span className="text-sm font-medium">已选 {selectedItems.length} 项</span>
          {bulkActions.map((a) => {
            const Icon = a.icon;
            return (
              <Button
                key={a.id}
                size="sm"
                variant={a.destructive ? "destructive" : "outline"}
                disabled={readOnly}
                onClick={() => onBulkAction(a.id, selectedItems)}
              >
                <Icon className="size-4" />
                {a.label}
              </Button>
            );
          })}
          <Button size="sm" variant="ghost" onClick={() => setSelected(new Set())}>
            取消选择
          </Button>
        </div>
      )}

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
        <CardContent className="px-0">
          {loading ? (
            <div className="flex flex-col gap-3 p-4">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          ) : items.length === 0 ? (
            empty
          ) : viewMode === "grid" ? (
            <div className="grid grid-cols-2 gap-3 p-4 sm:grid-cols-3 lg:grid-cols-4">
              {items.map((item, i) => (
                <FileCard
                  key={`${item.kind}-${item.id}`}
                  item={item}
                  variant={variant}
                  selectable={item.selectable !== false}
                  selected={selected.has(item.id)}
                  selectionActive={selectionActive}
                  onToggleSelect={(_it, e) => toggleSelect(item, i, e)}
                  onOpen={onOpen}
                  onAction={onAction}
                  onContextMenu={(it, x, y) => setCtx({ x, y, item: it })}
                  readOnly={readOnly}
                />
              ))}
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead className="w-10">
                    <FileCheckbox
                      checked={allSelected}
                      indeterminate={someSelected}
                      onToggle={toggleAll}
                      label="全选"
                    />
                  </TableHead>
                  <TableHead>文件名</TableHead>
                  <TableHead>大小</TableHead>
                  {variant !== "device" && <TableHead>后端</TableHead>}
                  {variant === "files" && <TableHead>状态</TableHead>}
                  <TableHead>{variant === "trash" ? "删除时间" : "时间"}</TableHead>
                  <TableHead className="w-12">
                    <span className="sr-only">操作</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((item, i) => (
                  <FileRow
                    key={`${item.kind}-${item.id}`}
                    item={item}
                    variant={variant}
                    selectable={item.selectable !== false}
                    selected={selected.has(item.id)}
                    selectionActive={selectionActive}
                    onToggleSelect={(_it, e) => toggleSelect(item, i, e)}
                    onOpen={onOpen}
                    onAction={onAction}
                    onContextMenu={(it, x, y) => setCtx({ x, y, item: it })}
                    readOnly={readOnly}
                  />
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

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
