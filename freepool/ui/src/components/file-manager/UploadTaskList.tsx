// The unified upload task list, restyled into a floating ball
// (v0.14.11): one 60px ball on desktop and mobile with a progress
// ring, expanding upward into the per-task panel. The desktop
// rectangular floating panel is gone; the ball is the only entry
// point on both platforms.
//
// The queue itself is unchanged (3 at a time, same localStorage
// key freepool-upload-tasks): this component subscribes to the
// module-scope store in lib/api.ts and owns the resume/retry file
// pickers, so any page can mount it once.
//
// Row exit: discarding a row (移除 / 放弃) animates it out first
// (fade + slide + height collapse, 260ms) and only then removes
// the task from the store, so the rows below slide up smoothly.
// Cancelling (取消) does NOT remove the row — it aborts the
// upload and the task becomes failed, staying in the list for
// retry/resume — so no exit animation applies to it.
import { AlertTriangle, ChevronDown, Clock } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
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

// Ring geometry from the design draft: r=26.5, circumference 166.5.
const RING_R = 26.5;
const RING_CIRC = 2 * Math.PI * RING_R;
// Row exit: 260ms animation + 15ms buffer (30ms reduced motion).
const EXIT_DELAY_MS = 275;
const EXIT_DELAY_REDUCED_MS = 30;
// Panel close: 200ms animation, hidden after a 230ms timer.
const PANEL_CLOSE_MS = 230;
// Ball fade-out when the last task leaves, unmounted after 240ms.
const ORB_FADE_MS = 240;

type OrbState = "uploading" | "mixed" | "queued" | "completed" | "failed";

export function UploadTaskList({ readOnly }: { readOnly?: boolean }) {
  const [taskSnap, setTaskSnap] = useState<UploadTaskSnapshot>(() => getUploadTasks());
  const [pending, setPending] = useState<PendingUpload[]>([]);
  const [mpStates, setMpStates] = useState<MultipartState[]>([]);
  const [panelVisible, setPanelVisible] = useState(false);
  const [panelClosing, setPanelClosing] = useState(false);
  const [leavingKeys, setLeavingKeys] = useState<ReadonlySet<string>>(new Set());
  const [renderOrb, setRenderOrb] = useState(taskSnap.tasks.length > 0);
  const [orbFading, setOrbFading] = useState(false);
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
  const panelRef = useRef<HTMLDivElement>(null);
  const ballRef = useRef<HTMLButtonElement>(null);
  const exitTimersRef = useRef<Map<string, number>>(new Map());
  const panelCloseTimerRef = useRef<number | null>(null);
  const orbFadeTimerRef = useRef<number | null>(null);
  const reducedMotionRef = useRef(
    typeof window !== "undefined" && window.matchMedia("(prefers-reduced-motion: reduce)").matches,
  );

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

  // Clear all timers on unmount.
  useEffect(() => {
    const exitTimers = exitTimersRef.current;
    return () => {
      exitTimers.forEach((t) => window.clearTimeout(t));
      exitTimers.clear();
      if (panelCloseTimerRef.current !== null) window.clearTimeout(panelCloseTimerRef.current);
      if (orbFadeTimerRef.current !== null) window.clearTimeout(orbFadeTimerRef.current);
    };
  }, []);

  // Rows to render: the live rows, or — while the ball fades out
  // after the last row leaves — the last non-empty snapshot, so
  // the summary and ball never flash an empty state.
  const lastRowsRef = useRef<UploadTaskRow[]>([]);
  useEffect(() => {
    if (rows.length > 0) lastRowsRef.current = rows;
  }, [rows]);
  const displayRows = rows.length > 0 ? rows : lastRowsRef.current;

  const active = displayRows.filter((r) => r.status === "uploading" || r.status === "queued");
  const failed = displayRows.filter((r) => r.status === "failed");
  const uploading = displayRows.filter((r) => r.status === "uploading");
  const queued = displayRows.filter((r) => r.status === "queued");
  const completed = displayRows.filter((r) => r.status === "completed");

  // Size-weighted total progress over the uploading rows (the old
  // code averaged per-task percentages).
  const totalLoaded = uploading.reduce((s, r) => s + r.loaded, 0);
  const totalSize = uploading.reduce((s, r) => s + r.size, 0);
  const totalPct =
    totalSize > 0
      ? Math.min(100, Math.round((totalLoaded / totalSize) * 100))
      : active.length > 0
        ? 0
        : 100;

  // Ball state precedence: all completed -> completed; any
  // uploading -> uploading (mixed when something also failed);
  // any failed -> failed; otherwise queued.
  const orbState: OrbState =
    displayRows.length > 0 && completed.length === displayRows.length
      ? "completed"
      : uploading.length > 0
        ? failed.length > 0
          ? "mixed"
          : "uploading"
        : failed.length > 0
          ? "failed"
          : "queued";

  const summary =
    uploading.length > 0
      ? `正在上传 ${uploading.length} / ${active.length} · 总进度 ${totalPct}%${
          failed.length > 0 ? ` · ${failed.length} 个失败` : ""
        }`
      : failed.length > 0
        ? `${failed.length} 个失败`
        : queued.length > 0
          ? `等待上传 ${queued.length} 个`
          : `全部完成 ${completed.length} / ${displayRows.length}`;

  const ringPct = orbState === "uploading" || orbState === "mixed" ? totalPct : 100;
  const ringStrokeClass =
    orbState === "completed" ? "stroke-success" : orbState === "failed" ? "stroke-destructive" : "stroke-primary";

  // Ball mount/fade: when the last task leaves, fade the ball out
  // and close the panel with its collapse motion, then unmount.
  const hasRows = rows.length > 0;
  useEffect(() => {
    if (hasRows) {
      if (orbFadeTimerRef.current !== null) {
        window.clearTimeout(orbFadeTimerRef.current);
        orbFadeTimerRef.current = null;
      }
      setRenderOrb(true);
      setOrbFading(false);
      setPanelClosing(false);
      return;
    }
    if (!renderOrb) return;
    setOrbFading(true);
    setPanelClosing(true);
    orbFadeTimerRef.current = window.setTimeout(() => {
      setRenderOrb(false);
      setOrbFading(false);
      setPanelVisible(false);
      setPanelClosing(false);
      orbFadeTimerRef.current = null;
    }, ORB_FADE_MS);
    return () => {
      if (orbFadeTimerRef.current !== null) {
        window.clearTimeout(orbFadeTimerRef.current);
        orbFadeTimerRef.current = null;
      }
    };
  }, [hasRows, renderOrb]);

  const openPanel = useCallback(() => {
    if (panelCloseTimerRef.current !== null) {
      window.clearTimeout(panelCloseTimerRef.current);
      panelCloseTimerRef.current = null;
    }
    setPanelVisible(true);
    setPanelClosing(false);
  }, []);

  const closePanel = useCallback(() => {
    if (!panelVisible || panelClosing) return;
    setPanelClosing(true);
    panelCloseTimerRef.current = window.setTimeout(() => {
      setPanelVisible(false);
      setPanelClosing(false);
      panelCloseTimerRef.current = null;
    }, PANEL_CLOSE_MS);
  }, [panelVisible, panelClosing]);

  // Escape closes the panel.
  useEffect(() => {
    if (!panelVisible || panelClosing) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") closePanel();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [panelVisible, panelClosing, closePanel]);

  // Clicking outside the panel and the ball closes the panel.
  useEffect(() => {
    if (!panelVisible || panelClosing) return;
    const onDown = (e: MouseEvent | TouchEvent) => {
      const t = e.target as Node;
      if (panelRef.current?.contains(t)) return;
      if (ballRef.current?.contains(t)) return;
      closePanel();
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("touchstart", onDown);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("touchstart", onDown);
    };
  }, [panelVisible, panelClosing, closePanel]);

  const doDiscard = useCallback(
    async (row: UploadTaskRow) => {
      try {
        await discardUploadTaskRow(row);
        void loadPending();
      } catch {
        // The row is already gone — the list refreshes anyway.
      }
    },
    [loadPending],
  );

  // Discard with a row-exit animation: mark the row as leaving
  // (the row component collapses it), and only remove the task
  // from the store once the animation has finished, so the rows
  // below slide up smoothly. The leaving key is cleaned up by the
  // displayRows effect below — a row kept in displayRows from the
  // last non-empty snapshot (the fade-out after the last row
  // leaves) keeps its key so it stays collapsed instead of
  // reappearing in the closing panel.
  const requestDiscard = useCallback(
    (row: UploadTaskRow) => {
      if (leavingKeys.has(row.key)) return;
      setLeavingKeys((prev) => new Set(prev).add(row.key));
      const delay = reducedMotionRef.current ? EXIT_DELAY_REDUCED_MS : EXIT_DELAY_MS;
      const timer = window.setTimeout(() => {
        exitTimersRef.current.delete(row.key);
        void doDiscard(row);
      }, delay);
      exitTimersRef.current.set(row.key, timer);
    },
    [leavingKeys, doDiscard],
  );

  // Drop leaving keys for rows that are no longer displayed.
  useEffect(() => {
    setLeavingKeys((prev) => {
      if (prev.size === 0) return prev;
      const displayed = new Set(displayRows.map((r) => r.key));
      let changed = false;
      const next = new Set<string>();
      prev.forEach((k) => {
        if (displayed.has(k)) next.add(k);
        else changed = true;
      });
      return changed ? next : prev;
    });
  }, [displayRows]);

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

  if (!renderOrb) return null;

  const panelOpen = panelVisible && !panelClosing;

  const centre =
    orbState === "uploading" || orbState === "mixed" ? (
      <span className="text-[15px] font-semibold tabular-nums leading-none">
        {totalPct}
        <span className="text-[10px] font-semibold">%</span>
      </span>
    ) : orbState === "queued" ? (
      <Clock className="size-[23px] text-warning" />
    ) : orbState === "completed" ? (
      <svg className="size-[23px]" viewBox="0 0 24 24" fill="none" aria-hidden>
        <path
          d="M5 12.5l4.5 4.5L19 7"
          pathLength={23}
          className="orb-check-path stroke-success"
          strokeWidth={2.5}
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      </svg>
    ) : (
      <AlertTriangle className="size-[23px] text-destructive" />
    );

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

      {/* Task panel, expanding upward from the ball. */}
      {panelVisible && (
        <div
          ref={panelRef}
          role="dialog"
          aria-label="上传任务"
          style={{ width: "min(360px, calc(100vw - 24px))" }}
          className={`fixed right-3 bottom-[152px] z-50 flex flex-col rounded-2xl border bg-popover/94 shadow-[0_24px_56px_rgb(15_23_42/0.18),0_6px_18px_rgb(15_23_42/0.10)] backdrop-blur-[18px] backdrop-saturate-150 md:right-6 md:bottom-24 ${
            panelClosing ? "orb-panel-close" : "orb-panel-open"
          }`}
        >
          <div className="flex items-start gap-2 px-4 pt-[14px] pb-3">
            <div className="min-w-0 flex-1">
              <p className="text-sm font-semibold">上传任务</p>
              <p className="mt-0.5 text-xs text-muted-foreground">{summary}</p>
            </div>
            <Button
              variant="ghost"
              size="icon"
              className="size-8 shrink-0"
              onClick={closePanel}
              title="收起"
              aria-label="收起上传任务"
            >
              <ChevronDown className="size-4" />
            </Button>
          </div>
          <div className="overflow-y-auto overscroll-contain" style={{ maxHeight: "min(46vh, 348px)" }}>
            {displayRows.map((row) => (
              <TaskRow
                key={row.key}
                row={row}
                readOnly={readOnly}
                leaving={leavingKeys.has(row.key)}
                onResume={onResume}
                onRetry={onRetry}
                onDiscard={requestDiscard}
                onCancel={onCancel}
              />
            ))}
          </div>
          <p className="px-4 pt-[9px] pb-[11px] text-xs text-muted-foreground">任务记录仅保存在本浏览器。</p>
        </div>
      )}

      {/* Floating ball: the default state on desktop and mobile. */}
      <button
        ref={ballRef}
        type="button"
        aria-label="上传任务"
        aria-expanded={panelOpen}
        onClick={() => {
          if (panelOpen) closePanel();
          else openPanel();
        }}
        className={`orb-in fixed right-4 bottom-20 z-50 flex size-[60px] items-center justify-center rounded-full border bg-popover/86 shadow-[0_16px_36px_rgb(15_23_42/0.16),0_4px_12px_rgb(15_23_42/0.10),inset_0_1px_0_rgb(255_255_255/0.65)] backdrop-blur-[14px] backdrop-saturate-150 transition-transform duration-100 hover:-translate-y-[1.5px] active:scale-[0.96] md:right-6 md:bottom-6 ${
          orbFading ? "orb-fading" : ""
        }`}
      >
        {/* Breathing halo while uploading. */}
        {(orbState === "uploading" || orbState === "mixed") && (
          <span aria-hidden className="orb-pulse pointer-events-none absolute inset-0 rounded-full" />
        )}
        {/* Progress ring. */}
        <svg
          className="absolute top-1/2 left-1/2 size-16 -translate-x-1/2 -translate-y-1/2 -rotate-90"
          viewBox="0 0 64 64"
          aria-hidden
        >
          <circle cx="32" cy="32" r={RING_R} fill="none" strokeWidth="4" className="stroke-muted" />
          <circle
            cx="32"
            cy="32"
            r={RING_R}
            fill="none"
            strokeWidth="4"
            strokeLinecap="round"
            className={`orb-ring-progress ${ringStrokeClass}`}
            strokeDasharray={RING_CIRC}
            strokeDashoffset={RING_CIRC * (1 - ringPct / 100)}
            opacity={orbState === "queued" ? 0 : 1}
          />
          {orbState === "queued" && (
            <g className="orb-arc-spin">
              <circle
                cx="32"
                cy="32"
                r={RING_R}
                fill="none"
                strokeWidth="4"
                strokeLinecap="round"
                className="stroke-warning"
                strokeDasharray="30 136.5"
              />
            </g>
          )}
        </svg>
        {/* Centre: % / clock / check / warning, crossfading per state. */}
        <span key={orbState} className="orb-centre-swap relative flex items-center justify-center">
          {centre}
        </span>
        {/* Failure badge. */}
        <span
          key={failed.length}
          className={`absolute -top-[3px] -right-[3px] flex h-5 min-w-5 items-center justify-center rounded-full border-2 border-background bg-destructive px-[5px] text-[11px] font-semibold text-white transition duration-200 ease-out ${
            failed.length > 0 ? "orb-badge-pop" : "scale-0 opacity-0"
          }`}
        >
          {failed.length > 0 ? failed.length : ""}
        </span>
      </button>
    </>
  );
}
