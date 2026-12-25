// Per-device file browser (v0.10.0, unified in v0.13.0): the live
// files of one backend, flat list with virtual paths. Uploads here
// are pinned to this backend and relayed through FreePool (the
// browser cannot PUT directly to a disk backend); rename / move /
// delete work the same as in Files. Rendering goes through the
// shared file-manager set.
import { ArrowLeft, File as FileIcon, RefreshCw, Upload } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
import { Button } from "@/components/ui/button";
import {
  ConfirmDialog,
  EmptyState,
  FileList,
  FileToolbar,
  MoveDialog,
  RenameDialog,
  UploadTaskList,
  fileItemFromBackend,
  type FileBulkAction,
  type FileItem,
  type FileMenuAction,
} from "@/components/file-manager";
import {
  MAX_UPLOAD_BYTES,
  abortMultipart,
  buildUploadTaskRows,
  cancelUploadTask,
  discardUpload,
  discardUploadTaskRow,
  downloadUrl,
  enqueueUploads,
  fetchBackendFiles,
  fetchFolderTree,
  fetchPendingUploads,
  getUploadTasks,
  loadMultipartStates,
  moveFile,
  reconcileTasksWithPending,
  removeMultipartState,
  renameFile,
  softDeleteFile,
  subscribeUploadTasks,
} from "@/lib/api";
import type {
  MultipartState,
  PendingUpload,
  UploadTaskRow,
  UploadTaskSnapshot,
} from "@/lib/api";
import type { BackendFileView, BackendInfo, TreeFolder } from "@/lib/types";
import { fmtSize } from "@/lib/utils";

export function DeviceFilesView({
  backend,
  readOnly,
  onBack,
  onFilesChanged,
}: {
  backend: BackendInfo;
  readOnly?: boolean;
  onBack: () => void;
  // File counts on the backend list change after upload/delete.
  onFilesChanged?: () => void;
}) {
  const [files, setFiles] = useState<BackendFileView[]>([]);
  const [totalFiles, setTotalFiles] = useState(0);
  const [totalBytes, setTotalBytes] = useState(0);
  const [loading, setLoading] = useState(true);
  const [search, setSearch] = useState("");
  const fileInputRef = useRef<HTMLInputElement>(null);
  // v0.12.0: uploads go through the shared queue (see lib/api.ts);
  // this view shows its own tasks (pinned to this backend) from
  // the same unified task list as the Files view.
  const [taskSnap, setTaskSnap] = useState<UploadTaskSnapshot>(() => getUploadTasks());
  const [pending, setPending] = useState<PendingUpload[]>([]);
  const [mpStates, setMpStates] = useState<MultipartState[]>([]);
  const [resumeTarget, setResumeTarget] = useState<{ state: MultipartState; taskId?: string } | null>(null);
  const [retryTarget, setRetryTarget] = useState<{
    taskId: string;
    name: string;
    size: number;
    resumeState?: MultipartState;
    fileId?: string;
    kind: "single" | "multipart" | "relay";
  } | null>(null);
  const [discardTarget, setDiscardTarget] = useState<UploadTaskRow | null>(null);
  const resumeInputRef = useRef<HTMLInputElement>(null);
  const retryInputRef = useRef<HTMLInputElement>(null);
  const completedSeenRef = useRef<Set<string>>(new Set());
  const failedToastedRef = useRef<Set<string>>(new Set());

  const taskRows = useMemo(() => {
    const all = buildUploadTaskRows(taskSnap, pending, mpStates);
    return all.filter((r) => r.backendPin === backend.name || (r.serverOnly && r.backend === backend.name));
  }, [taskSnap, pending, mpStates, backend.name]);

  const loadPending = useCallback(async () => {
    try {
      const d = await fetchPendingUploads();
      const rows = d.uploads || [];
      setPending(rows);
      const live = new Set(rows.map((r) => r.id));
      const states = loadMultipartStates();
      const kept = states.filter((s) => live.has(s.file_id));
      if (kept.length !== states.length) {
        for (const s of states) if (!live.has(s.file_id)) removeMultipartState(s.file_id);
      }
      setMpStates(kept);
      reconcileTasksWithPending(rows);
    } catch {
      setMpStates(loadMultipartStates());
    }
  }, []);

  useEffect(() => {
    void loadPending();
  }, [loadPending]);

  const [renameTarget, setRenameTarget] = useState<FileItem | null>(null);
  const [renameName, setRenameName] = useState("");
  const [moveTargets, setMoveTargets] = useState<FileItem[] | null>(null);
  const [tree, setTree] = useState<TreeFolder[]>([]);
  const [moveDest, setMoveDest] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<FileItem | null>(null);
  const [bulkDeleteTargets, setBulkDeleteTargets] = useState<FileItem[] | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const d = await fetchBackendFiles(backend.name);
      setFiles(d.files || []);
      setTotalFiles(d.total_files);
      setTotalBytes(d.total_bytes);
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [backend.name]);

  useEffect(() => {
    void load();
  }, [load]);

  // Task store subscription: refresh this backend's file list when
  // one of its uploads finishes, and surface failures once.
  useEffect(
    () =>
      subscribeUploadTasks((snap) => {
        let finished = false;
        for (const t of snap.tasks) {
          if (t.backendPin !== backend.name) continue;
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
          onFilesChanged?.();
        }
      }),
    [load, loadPending, onFilesChanged, backend.name],
  );

  const doDownload = async (id: string) => {
    try {
      const d = await downloadUrl(id);
      window.open(d.url, "_blank");
    } catch (e) {
      toast.error(`下载失败：${(e as Error).message}`);
    }
  };

  // v0.12.0: uploads go through the shared queue (3 at a time),
  // pinned to this backend. Invalid files are rejected here with a
  // toast and never become tasks.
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
    if (valid.length > 0) enqueueUploads(valid, { folderId: "", backendPin: backend.name });
  };

  // v0.12.0: retry a failed task (re-select the same file; name +
  // size must match). A stale server row from the failed attempt is
  // discarded first, except for a multipart resume, which continues
  // the same row.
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
        backendPin: backend.name,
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
      folderId: "",
      backendPin: backend.name,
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
      for (const t of moveTargets) await moveFile(t.id, moveDest);
      toast.success(moveTargets.length > 1 ? `已移动 ${moveTargets.length} 个项目` : "已移动");
      setMoveTargets(null);
      void load();
    } catch (e) {
      toast.error(`移动失败：${(e as Error).message}`);
    }
  };

  const doRename = async () => {
    if (!renameTarget) return;
    const n = renameName.trim();
    if (!n || n === renameTarget.name) return;
    try {
      await renameFile(renameTarget.id, n);
      toast.success("已重命名");
      setRenameTarget(null);
      void load();
    } catch (e) {
      toast.error(`重命名失败：${(e as Error).message}`);
    }
  };

  const doDelete = async () => {
    if (!deleteTarget) return;
    try {
      await softDeleteFile(deleteTarget.id);
      toast.success("已放进回收站");
      setDeleteTarget(null);
      void load();
      onFilesChanged?.();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
    }
  };

  const doBulkDelete = async () => {
    if (!bulkDeleteTargets) return;
    const targets = bulkDeleteTargets;
    setBulkDeleteTargets(null);
    try {
      for (const t of targets) await softDeleteFile(t.id);
      toast.success(`已删除 ${targets.length} 个文件，7 天内可以恢复`);
      void load();
      onFilesChanged?.();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
      void load();
    }
  };

  const q = search.trim().toLowerCase();
  const items = useMemo(
    () =>
      files
        .filter((f) => !q || f.name.toLowerCase().includes(q) || f.path.toLowerCase().includes(q))
        .map(fileItemFromBackend),
    [files, q],
  );

  const handleOpen = (item: FileItem) => {
    void doDownload(item.id);
  };

  const handleAction = (item: FileItem, action: FileMenuAction) => {
    switch (action) {
      case "open":
      case "download":
        void doDownload(item.id);
        break;
      case "rename":
        setRenameTarget(item);
        setRenameName(item.name);
        break;
      case "move":
        void openMove([item]);
        break;
      case "delete":
        setDeleteTarget(item);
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
      {/* v0.12.0: resume / retry pickers — re-select the same file
          to continue or retry a task (name + size must match). */}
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
              backendPin: backend.name,
              reuseTaskId: target.taskId,
              resume: target.state,
            });
          }
        }}
      />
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

      {/* Header: back + totals */}
      <div className="flex flex-wrap items-center gap-2">
        <Button variant="outline" size="sm" onClick={onBack}>
          <ArrowLeft className="size-4" />
          返回设备列表
        </Button>
        <div className="min-w-0">
          <p className="truncate font-medium tracking-tight">{backend.name}</p>
          <p className="text-xs text-muted-foreground tabular-nums">
            {totalFiles} 个文件 · 已用 {fmtSize(totalBytes)}
          </p>
        </div>
        <span className="ml-auto flex flex-wrap items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => void load()}>
            <RefreshCw className="size-4" />
            刷新
          </Button>
        </span>
      </div>

      <FileToolbar
        readOnly={readOnly}
        uploadLabel="上传到该设备"
        onUploadClick={() => fileInputRef.current?.click()}
        search={search}
        onSearchChange={setSearch}
        searchPlaceholder="搜索该设备的文件名或路径…"
        hint="单文件最大 5 GiB；更大文件请用 rclone 或 API 分片上传。"
      />

      {/* v0.12.0: this backend's upload tasks (shared queue). */}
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
        variant="device"
        viewMode="list"
        loading={loading}
        empty={
          <EmptyState
            icon={FileIcon}
            title={q ? "没有匹配的文件" : "该设备上没有文件"}
            description={q ? "换个关键词再试。" : "选择文件上传到该设备，也可以直接把文件拖进来。"}
            action={
              !q ? (
                <RoButton readOnly={readOnly}>
                  <Button disabled={readOnly} onClick={() => fileInputRef.current?.click()}>
                    <Upload className="size-4" />
                    上传到该设备
                  </Button>
                </RoButton>
              ) : undefined
            }
          />
        }
        dragHint={`松开以上传到 ${backend.name}`}
        onDropFiles={handleDropFiles}
        readOnly={readOnly}
        onOpen={handleOpen}
        onAction={handleAction}
        onBulkAction={handleBulkAction}
      />

      <RenameDialog
        open={renameTarget !== null}
        title="重命名文件"
        description="仅修改文件名。"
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
        options={tree}
        value={moveDest}
        onValueChange={setMoveDest}
        onMove={() => void doMove()}
        onClose={() => setMoveTargets(null)}
      />

      <ConfirmDialog
        open={deleteTarget !== null}
        title={`删除「${deleteTarget?.name}」？`}
        description="只是放进回收站，7 天内可以恢复。"
        confirmLabel="删除"
        onConfirm={() => void doDelete()}
        onClose={() => setDeleteTarget(null)}
      />

      <ConfirmDialog
        open={bulkDeleteTargets !== null}
        title={`删除 ${bulkDeleteTargets?.length ?? 0} 个文件？`}
        description="只是放进回收站，7 天内可以恢复。"
        confirmLabel="删除"
        onConfirm={() => void doBulkDelete()}
        onClose={() => setBulkDeleteTargets(null)}
      />

      {/* Discard unfinished upload confirm */}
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
    </div>
  );
}
