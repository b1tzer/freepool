// Files page (v0.14.0): thin — state + API calls only. All
// rendering goes through the shared file-manager set:
// FileToolbar (with the backend scope dropdown and the "?" help
// popover), FileBreadcrumbs, FileList (rows/cards, multi-select,
// selection bar replacing the toolbar on select, context menu,
// drag-drop, drag-to-move, rubber-band selection, star column),
// the 198px drop zone and FileDialogs. Uploads go through the
// shared queue; the task panel itself is global (AppShell) and
// only refreshes this list on completion.
import { Folder as FolderIcon, Upload } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
import { Button } from "@/components/ui/button";
import {
  ConfirmDialog,
  CreateFolderDialog,
  EmptyState,
  FileBreadcrumbs,
  FileDetailsDialog,
  FileList,
  FileSelectionBar,
  FileToolbar,
  FolderDeletedDialog,
  MoveDialog,
  RenameDialog,
  fileItemFromRow,
  filterMoveTargets,
  folderItemFromEntry,
  formatConflictItem,
  validateFolderName,
  type FileBulkAction,
  type FileItem,
  type FileMenuAction,
  type FileSortKey,
  type ScopeBackend,
} from "@/components/file-manager";
import {
  MAX_UPLOAD_BYTES,
  checkConflicts,
  createFolder,
  deleteFolder,
  downloadUrl,
  enqueueUploads,
  fetchBackends,
  fetchFolder,
  fetchFolderTree,
  moveFile,
  moveFolder,
  renameFile,
  renameFolder,
  softDeleteFile,
  starItem,
  subscribeUploadTasks,
  type FileConflict,
} from "@/lib/api";
import type { FileRow, FolderView, TreeFolder } from "@/lib/types";
import { validateMove } from "./fileActions";

export function FilesPage({
  refreshTick,
  onLoaded,
  readOnly,
  uploadOpenRequest,
  onUploadOpenConsumed,
  backendScope,
  onBackendScopeChange,
  navigateTo,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
  // v0.9.0: set by the ⌘K palette's 上传文件 action — open the file
  // picker once, then consume (same pattern as v0.8.1 add-device).
  uploadOpenRequest?: boolean;
  onUploadOpenConsumed?: () => void;
  backendScope?: string;
  onBackendScopeChange?: (scope: string) => void;
  // Set by search results / Recent / Starred / Storage: navigate
  // to a folder, optionally with an item selected.
  navigateTo?: { folderId: string; selectId?: string; nonce: number };
}) {
  const [folderId, setFolderId] = useState("");
  const [view, setView] = useState<FolderView | null>(null);
  const [loading, setLoading] = useState(true);
  const [sortKey, setSortKey] = useState<FileSortKey>("name");
  const [sortDesc, setSortDesc] = useState(false);
  // Selection (Option B): FileList reports its selection up and
  // this page swaps the toolbar above the list for the selection
  // bar while anything is selected. 取消选择 bumps the nonce and
  // FileList clears its set.
  const [selection, setSelection] = useState<FileItem[]>([]);
  const [clearSelectionNonce, setClearSelectionNonce] = useState(0);
  const [scopeBackends, setScopeBackends] = useState<ScopeBackend[]>([]);
  const [dropTargetId, setDropTargetId] = useState<string | null>(null);
  const [viewMode, setViewMode] = useState<"list" | "grid">(() => {
    try {
      return localStorage.getItem("freepool-files-view") === "grid" ? "grid" : "list";
    } catch {
      return "list";
    }
  });

  const [createOpen, setCreateOpen] = useState(false);
  const [createName, setCreateName] = useState("");
  const [renameTarget, setRenameTarget] = useState<{ kind: "file" | "folder"; id: string; name: string } | null>(null);
  const [renameName, setRenameName] = useState("");
  const [moveTargets, setMoveTargets] = useState<FileItem[] | null>(null);
  const [tree, setTree] = useState<TreeFolder[]>([]);
  const [moveDest, setMoveDest] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<
    { kind: "file" | "folder"; id: string; name: string; trashed?: number } | { kind: "folder-done"; name: string; trashed: number } | null
  >(null);
  const [bulkDeleteTargets, setBulkDeleteTargets] = useState<FileItem[] | null>(null);
  const [detailsTarget, setDetailsTarget] = useState<FileItem | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const completedSeenRef = useRef<Set<string>>(new Set());
  const failedToastedRef = useRef<Set<string>>(new Set());

  // Navigation requests from search / Recent / Starred / Storage.
  useEffect(() => {
    if (!navigateTo) return;
    setFolderId(navigateTo.folderId);
  }, [navigateTo?.nonce]); // eslint-disable-line react-hooks/exhaustive-deps

  const preselect = useMemo(
    () =>
      navigateTo?.selectId
        ? { ids: [navigateTo.selectId], nonce: navigateTo.nonce }
        : undefined,
    [navigateTo],
  );

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const v = await fetchFolder(folderId);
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

  // Backend list for the scope dropdown (name, kind, used/total,
  // read-only mark).
  useEffect(() => {
    fetchBackends()
      .then((d) =>
        setScopeBackends(
          (d.backends || []).map((b) => ({
            name: b.name,
            kind: b.kind,
            usedBytes: b.used_bytes,
            capacityBytes: b.capacity_bytes,
            writeAllowed: b.write_allowed,
          })),
        ),
      )
      .catch(() => setScopeBackends([]));
  }, [refreshTick]);

  // Task store subscription: refresh the file list when an upload
  // finishes, and surface failures once (the floating panel shows
  // the tasks themselves).
  useEffect(
    () =>
      subscribeUploadTasks((snap) => {
        let finished = false;
        for (const t of snap.tasks) {
          if (t.status === "completed" && !completedSeenRef.current.has(t.id)) {
            completedSeenRef.current.add(t.id);
            finished = true;
          }
          if (t.status === "failed" && !failedToastedRef.current.has(t.id)) {
            failedToastedRef.current.add(t.id);
            toast.error(`${t.name} 上传失败：${t.error || "未知错误"}`);
            finished = true;
          }
        }
        if (finished) void load();
      }),
    [load],
  );

  // v0.9.0: the ⌘K palette's 上传文件 action navigates here with a
  // request to open the file picker. Open it once, then consume.
  useEffect(() => {
    if (!uploadOpenRequest) return;
    fileInputRef.current?.click();
    onUploadOpenConsumed?.();
  }, [uploadOpenRequest, onUploadOpenConsumed]);

  const setViewModePersist = (m: "list" | "grid") => {
    setViewMode(m);
    try {
      localStorage.setItem("freepool-files-view", m);
    } catch {
      // Storage unavailable — view mode just doesn't persist.
    }
  };

  const openMove = async (targets: FileItem[]) => {
    setMoveTargets(targets);
    setMoveDest("");
    try {
      const d = await fetchFolderTree();
      setTree(d.folders || []);
    } catch (e) {
      toast.error(`加载文件夹列表失败：${(e as Error).message}`);
      setTree([]);
    }
  };

  const doMove = async () => {
    if (!moveTargets) return;
    const reason = await validateMove(moveTargets, moveDest);
    if (reason) {
      toast.error(reason);
      return;
    }
    try {
      for (const t of moveTargets) {
        if (t.kind === "file") await moveFile(t.id, moveDest);
        else await moveFolder(t.id, moveDest);
      }
      toast.success(moveTargets.length > 1 ? `已移动 ${moveTargets.length} 个项目` : "已移动");
      setMoveTargets(null);
      void load();
    } catch (e) {
      toast.error(`移动失败：${(e as Error).message}`);
    }
  };

  // Drag-to-move (row/card drop or breadcrumb drop): same
  // validation, no dialog.
  const doMoveItems = async (targets: FileItem[], targetId: string) => {
    setDropTargetId(null);
    const reason = await validateMove(targets, targetId);
    if (reason) {
      toast.error(reason);
      return;
    }
    try {
      for (const t of targets) {
        if (t.kind === "file") await moveFile(t.id, targetId);
        else await moveFolder(t.id, targetId);
      }
      toast.success(targets.length > 1 ? `已移动 ${targets.length} 个项目` : "已移动");
      void load();
    } catch (e) {
      toast.error(`移动失败：${(e as Error).message}`);
    }
  };

  const doCreateFolder = async () => {
    const err = validateFolderName(createName, (view?.folders || []).map((f) => f.name));
    if (err) {
      toast.error(err);
      return;
    }
    const n = createName.trim();
    try {
      await createFolder(folderId, n);
      toast.success("已创建文件夹");
      setCreateOpen(false);
      setCreateName("");
      void load();
    } catch (e) {
      toast.error(`创建失败：${(e as Error).message}`);
    }
  };

  const doRename = async () => {
    if (!renameTarget) return;
    const n = renameName.trim();
    if (!n || n === renameTarget.name) return;
    try {
      if (renameTarget.kind === "file") await renameFile(renameTarget.id, n);
      else await renameFolder(renameTarget.id, n);
      toast.success("已重命名");
      setRenameTarget(null);
      void load();
    } catch (e) {
      toast.error(`重命名失败：${(e as Error).message}`);
    }
  };

  const doDelete = async () => {
    if (!deleteTarget || deleteTarget.kind === "folder-done") return;
    try {
      if (deleteTarget.kind === "file") {
        await softDeleteFile(deleteTarget.id);
        toast.success("已放进回收站");
      } else {
        const d = await deleteFolder(deleteTarget.id);
        setDeleteTarget({ kind: "folder-done", name: deleteTarget.name, trashed: d.files_trashed || 0 });
        void load();
        return;
      }
      setDeleteTarget(null);
      void load();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
    }
  };

  // v0.13.0: bulk delete — files go to trash, folders trash their
  // contents; the toast reports both counts.
  const doBulkDelete = async () => {
    if (!bulkDeleteTargets) return;
    const targets = bulkDeleteTargets;
    setBulkDeleteTargets(null);
    let trashedFiles = 0;
    try {
      for (const t of targets) {
        if (t.kind === "file") {
          await softDeleteFile(t.id);
          trashedFiles++;
        } else {
          const d = await deleteFolder(t.id);
          trashedFiles += d.files_trashed || 0;
        }
      }
      toast.success(`已删除 ${targets.length} 个项目，${trashedFiles} 个文件进了回收站`);
      void load();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
      void load();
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

  const doDownload = async (id: string) => {
    try {
      const d = await downloadUrl(id);
      window.open(d.url, "_blank");
    } catch (e) {
      toast.error(`下载失败：${(e as Error).message}`);
    }
  };

  // v0.12.0: uploads go through the shared queue (3 at a time).
  // Invalid files are rejected here with a toast and never become
  // tasks; valid ones enqueue and run in order. A backend scope
  // pins the upload to that backend (same relay path the old
  // per-device view used).
  // Overwrite confirmation for uploads (v0.14.6): the pre-check
  // lists the files that would overwrite a live file in this
  // folder; confirming uploads everything, cancelling uploads
  // only the files without a conflict.
  const [uploadConflicts, setUploadConflicts] = useState<{ files: File[]; conflicts: FileConflict[] } | null>(null);

  const enqueueFiles = async (files: File[]) => {
    const valid: File[] = [];
    for (const f of files) {
      if (f.size > MAX_UPLOAD_BYTES) {
        toast.error(`「${f.name}」超过 5 GiB，网页暂不支持，请用 rclone 或 API 分片上传。`);
      } else if (f.size <= 0) {
        toast.error(`「${f.name}」是空文件，无法上传。`);
      } else {
        valid.push(f);
      }
    }
    if (valid.length === 0) return;
    // Pre-check before any upload starts. The check is advisory:
    // if it fails, upload anyway — the backend overwrites by path
    // regardless, and a file created in between is covered by the
    // same rule.
    let conflicts: FileConflict[] = [];
    try {
      const res = await checkConflicts(valid.map((f) => ({ folder_id: folderId, name: f.name })));
      conflicts = res.conflicts ?? [];
    } catch {
      conflicts = [];
    }
    if (conflicts.length > 0) {
      setUploadConflicts({ files: valid, conflicts });
      return;
    }
    enqueueUploads(valid, { folderId, ...(backendScope ? { backendPin: backendScope } : {}) });
  };

  const confirmUploadConflicts = () => {
    if (!uploadConflicts) return;
    enqueueUploads(uploadConflicts.files, { folderId, ...(backendScope ? { backendPin: backendScope } : {}) });
    setUploadConflicts(null);
  };

  const cancelUploadConflicts = () => {
    if (!uploadConflicts) return;
    const conflicted = new Set(uploadConflicts.conflicts.map((c) => c.name));
    const rest = uploadConflicts.files.filter((f) => !conflicted.has(f.name));
    if (rest.length > 0) {
      enqueueUploads(rest, { folderId, ...(backendScope ? { backendPin: backendScope } : {}) });
      toast.info(`已跳过 ${uploadConflicts.conflicts.length} 个同名文件，只上传其余 ${rest.length} 个文件。`);
    } else {
      toast.info("已取消上传。");
    }
    setUploadConflicts(null);
  };

  const folders = useMemo(() => {
    const list = [...(view?.folders || [])];
    const cmp =
      sortKey === "size"
        ? (a: (typeof list)[number], b: (typeof list)[number]) => a.size - b.size
        : (a: (typeof list)[number], b: (typeof list)[number]) => a.name.localeCompare(b.name, "zh");
    return list.sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [view, sortKey, sortDesc]);
  const files = useMemo(() => {
    // A backend scope filters files client-side; folders stay
    // navigable (their contents filter the same way once opened).
    const list = (view?.files || []).filter((f) => !backendScope || f.backend === backendScope);
    const cmp =
      sortKey === "name"
        ? (a: FileRow, b: FileRow) => a.name.localeCompare(b.name, "zh")
        : sortKey === "size"
          ? (a: FileRow, b: FileRow) => a.size - b.size
          : (a: FileRow, b: FileRow) => (a.updated_at || a.created_at) - (b.updated_at || b.created_at);
    return list.sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [view, sortKey, sortDesc, backendScope]);

  const items: FileItem[] = useMemo(
    () => [...folders.map(folderItemFromEntry), ...files.map(fileItemFromRow)],
    [folders, files],
  );

  const breadcrumb = view?.breadcrumb || [{ id: "", name: "根目录" }];
  // Full path of the current folder, for excluding a moved folder
  // itself and its descendants from the move targets.
  const currentPath = breadcrumb
    .filter((c) => c.name !== "根目录")
    .map((c) => c.name)
    .join("/");
  const folderPath = (name: string) => (currentPath ? `${currentPath}/${name}` : name);
  const moveOptions = useMemo(() => {
    if (!moveTargets) return tree;
    const excluded = moveTargets.filter((t) => t.kind === "folder").map((t) => folderPath(t.name));
    if (excluded.length === 0) return tree;
    return tree.filter((f) => !excluded.some((p) => f.path === p || f.path.startsWith(p + "/")));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tree, moveTargets]);

  const handleDoubleClick = (item: FileItem) => {
    if (item.kind === "folder") setFolderId(item.id);
    else {
      setRenameTarget({ kind: "file", id: item.id, name: item.name });
      setRenameName(item.name);
    }
  };

  const handleAction = (item: FileItem, action: FileMenuAction) => {
    switch (action) {
      case "open":
        if (item.kind === "folder") setFolderId(item.id);
        else void doDownload(item.id);
        break;
      case "download":
        void doDownload(item.id);
        break;
      case "rename":
        setRenameTarget({ kind: item.kind, id: item.id, name: item.name });
        setRenameName(item.name);
        break;
      case "move":
        void openMove([item]);
        break;
      case "delete":
        setDeleteTarget({ kind: item.kind, id: item.id, name: item.name });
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
    if (action === "move") void openMove(selected);
    else if (action === "delete") setBulkDeleteTargets(selected);
  };

  const handleDropFiles = (dropped: File[]) => {
    if (readOnly) {
      toast.error("迁移进行中，当前为只读模式，写操作已暂停。");
      return;
    }
    enqueueFiles(dropped);
  };

  // Breadcrumb drop: the dragged ids travel on the drag event
  // (FileList sets them on dragstart). A drop that changes
  // nothing (already in this folder, or a folder onto itself)
  // makes no request at all.
  const handleBreadcrumbDrop = (id: string, e: React.DragEvent) => {
    setDropTargetId(null);
    try {
      const ids = JSON.parse(e.dataTransfer.getData("text/freepool-items") || "[]") as string[];
      const targets = items.filter((i) => ids.includes(i.id));
      const toMove = filterMoveTargets(targets, id, folderId);
      if (toMove.length > 0) void doMoveItems(toMove, id);
    } catch {
      // Not a file drag — ignore.
    }
  };

  return (
    <div className="flex flex-col gap-4">
      <input
        ref={fileInputRef}
        type="file"
        multiple
        className="hidden"
        onChange={(e) => {
          const fs = Array.from(e.target.files || []);
          e.target.value = "";
          if (fs.length > 0) enqueueFiles(fs);
        }}
      />

      {selection.length > 0 ? (
        <FileSelectionBar
          items={selection}
          variant="files"
          readOnly={readOnly}
          onBulkAction={handleBulkAction}
          onClearSelection={() => setClearSelectionNonce((n) => n + 1)}
        />
      ) : (
        <FileToolbar
          readOnly={readOnly}
          onUploadClick={() => fileInputRef.current?.click()}
          onNewFolder={() => setCreateOpen(true)}
          backends={scopeBackends}
          scope={backendScope}
          onScopeChange={onBackendScopeChange}
          viewMode={viewMode}
          onViewModeChange={setViewModePersist}
          showHelp
        />
      )}

      <FileBreadcrumbs
        items={breadcrumb}
        onNavigate={setFolderId}
        onDropFolder={handleBreadcrumbDrop}
        dropTargetId={dropTargetId}
      />

      <FileList
        items={items}
        variant="files"
        viewMode={viewMode}
        loading={loading}
        empty={
          <EmptyState
            icon={FolderIcon}
            title="这个目录是空的"
            description="暂无文件。"
            action={
              <RoButton readOnly={readOnly}>
                <Button disabled={readOnly} onClick={() => fileInputRef.current?.click()}>
                  <Upload className="size-4" />
                  上传文件
                </Button>
              </RoButton>
            }
          />
        }
        dragHint="松开以上传到当前目录"
        onDropFiles={handleDropFiles}
        readOnly={readOnly}
        onDoubleClick={handleDoubleClick}
        onAction={handleAction}
        onToggleStar={doStar}
        onMoveItems={doMoveItems}
        onDragTargetChange={setDropTargetId}
        dropTargetId={dropTargetId}
        preselect={preselect}
        onSelectionChange={setSelection}
        clearSelectionNonce={clearSelectionNonce}
        currentFolderId={folderId}
        sortKey={sortKey}
        sortDesc={sortDesc}
        onSortChange={(key, desc) => {
          setSortKey(key);
          setSortDesc(desc);
        }}
      />

      {/* Drop zone: full-width, ~198px tall on desktop, clickable
          and keyboard-selectable; files can also be dropped
          anywhere on the list above. */}
      <div
        role="button"
        tabIndex={0}
        aria-label="上传文件：拖放文件到此处，或按 Enter 选择文件"
        onClick={() => {
          if (!readOnly) fileInputRef.current?.click();
        }}
        onKeyDown={(e) => {
          if ((e.key === "Enter" || e.key === " ") && !readOnly) {
            e.preventDefault();
            fileInputRef.current?.click();
          }
        }}
        onDragOver={(e) => {
          e.preventDefault();
        }}
        onDrop={(e) => {
          e.preventDefault();
          handleDropFiles(Array.from(e.dataTransfer.files || []));
        }}
        className="flex h-32 w-full cursor-pointer flex-col items-center justify-center gap-2 rounded-xl border-2 border-dashed border-muted-foreground/30 transition-colors hover:border-primary/50 hover:bg-primary/5 md:h-[198px]"
      >
        <Upload className="size-7 text-muted-foreground" />
        <p className="text-sm font-medium">拖放文件到此处上传</p>
        <p className="text-xs text-muted-foreground">或点击选择文件</p>
      </div>

      <CreateFolderDialog
        open={createOpen}
        name={createName}
        onNameChange={setCreateName}
        existingNames={(view?.folders || []).map((f) => f.name)}
        onCreate={() => void doCreateFolder()}
        onClose={() => setCreateOpen(false)}
      />

      <RenameDialog
        open={renameTarget !== null}
        title={renameTarget?.kind === "file" ? "重命名文件" : "重命名文件夹"}
        description="仅修改名称。"
        name={renameName}
        onNameChange={setRenameName}
        onSave={() => void doRename()}
        onClose={() => setRenameTarget(null)}
      />

      <MoveDialog
        open={moveTargets !== null}
        title={
          moveTargets && moveTargets.length > 1
            ? `移动 ${moveTargets.length} 个项目`
            : `移动「${moveTargets?.[0]?.name ?? ""}」`
        }
        options={moveOptions}
        value={moveDest}
        onValueChange={setMoveDest}
        onMove={() => void doMove()}
        onClose={() => setMoveTargets(null)}
      />

      <ConfirmDialog
        open={!!deleteTarget && deleteTarget.kind !== "folder-done"}
        title={
          deleteTarget?.kind === "folder"
            ? `删除文件夹「${deleteTarget.name}」？`
            : `删除「${deleteTarget?.name}」？`
        }
        description={
          deleteTarget?.kind === "folder"
            ? "里面的文件会全部进回收站，文件夹本身消失。"
            : "只是放进回收站，可以恢复。"
        }
        confirmLabel="删除"
        onConfirm={() => void doDelete()}
        onClose={() => setDeleteTarget(null)}
      />

      <ConfirmDialog
        open={bulkDeleteTargets !== null}
        title={`删除 ${bulkDeleteTargets?.length ?? 0} 个项目？`}
        description="文件会进回收站，文件夹里面的文件会全部进回收站，可以恢复。"
        confirmLabel="删除"
        onConfirm={() => void doBulkDelete()}
        onClose={() => setBulkDeleteTargets(null)}
      />

      {/* Overwrite confirmation (v0.14.6): the target folder
      already holds a live file with the same name. Confirming
      uploads everything (conflicted files overwrite); cancelling
      uploads only the files without a conflict. */}
      <ConfirmDialog
        open={uploadConflicts !== null}
        title="已存在同名文件"
        description="上传将覆盖已有文件，旧版本将被替换。确认覆盖以下文件？"
        confirmLabel="覆盖上传"
        items={(uploadConflicts?.conflicts ?? []).map((c) => formatConflictItem(c.path, c.existing.size))}
        onConfirm={confirmUploadConflicts}
        onClose={cancelUploadConflicts}
      />

      {/* Folder deleted notice (v0.5: files went to trash) */}
      <FolderDeletedDialog
        open={!!deleteTarget && deleteTarget.kind === "folder-done"}
        name={deleteTarget?.kind === "folder-done" ? deleteTarget.name : ""}
        trashed={deleteTarget?.kind === "folder-done" ? deleteTarget.trashed : 0}
        onClose={() => setDeleteTarget(null)}
      />

      <FileDetailsDialog
        open={detailsTarget !== null}
        item={detailsTarget}
        onClose={() => setDetailsTarget(null)}
      />
    </div>
  );
}
