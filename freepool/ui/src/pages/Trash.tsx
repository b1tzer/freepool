// Trash page (v0.14.0): thin — state + API calls only.
// Rendering goes through the shared file-manager set: FileToolbar
// (with the 清空回收站 action), FileBreadcrumbs, FileList
// (variant trash: restore / purge / star menu, bulk restore /
// purge, list + grid) and FileDialogs. Trash has a backend column
// and star support like every other surface.
import { Trash2, Undo2 } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
import { Button } from "@/components/ui/button";
import {
  ConfirmDialog,
  EmptyState,
  FileBreadcrumbs,
  FileDetailsDialog,
  FileList,
  FileSelectionBar,
  FileToolbar,
  fileItemFromRow,
  folderItemFromEntry,
  formatConflictItem,
  type FileBulkAction,
  type FileItem,
  type FileMenuAction,
  type FileSortKey,
} from "@/components/file-manager";
import {
  ApiError,
  fetchFolder,
  purgeAll,
  purgeFile,
  restoreAll,
  restoreFile,
  starItem,
  type RestoreConflict,
} from "@/lib/api";
import type { FolderView } from "@/lib/types";

export function TrashPage({
  refreshTick,
  onLoaded,
  readOnly,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
}) {
  const [folderId, setFolderId] = useState("");
  const [view, setView] = useState<FolderView | null>(null);
  const [loading, setLoading] = useState(true);
  const [viewMode, setViewMode] = useState<"list" | "grid">(() => {
    try {
      return localStorage.getItem("freepool-files-view") === "grid" ? "grid" : "list";
    } catch {
      return "list";
    }
  });
  const [purgeTarget, setPurgeTarget] = useState<{ id: string; name: string } | null>(null);
  const [bulkPurgeTargets, setBulkPurgeTargets] = useState<FileItem[] | null>(null);
  const [purgeAllOpen, setPurgeAllOpen] = useState(false);
  const [detailsTarget, setDetailsTarget] = useState<FileItem | null>(null);
  const [sortKey, setSortKey] = useState<FileSortKey>("time");
  const [sortDesc, setSortDesc] = useState(true);
  // Selection (Option B): FileList reports its selection up and
  // this page swaps the toolbar above the list for the selection
  // bar while anything is selected. 取消选择 bumps the nonce and
  // FileList clears its set.
  const [selection, setSelection] = useState<FileItem[]>([]);
  const [clearSelectionNonce, setClearSelectionNonce] = useState(0);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const v = await fetchFolder(folderId, true);
      setView(v);
      onLoaded();
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [folderId, onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  const setViewModePersist = (m: "list" | "grid") => {
    setViewMode(m);
    try {
      localStorage.setItem("freepool-files-view", m);
    } catch {
      // Storage unavailable — view mode just doesn't persist.
    }
  };

  const breadcrumb = view?.breadcrumb || [{ id: "", name: "根目录" }];
  const items: FileItem[] = useMemo(() => {
    const folders = (view?.folders || []).map((f) => ({ ...folderItemFromEntry(f), selectable: false }));
    const files = (view?.files || []).map(fileItemFromRow);
    return [...folders, ...files];
  }, [view]);

  // Client-side sort (same keys as Recent): time uses deletedAt,
  // falling back to createdAt when the backend has no delete time.
  const sortedItems: FileItem[] = useMemo(() => {
    const cmp =
      sortKey === "name"
        ? (a: FileItem, b: FileItem) => a.name.localeCompare(b.name, "zh")
        : sortKey === "size"
          ? (a: FileItem, b: FileItem) => a.size - b.size
          : (a: FileItem, b: FileItem) => (a.deletedAt ?? a.createdAt) - (b.deletedAt ?? b.createdAt);
    return [...items].sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [items, sortKey, sortDesc]);

  // Overwrite confirmation for restores (v0.14.6): a 409 from the
  // backend means the target path already holds a live file.
  // `restoreConflicts` covers single + bulk restores (ids to retry
  // with overwrite); `restoreAllConflicts` covers restore-all.
  const [restoreConflicts, setRestoreConflicts] = useState<{ ids: string[]; conflicts: RestoreConflict[] } | null>(null);
  const [restoreAllConflicts, setRestoreAllConflicts] = useState<RestoreConflict[] | null>(null);

  // The single-restore 409 carries one `conflict` (the live file);
  // normalise it to the RestoreConflict shape the dialog uses.
  const conflictFromBody = (trashedId: string, body: unknown): RestoreConflict | null => {
    const c = (body as { conflict?: { file_id?: string; name?: string; size?: number; path?: string } } | null)?.conflict;
    if (!c || !c.file_id || !c.name || !c.path) return null;
    return {
      id: trashedId,
      name: c.name,
      path: c.path,
      existing: { id: c.file_id, name: c.name, size: c.size ?? 0 },
    };
  };

  const doRestore = async (id: string) => {
    try {
      await restoreFile(id);
      toast.success("已恢复");
      void load();
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        const conflict = conflictFromBody(id, e.body);
        if (conflict) {
          setRestoreConflicts({ ids: [id], conflicts: [conflict] });
          return;
        }
      }
      toast.error(`恢复失败：${(e as Error).message}`);
    }
  };

  const doBulkRestore = async (targets: FileItem[]) => {
    const conflicts: RestoreConflict[] = [];
    const conflictIds: string[] = [];
    let ok = 0;
    for (const t of targets) {
      try {
        await restoreFile(t.id);
        ok += 1;
      } catch (e) {
        if (e instanceof ApiError && e.status === 409) {
          const conflict = conflictFromBody(t.id, e.body);
          if (conflict) {
            conflicts.push(conflict);
            conflictIds.push(t.id);
            continue;
          }
        }
        toast.error(`恢复「${t.name}」失败：${(e as Error).message}`);
      }
    }
    if (ok > 0) toast.success(`已恢复 ${ok} 个文件`);
    if (conflicts.length > 0) setRestoreConflicts({ ids: conflictIds, conflicts });
    void load();
  };

  const confirmRestoreConflicts = async () => {
    if (!restoreConflicts) return;
    const ids = restoreConflicts.ids;
    setRestoreConflicts(null);
    let ok = 0;
    for (const id of ids) {
      try {
        await restoreFile(id, { overwrite: true });
        ok += 1;
      } catch (e) {
        toast.error(`恢复失败：${(e as Error).message}`);
      }
    }
    if (ok > 0) toast.success(`已覆盖恢复 ${ok} 个文件`);
    void load();
  };

  const cancelRestoreConflicts = () => {
    setRestoreConflicts(null);
    toast.info("已取消恢复冲突文件。");
  };

  const restoreAllSuccessToast = (d: {
    restored?: Array<{ overwrote?: string }>;
    skipped?: unknown[];
    failed?: unknown[];
    remaining?: number;
  }) => {
    const ok = (d.restored || []).length;
    const overwritten = (d.restored || []).filter((r) => r.overwrote).length;
    const skipped = (d.skipped || []).length;
    const bad = (d.failed || []).length;
    const remaining = d.remaining ?? 0;
    toast.success(
      `已恢复 ${ok} 个文件${overwritten ? `，覆盖 ${overwritten} 个` : ""}${skipped ? `，跳过 ${skipped} 个重复文件` : ""}${bad ? `，失败 ${bad} 个` : ""}${remaining > 0 ? `，还剩 ${remaining} 个，可再次点击全部恢复` : ""}`,
    );
  };

  // v0.14.6: restore-all prompts on conflict instead of silently
  // overwriting. Restoring deletes nothing, but overwriting a
  // live file does — so a 409 lists every conflict and restores
  // nothing; confirming retries the whole batch with overwrite.
  const doRestoreAll = async () => {
    if (items.length === 0) {
      toast("回收站为空");
      return;
    }
    try {
      const d = await restoreAll();
      restoreAllSuccessToast(d);
      void load();
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        const conflicts = (e.body as { conflicts?: RestoreConflict[] } | null)?.conflicts;
        if (conflicts && conflicts.length > 0) {
          setRestoreAllConflicts(conflicts);
          return;
        }
      }
      toast.error(`恢复失败：${(e as Error).message}`);
      void load();
    }
  };

  const confirmRestoreAllConflicts = async () => {
    setRestoreAllConflicts(null);
    try {
      const d = await restoreAll({ overwrite: true });
      restoreAllSuccessToast(d);
      void load();
    } catch (e) {
      toast.error(`恢复失败：${(e as Error).message}`);
      void load();
    }
  };

  const cancelRestoreAllConflicts = () => {
    setRestoreAllConflicts(null);
    toast.info("已取消全部恢复。");
  };

  const doPurge = async () => {
    if (!purgeTarget) return;
    try {
      await purgeFile(purgeTarget.id);
      toast.success("已彻底删除");
      setPurgeTarget(null);
      void load();
    } catch (e) {
      toast.error(`彻底删除失败：${(e as Error).message}`);
    }
  };

  const doBulkPurge = async () => {
    if (!bulkPurgeTargets) return;
    const targets = bulkPurgeTargets;
    setBulkPurgeTargets(null);
    try {
      for (const t of targets) await purgeFile(t.id);
      toast.success(`已彻底删除 ${targets.length} 个文件`);
      void load();
    } catch (e) {
      toast.error(`彻底删除失败：${(e as Error).message}`);
      void load();
    }
  };

  const doPurgeAll = async () => {
    try {
      let ok = 0;
      let bad = 0;
      let remaining = 0;
      // The backend purges at most 200 files per call: re-call
      // until the trash is empty. Stop when a call purges nothing
      // (the files left all failed) and never loop more than 50
      // times, so a stuck batch cannot spin forever.
      for (let i = 0; i < 50; i++) {
        const d = await purgeAll();
        const purged = (d.purged || []).length;
        const failed = (d.failed || []).length;
        ok += purged;
        bad += failed;
        remaining = d.remaining ?? 0;
        if (!d.has_more || purged === 0) break;
      }
      toast.success(`清空完成：删掉 ${ok} 个${bad ? `，失败 ${bad} 个` : ""}${remaining > 0 ? `，还剩 ${remaining} 个` : ""}`);
      setPurgeAllOpen(false);
      void load();
    } catch (e) {
      toast.error(`清空失败：${(e as Error).message}`);
    }
  };

  const doStar = async (item: FileItem) => {
    try {
      await starItem(item.kind, item.id, !item.starred);
      void load();
    } catch (e) {
      toast.error(`星标失败：${(e as Error).message}`);
    }
  };

  const handleOpen = (item: FileItem) => {
    if (item.kind === "folder") setFolderId(item.id);
  };

  const handleAction = (item: FileItem, action: FileMenuAction) => {
    switch (action) {
      case "open":
        if (item.kind === "folder") setFolderId(item.id);
        break;
      case "restore":
        void doRestore(item.id);
        break;
      case "purge":
        setPurgeTarget({ id: item.id, name: item.name });
        break;
      case "details":
        setDetailsTarget(item);
        break;
      case "star":
        void doStar(item);
        break;
      default:
        break;
    }
  };

  const handleBulkAction = (action: FileBulkAction, selected: FileItem[]) => {
    if (action === "restore") void doBulkRestore(selected);
    else if (action === "purge") setBulkPurgeTargets(selected);
  };

  return (
    <div className="flex flex-col gap-4">
      {selection.length > 0 ? (
        <FileSelectionBar
          items={selection}
          variant="trash"
          readOnly={readOnly}
          onBulkAction={handleBulkAction}
          onClearSelection={() => setClearSelectionNonce((n) => n + 1)}
        />
      ) : (
        <FileToolbar
          readOnly={readOnly}
          extra={
            <RoButton readOnly={readOnly}>
              <span className="inline-flex gap-2">
                <Button disabled={readOnly} onClick={() => void doRestoreAll()}>
                  <Undo2 className="size-4" />
                  全部恢复
                </Button>
                <Button variant="destructive" disabled={readOnly} onClick={() => setPurgeAllOpen(true)}>
                  <Trash2 className="size-4" />
                  清空回收站
                </Button>
              </span>
            </RoButton>
          }
          viewMode={viewMode}
          onViewModeChange={setViewModePersist}
          hint="彻底删除会删掉远端文件，无法恢复。"
        />
      )}

      <FileBreadcrumbs items={breadcrumb} onNavigate={setFolderId} />

      <FileList
        items={sortedItems}
        variant="trash"
        viewMode={viewMode}
        loading={loading}
        empty={
          <EmptyState
            icon={Trash2}
            title="回收站是空的"
            description="已删除的文件可以在这里恢复或彻底删除。"
          />
        }
        readOnly={readOnly}
        onDoubleClick={handleOpen}
        onAction={handleAction}
        onToggleStar={doStar}
        onMoveItems={() => {
          toast.error("回收站内不能移动。");
        }}
        onSelectionChange={setSelection}
        clearSelectionNonce={clearSelectionNonce}
        sortKey={sortKey}
        sortDesc={sortDesc}
        onSortChange={(key, desc) => {
          setSortKey(key);
          setSortDesc(desc);
        }}
      />

      <ConfirmDialog
        open={purgeTarget !== null}
        title={`彻底删除「${purgeTarget?.name}」？`}
        description="远端文件也会删掉，无法恢复。"
        confirmLabel="彻底删除"
        onConfirm={() => void doPurge()}
        onClose={() => setPurgeTarget(null)}
      />

      <ConfirmDialog
        open={bulkPurgeTargets !== null}
        title={`彻底删除 ${bulkPurgeTargets?.length ?? 0} 个文件？`}
        description="远端文件也会删掉，无法恢复。"
        confirmLabel="彻底删除"
        onConfirm={() => void doBulkPurge()}
        onClose={() => setBulkPurgeTargets(null)}
      />

      <ConfirmDialog
        open={purgeAllOpen}
        title="清空回收站？"
        description="所有回收站文件都会被彻底删除，无法恢复。"
        confirmLabel="清空"
        onConfirm={() => void doPurgeAll()}
        onClose={() => setPurgeAllOpen(false)}
      />

      {/* Overwrite confirmation (v0.14.6): the target location
      already holds a live file with the same name. Confirming
      restores with overwrite (the live file moves to trash);
      cancelling leaves the conflicting file in trash. */}
      <ConfirmDialog
        open={restoreConflicts !== null}
        title="目标位置已存在同名文件"
        description="恢复将覆盖已有文件，旧版本将被移入回收站。确认覆盖恢复以下文件？"
        confirmLabel="覆盖恢复"
        items={(restoreConflicts?.conflicts ?? []).map((c) => formatConflictItem(c.path, c.existing.size))}
        onConfirm={() => void confirmRestoreConflicts()}
        onClose={cancelRestoreConflicts}
      />

      <ConfirmDialog
        open={restoreAllConflicts !== null}
        title="目标位置已存在同名文件"
        description="恢复将覆盖已有文件，旧版本将被移入回收站。确认覆盖恢复以下文件？"
        confirmLabel="覆盖恢复"
        items={(restoreAllConflicts ?? []).map((c) => formatConflictItem(c.path, c.existing.size))}
        onConfirm={() => void confirmRestoreAllConflicts()}
        onClose={cancelRestoreAllConflicts}
      />

      <FileDetailsDialog
        open={detailsTarget !== null}
        item={detailsTarget}
        onClose={() => setDetailsTarget(null)}
      />
    </div>
  );
}
