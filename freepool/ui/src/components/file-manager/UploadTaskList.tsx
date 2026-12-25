// The unified upload task list (v0.12.0), restyled in v0.14.0
// as a floating panel: it no longer takes a place in the page
// flow, so navigating and scrolling never move it.
//
// Desktop: a compact bar at the bottom-right ("正在上传 x/y" +
// total progress) that expands to the per-task details on click
// and collapses again. Mobile: a circular 60px floating button
// above the bottom tab bar — an accent progress ring while
// uploading, a red ring when something failed and nothing is
// uploading, a failed-count badge on the corner — tap to expand
// the mobile-width task list, 收起 to fold back. Hidden when
// there are no tasks.
//
// The queue itself is unchanged (3 at a time, same localStorage
// key freepool-upload-tasks): this component subscribes to the
// module-scope store in lib/api.ts and owns the resume/retry file
// pickers, so any page can mount it once.
import { AlertTriangle, Check, ChevronDown, ChevronUp, X } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { Progress } from "@/components/ui/progress";
import {
  abortMultipart,
  buildUploadTaskRows,
  cancelUploadTask,
  discardUpload,
  discardUploadTaskRow,
  enqueueUploads,
  fetchPendingUploads,
  getUploadTasks,
  loadMultipartStates,
  reconcileTasksWithPending,
  subscribeUploadTasks,
  type MultipartState,
  type PendingUpload,
  type UploadTaskRow,
  type UploadTaskSnapshot,
} from "@/lib/api";
import { UploadTaskRow as TaskRow } from "./UploadTaskRow";

export function UploadTaskList({ readOnly }: { readOnly?: boolean }) {
  const [taskSnap, setTaskSnap] = useState<UploadTaskSnapshot>(() => getUploadTasks());
  const [pending, setPending] = useState<PendingUpload[]>([]);
  const [mpStates, setMpStates] = useState<MultipartState[]>([]);
  const [expanded, setExpanded] = useState(false);
  const [mobileOpen, setMobileOpen] = useState(false);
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
  const resumeInputRef = useRef<HTMLInputElement>(null);
  const retryInputRef = useRef<HTMLInputElement>(null);

  const rows = useMemo(() => buildUploadTaskRows(taskSnap, pending, mpStates), [taskSnap, pending, mpStates]);

  const loadPending = useCallback(async () => {
    try {
      const d = await fetchPendingUploads();
      const list = d.uploads || [];
      setPending(list);
      const live = new Set(list.map((r) => r.id));
      const states = loadMultipartStates();
      setMpStates(states.filter((s) => live.has(s.file_id)));
      reconcileTasksWithPending(list);
    } catch {
      setMpStates(loadMultipartStates());
    }
  }, []);

  useEffect(() => {
    void loadPending();
  }, [loadPending]);

  useEffect(
    () =>
      subscribeUploadTasks((snap) => {
        setTaskSnap(snap);
        setMpStates(loadMultipartStates());
        if (snap.tasks.some((t) => t.status === "completed" || t.status === "failed")) {
          void loadPending();
        }
      }),
    [loadPending],
  );

  const active = rows.filter((r) => r.status === "uploading" || r.status === "queued");
  const failed = rows.filter((r) => r.status === "failed");
  const uploading = rows.filter((r) => r.status === "uploading");
  const totalPct =
    uploading.length > 0
      ? Math.round(uploading.reduce((s, r) => s + r.pct, 0) / uploading.length)
      : active.length > 0
        ? 0
        : 100;

  const doDiscard = async (row: UploadTaskRow) => {
    try {
      await discardUploadTaskRow(row);
      void loadPending();
    } catch {
      // The row is already gone — the list refreshes anyway.
    }
  };

  const doRetry = async (file: File) => {
    const target = retryTarget;
    if (!target) return;
    setRetryTarget(null);
    if (file.name !== target.name || file.size !== target.size) return;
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

  const onCancel = (row: UploadTaskRow) => {
    if (row.taskId) cancelUploadTask(row.taskId);
  };
  const onResume = (row: UploadTaskRow) => {
    if (row.resumeState) {
      setResumeTarget({ state: row.resumeState, taskId: row.taskId });
      resumeInputRef.current?.click();
    }
  };
  const onRetry = (row: UploadTaskRow) => {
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
  };
  const onDiscard = (row: UploadTaskRow) => {
    void doDiscard(row);
  };

  if (rows.length === 0) return null;

  const barLabel =
    uploading.length > 0
      ? `正在上传 ${uploading.length}/${active.length || uploading.length}`
      : active.length > 0
        ? `等待上传 ${active.length} 个`
        : `上传任务（${rows.length}）`;

  const taskList = (
    <div className="flex max-h-[50vh] flex-col gap-2 overflow-y-auto">
      {rows.map((row) => (
        <TaskRow
          key={row.key}
          row={row}
          readOnly={readOnly}
          onResume={onResume}
          onRetry={onRetry}
          onDiscard={onDiscard}
          onCancel={onCancel}
        />
      ))}
    </div>
  );

  // Mobile FAB progress ring: accent while uploading, red when
  // failed with nothing uploading.
  const ringColor = failed.length > 0 && uploading.length === 0 ? "#ef4444" : "var(--primary)";
  const ringPct = uploading.length > 0 ? totalPct : failed.length > 0 ? 100 : 100;
  const R = 26;
  const CIRC = 2 * Math.PI * R;

  return (
    <>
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

      {/* Desktop floating panel */}
      <div className="fixed right-6 bottom-6 z-50 hidden w-[380px] flex-col gap-2 md:flex">
        {expanded ? (
          <div className="flex flex-col gap-3 rounded-xl border bg-background/95 p-4 shadow-lg backdrop-blur">
            <div className="flex items-center gap-2">
              <p className="flex-1 text-sm font-medium">上传任务</p>
              <p className="text-xs text-muted-foreground">任务记录仅保存在本浏览器。</p>
              <Button variant="ghost" size="icon" className="size-7" onClick={() => setExpanded(false)} title="收起">
                <ChevronDown className="size-4" />
              </Button>
            </div>
            {taskList}
          </div>
        ) : (
          <button
            type="button"
            onClick={() => setExpanded(true)}
            className="flex items-center gap-3 rounded-xl border bg-background/95 px-4 py-3 text-left shadow-lg backdrop-blur transition-colors hover:bg-accent/50"
          >
            <span className="flex-1">
              <span className="block text-sm font-medium tabular-nums">{barLabel}</span>
              <Progress value={totalPct} className="mt-1.5 h-1.5" />
            </span>
            {failed.length > 0 && (
              <span className="flex items-center gap-1 text-xs text-destructive">
                <AlertTriangle className="size-3.5" />
                {failed.length} 个失败
              </span>
            )}
            <ChevronUp className="size-4 shrink-0 text-muted-foreground" />
          </button>
        )}
      </div>

      {/* Mobile circular floating button */}
      <div className="fixed right-4 bottom-20 z-50 md:hidden">
        <button
          type="button"
          aria-label="上传任务"
          onClick={() => setMobileOpen((o) => !o)}
          className="relative flex size-[60px] items-center justify-center rounded-full border bg-background/95 shadow-lg"
        >
          <svg className="absolute inset-0 size-[60px] -rotate-90" viewBox="0 0 60 60" aria-hidden>
            <circle cx="30" cy="30" r={R} fill="none" strokeWidth="4" className="stroke-muted" />
            <circle
              cx="30"
              cy="30"
              r={R}
              fill="none"
              stroke={ringColor}
              strokeWidth="4"
              strokeLinecap="round"
              strokeDasharray={CIRC}
              strokeDashoffset={CIRC * (1 - ringPct / 100)}
            />
          </svg>
          {uploading.length > 0 ? (
            <span className="text-xs font-semibold tabular-nums">{totalPct}%</span>
          ) : failed.length > 0 ? (
            <AlertTriangle className="size-5 text-destructive" />
          ) : (
            <Check className="size-5 text-primary" />
          )}
          {failed.length > 0 && (
            <span className="absolute -top-1 -right-1 flex size-5 items-center justify-center rounded-full bg-destructive text-[11px] font-semibold text-white">
              {failed.length}
            </span>
          )}
        </button>
      </div>

      {/* Mobile expanded task list */}
      {mobileOpen && (
        <div className="fixed inset-x-4 bottom-36 z-50 flex flex-col gap-3 rounded-xl border bg-background/95 p-4 shadow-lg backdrop-blur md:hidden">
          <div className="flex items-center gap-2">
            <p className="flex-1 text-sm font-medium">上传任务</p>
            <Button variant="ghost" size="sm" onClick={() => setMobileOpen(false)}>
              <X className="size-4" />
              收起
            </Button>
          </div>
          {taskList}
        </div>
      )}
    </>
  );
}
