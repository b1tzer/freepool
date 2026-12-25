// Files page (v0.13.0): thin — state + API calls only. All
// rendering goes through the shared file-manager set:
// FileToolbar, FileBreadcrumbs, FileList (rows/cards, multi-select,
// bulk bar, context menu, drag-drop), UploadTaskList and FileDialogs.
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
  FileList,
  FileToolbar,
  FolderDeletedDialog,
  MoveDialog,
  RenameDialog,
  UploadTaskList,
  fileItemFromRow,
  folderItemFromEntry,
  type FileBulkAction,
  type FileItem,
  type FileMenuAction,
  type FileSortKey,
} from "@/components/file-manager";
import {
  MAX_UPLOAD_BYTES,
  abortMultipart,
  buildUploadTaskRows,
  cancelUploadTask,
  createFolder,
  deleteFolder,
  discardUpload,
  discardUploadTaskRow,
  downloadUrl,
  enqueueUploads,
  fetchFolder,
  fetchFolderTree,
  fetchPendingUploads,
  getUploadTasks,
  loadMultipartStates,
  moveFile,
  moveFolder,
  reconcileTasksWithPending,
  removeMultipartState,
  renameFile,
  renameFolder,
  softDeleteFile,
  subscribeUploadTasks,
} from "@/lib/api";
import type {
  MultipartState,
  PendingUpload,
  UploadTaskRow,
  UploadTaskSnapshot,
} from "@/lib/api";
import type { FileRow, FolderView, TreeFolder } from "@/lib/types";

export function FilesPage({
  refreshTick,
  onLoaded,
  readOnly,
  uploadOpenRequest,
  onUploadOpenConsumed,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
  // v0.9.0: set by the ⌘K palette's 上传文件 action — open the file
  // picker once, then consume (same pattern as v0.8.1 add-device).
  uploadOpenRequest?: boolean;
  onUploadOpenConsumed?: () => void;
}) {
  const [folderId, setFolderId] = useState("");
  const [view, setView] = useState<FolderView | null>(null);
  const [loading, setLoading] = useState(true);
  const [search, setSearch] = useState("");
  const [sortKey, setSortKey] = useState<FileSortKey>("name");
  const [sortDesc, setSortDesc] = useState(false);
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
  const fileInputRef = useRef<HTMLInputElement>(null);
  // v0.12.0: one unified upload task list. Task records live in the
  // module-scope queue in lib/api.ts (localStorage, this browser
  // only); server pending rows merge into the same list. Completed
  // and failed tasks stay as history; unfinished ones sit on top
  // with Resume / Discard.
  const [taskSnap, setTaskSnap] = useState<UploadTaskSnapshot>(() => getUploadTasks());
  const [pending, setPending] = useState<PendingUpload[]>([]);
  const [mpStates, setMpStates] = useState<MultipartState[]>([]);
  const [resumeTarget, setResumeTarget] = useState<{ state: MultipartState; taskId?: string } | null>(null);
  const [retryTarget, setRetryTarget] = useState<{
    taskId: string;
    name: string;
    size: number;
    folderId: string;
    backendPin?: string;
    resumeState?: MultipartState;
    fileId?: string;
    kind: "single" | "multipart" | "relay";
  } | null>(null);
  const [discardTarget, setDiscardTarget] = useState<UploadTaskRow | null>(null);
  const resumeInputRef = useRef<HTMLInputElement>(null);
  const retryInputRef = useRef<HTMLInputElement>(null);
  const completedSeenRef = useRef<Set<string>>(new Set());
  const failedToastedRef = useRef<Set<string>>(new Set());

  const taskRows = useMemo(
    () => buildUploadTaskRows(taskSnap, pending, mpStates),
    [taskSnap, pending, mpStates],
  );

  const loadPending = useCallback(async () => {
    try {
      const d = await fetchPendingUploads();
      const rows = d.uploads || [];
      setPending(rows);
      // Drop saved progress whose server row is gone (completed or
      // expired): it can never resume.
      const live = new Set(rows.map((r) => r.id));
      const states = loadMultipartStates();
      const kept = states.filter((s) => live.has(s.file_id));
      if (kept.length !== states.length) {
        for (const s of states) if (!live.has(s.file_id)) removeMultipartState(s.file_id);
      }
      setMpStates(kept);
      reconcileTasksWithPending(rows);
    } catch {
      // The pending list is advisory; a failed load must not block
      // the file list. Local progress is still shown on retry.
      setMpStates(loadMultipartStates());
    }
  }, []);

  useEffect(() => {
    void loadPending();
  }, [loadPending]);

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

  // Task store subscription: refresh the file list when an upload
  // finishes, and surface failures once (the list itself shows the
  // error; the toast is the nudge).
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
        setTaskSnap(snap);
        // Keep the saved multipart progress fresh on every task
        // update (localStorage read, no fetch): the rows show live
        // part counts, and a failed multipart task gets its 继续上传
        // button the moment it fails instead of after the next
        // pending-list fetch.
        setMpStates(loadMultipartStates());
        if (finished) {
          void load();
          void loadPending();
        }
      }),
    [load, loadPending],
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

  const doCreateFolder = async () => {
    const n = createName.trim();
    if (!n) {
      toast.error("文件夹名称不能为空");
      return;
    }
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
  // tasks; valid ones enqueue and run in order.
  const enqueueFiles = (files: File[]) => {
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
    if (valid.length > 0) enqueueUploads(valid, { folderId });
  };

  // v0.12.0: retry a failed task. The file bytes are gone after a
  // refresh, so the user re-selects the same file (name + size must
  // match). A retry reuses the task record; a stale server row from
  // the failed attempt is discarded first (except for a multipart
  // resume, which continues the same row).
  const doRetry = async (file: File) => {
    const target = retryTarget;
    if (!target) return;
    setRetryTarget(null);
    if (file.name !== target.name || file.size !== target.size) {
      toast.error("请选择与失败任务相同的文件（名称和大小一致）。");
      return;
    }
    if (target.resumeState) {
      enqueueUploads([file], {
        folderId: target.resumeState.folder_id,
        reuseTaskId: target.taskId,
        resume: target.resumeState,
      });
      return;
    }
    if (target.fileId) {
      try {
        if (target.kind === "multipart") await abortMultipart(target.fileId);
        else await discardUpload(target.fileId);
      } catch {
        // Row already expired or gone — the retry still starts over.
      }
    }
    enqueueUploads([file], {
      folderId: target.folderId,
      backendPin: target.backendPin,
      reuseTaskId: target.taskId,
    });
  };

  const doDiscard = async () => {
    if (!discardTarget) return;
    const target = discardTarget;
    setDiscardTarget(null);
    try {
      await discardUploadTaskRow(target);
      toast.success("已放弃上传");
      void loadPending();
      void load();
    } catch (e) {
      toast.error(`放弃失败：${(e as Error).message}`);
      void loadPending();
    }
  };

  // History rows (completed / failed) are local records only:
  // removing one needs no confirmation.
  const removeHistoryRow = async (row: UploadTaskRow) => {
    try {
      await discardUploadTaskRow(row);
    } catch (e) {
      toast.error(`移除失败：${(e as Error).message}`);
    }
  };

  const q = search.trim().toLowerCase();
  const folders = useMemo(() => {
    const list = (view?.folders || []).filter((f) => !q || f.name.toLowerCase().includes(q));
    return list.sort((a, b) => a.name.localeCompare(b.name, "zh"));
  }, [view, q]);
  const files = useMemo(() => {
    const list = (view?.files || []).filter((f) => !q || f.name.toLowerCase().includes(q));
    const cmp =
      sortKey === "name"
        ? (a: FileRow, b: FileRow) => a.name.localeCompare(b.name, "zh")
        : sortKey === "size"
          ? (a: FileRow, b: FileRow) => a.size - b.size
          : (a: FileRow, b: FileRow) => a.created_at - b.created_at;
    return list.sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [view, q, sortKey, sortDesc]);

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

  const handleOpen = (item: FileItem) => {
    if (item.kind === "folder") setFolderId(item.id);
    else void doDownload(item.id);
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
      {/* v0.11.0: resume picker — re-select the same file to
          continue an unfinished multipart upload. */}
      <input
        ref={resumeInputRef}
        type="file"
        className="hidden"
        onChange={(e) => {
          const f = e.target.files?.[0];
          e.target.value = "";
          const target = resumeTarget;
          setResumeTarget(null);
          if (f && target) {
            enqueueUploads([f], {
              folderId: target.state.folder_id,
              reuseTaskId: target.taskId,
              resume: target.state,
            });
          }
        }}
      />
      {/* v0.12.0: retry picker — re-select the same file to retry
          a failed task (name + size must match). */}
      <input
        ref={retryInputRef}
        type="file"
        className="hidden"
        onChange={(e) => {
          const f = e.target.files?.[0];
          e.target.value = "";
          if (f) void doRetry(f);
        }}
      />

      <FileToolbar
        readOnly={readOnly}
        onUploadClick={() => fileInputRef.current?.click()}
        onNewFolder={() => setCreateOpen(true)}
        search={search}
        onSearchChange={setSearch}
        sortKey={sortKey}
        onSortKeyChange={setSortKey}
        sortDesc={sortDesc}
        onSortDescChange={setSortDesc}
        viewMode={viewMode}
        onViewModeChange={setViewModePersist}
        hint="单文件最大 5 GiB；更大文件请用 rclone 或 API 分片上传。"
      />

      <FileBreadcrumbs items={breadcrumb} onNavigate={setFolderId} />

      {/* v0.12.0: one unified upload task list — active and queued
          tasks on top, failed and completed history below. */}
      <UploadTaskList
        rows={taskRows}
        readOnly={readOnly}
        onCancel={(row) => {
          if (row.taskId) cancelUploadTask(row.taskId);
        }}
        onResume={(row) => {
          if (row.resumeState) {
            setResumeTarget({ state: row.resumeState, taskId: row.taskId });
            resumeInputRef.current?.click();
          }
        }}
        onRetry={(row) => {
          if (!row.taskId) return;
          setRetryTarget({
            taskId: row.taskId,
            name: row.name,
            size: row.size,
            folderId: row.folderId,
            backendPin: row.backendPin,
            resumeState: row.resumeState,
            fileId: row.fileId,
            kind: row.kind,
          });
          retryInputRef.current?.click();
        }}
        onDiscard={(row) => {
          if (row.status === "queued" || row.serverOnly) setDiscardTarget(row);
          else void removeHistoryRow(row);
        }}
      />

      <FileList
        items={items}
        variant="files"
        viewMode={viewMode}
        loading={loading}
        empty={
          <EmptyState
            icon={FolderIcon}
            title={q ? "没有匹配的文件" : "这个目录是空的"}
            description={q ? "换个关键词再试。" : "上传文件或新建文件夹，也可以直接把文件拖进来。"}
            action={
              !q ? (
                <RoButton readOnly={readOnly}>
                  <Button disabled={readOnly} onClick={() => fileInputRef.current?.click()}>
                    <Upload className="size-4" />
                    选择文件上传
                  </Button>
                </RoButton>
              ) : undefined
            }
          />
        }
        dragHint="松开以上传到当前目录"
        onDropFiles={handleDropFiles}
        readOnly={readOnly}
        onOpen={handleOpen}
        onAction={handleAction}
        onBulkAction={handleBulkAction}
      />

      <CreateFolderDialog
        open={createOpen}
        name={createName}
        onNameChange={setCreateName}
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
            : "只是放进回收站，7 天内可以恢复。"
        }
        confirmLabel="删除"
        onConfirm={() => void doDelete()}
        onClose={() => setDeleteTarget(null)}
      />

      <ConfirmDialog
        open={bulkDeleteTargets !== null}
        title={`删除 ${bulkDeleteTargets?.length ?? 0} 个项目？`}
        description="文件会进回收站，文件夹里面的文件会全部进回收站，7 天内可以恢复。"
        confirmLabel="删除"
        onConfirm={() => void doBulkDelete()}
        onClose={() => setBulkDeleteTargets(null)}
      />

      {/* Discard unfinished upload confirm (v0.11.0) */}
      <ConfirmDialog
        open={!!discardTarget}
        title={`放弃上传「${discardTarget?.name}」？`}
        description={
          discardTarget?.kind === "multipart"
            ? "已上传的部分会一起删除，预留的空间会释放。之后要传只能重新开始。"
            : "这个没传完的文件会被丢弃，预留的空间会释放。"
        }
        confirmLabel="放弃"
        onConfirm={() => void doDiscard()}
        onClose={() => setDiscardTarget(null)}
      />

      {/* Folder deleted notice (v0.5: files went to trash) */}
      <FolderDeletedDialog
        open={!!deleteTarget && deleteTarget.kind === "folder-done"}
        name={deleteTarget?.kind === "folder-done" ? deleteTarget.name : ""}
        trashed={deleteTarget?.kind === "folder-done" ? deleteTarget.trashed : 0}
        onClose={() => setDeleteTarget(null)}
      />
    </div>
  );
}
