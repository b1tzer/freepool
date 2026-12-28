// One row of the unified upload task list, restyled into the
// floating-ball design's three-layer row: filename + status badge,
// progress bar, and a small meta line. The start/finish/expiry
// times are no longer shown (the old single meta line crammed
// size, backend, status, parts and times into one line). The meta
// line wraps to two lines so a long error or part count is never
// truncated. Row exit is a two-phase collapse driven by the
// `leaving` prop: the parent freezes the measured height, then
// sets it to 0, and only then removes the row from the store.
import { useLayoutEffect, useRef } from "react";

import { Button } from "@/components/ui/button";
import type { UploadTaskRow } from "@/lib/api";
import { fmtSize } from "@/lib/utils";
import { FileTypeIcon } from "./FileIcon";

type RowStatus = UploadTaskRow["status"];

function badgeFor(row: UploadTaskRow): { text: string; className: string; dotClassName: string } {
  switch (row.status) {
    case "uploading":
      return {
        text: `上传中 · ${row.pct}%`,
        className: "bg-primary/10 text-primary",
        dotClassName: "bg-primary orb-dot-pulse",
      };
    case "queued":
      return {
        text: "等待中",
        className: "bg-muted text-muted-foreground",
        dotClassName: "bg-muted-foreground",
      };
    case "completed":
      return {
        text: "已完成",
        className: "bg-success/10 text-success",
        dotClassName: "bg-success",
      };
    case "failed":
      return {
        text: "失败",
        className: "bg-destructive/10 text-destructive",
        dotClassName: "bg-destructive",
      };
  }
}

function progressFillClass(status: RowStatus): string {
  switch (status) {
    case "uploading":
      return "bg-primary";
    case "completed":
      return "bg-success";
    case "failed":
      return "bg-destructive";
    case "queued":
      return "bg-transparent";
  }
}

function metaFor(row: UploadTaskRow): { text: string; isError: boolean } {
  const backend = row.backend || "自动选择";
  const parts =
    row.kind === "multipart" && row.totalParts !== undefined && row.doneParts !== undefined
      ? ` · 已上传 ${row.doneParts} / ${row.totalParts} 部分`
      : "";
  switch (row.status) {
    case "uploading":
      return { text: `已上传 ${fmtSize(row.loaded)} / ${fmtSize(row.size)} · ${backend}${parts}`, isError: false };
    case "queued":
      return { text: `${fmtSize(row.size)} · ${backend}`, isError: false };
    case "completed":
      return { text: `${fmtSize(row.size)} · ${backend} · 已完成`, isError: false };
    case "failed":
      if (row.error) return { text: `${row.error}${parts}`, isError: true };
      return { text: `${fmtSize(row.size)} · ${backend}${parts}`, isError: false };
  }
}

export function UploadTaskRow({
  row,
  readOnly,
  leaving,
  onResume,
  onRetry,
  onDiscard,
  onCancel,
}: {
  row: UploadTaskRow;
  readOnly?: boolean;
  // True while the row is animating out (discard). The parent
  // removes the row from the store only after the animation ends.
  leaving?: boolean;
  onResume: (row: UploadTaskRow) => void;
  onRetry: (row: UploadTaskRow) => void;
  onDiscard: (row: UploadTaskRow) => void;
  onCancel: (row: UploadTaskRow) => void;
}) {
  const rootRef = useRef<HTMLDivElement>(null);
  const badge = badgeFor(row);
  const meta = metaFor(row);
  const fillClass = progressFillClass(row.status);

  // Row exit: freeze the measured height, then collapse it to 0.
  // useLayoutEffect runs before paint, so the measured height is
  // the full height (the leaving class's padding/border collapse
  // has not painted yet). The leaving class handles the fade,
  // slide and padding/border collapse.
  useLayoutEffect(() => {
    if (!leaving) return;
    const el = rootRef.current;
    if (!el) return;
    el.style.height = `${el.offsetHeight}px`;
    // Force a reflow so the frozen height registers before we
    // collapse it.
    void el.offsetHeight;
    const raf = requestAnimationFrame(() => {
      el.style.height = "0px";
    });
    return () => cancelAnimationFrame(raf);
  }, [leaving]);

  return (
    <div
      ref={rootRef}
      className={`border-b border-border/60 px-4 pt-3 pb-[13px] last:border-b-0 ${
        leaving ? "upload-task-row-leaving" : "orb-row-enter"
      }`}
    >
      {/* Layer 1: icon + filename + dedup tag + status badge. */}
      <div className="flex items-center gap-2">
        <FileTypeIcon name={row.name} size="sm" />
        <p className="min-w-0 flex-1 truncate text-sm font-medium" title={row.name}>
          {row.name}
        </p>
        {row.dedup && (
          <span className="shrink-0 rounded-full bg-muted px-1.5 py-0.5 text-[11px] font-medium text-muted-foreground">
            已去重
          </span>
        )}
        <span
          className={`flex shrink-0 items-center gap-1 rounded-full px-2 py-1 text-[11px] font-medium ${badge.className}`}
        >
          <span className={`size-[5px] shrink-0 rounded-full ${badge.dotClassName}`} />
          {badge.text}
        </span>
      </div>

      {/* Layer 2: progress bar (empty track while queued). */}
      <div className="mt-[10px] mb-2 h-1.5 overflow-hidden rounded-full bg-muted">
        <div
          className={`orb-row-progress-fill h-full rounded-full ${fillClass}`}
          style={{ width: `${row.pct}%` }}
        />
      </div>

      {/* Layer 3: meta + actions. The meta wraps to two lines so a
          long error or part count is never cut off. */}
      <div className="flex items-start gap-2">
        <p
          className={`min-w-0 flex-1 text-xs leading-relaxed ${
            meta.isError ? "text-destructive" : "text-muted-foreground"
          } line-clamp-2`}
        >
          {meta.text}
        </p>
        <span className="flex shrink-0 items-center gap-1.5">
          {row.canCancel && (
            <Button
              variant="outline"
              disabled={readOnly}
              onClick={() => onCancel(row)}
              className="h-7 px-2.5 text-xs font-medium"
            >
              取消
            </Button>
          )}
          {row.canResume && (
            <Button disabled={readOnly} onClick={() => onResume(row)} className="h-7 px-2.5 text-xs font-medium">
              继续上传
            </Button>
          )}
          {row.canRetry && (
            <Button disabled={readOnly} onClick={() => onRetry(row)} className="h-7 px-2.5 text-xs font-medium">
              重新上传
            </Button>
          )}
          {row.canDiscard && (
            <Button
              variant="outline"
              disabled={readOnly}
              onClick={() => onDiscard(row)}
              className="h-7 px-2.5 text-xs font-medium"
            >
              {row.status === "queued" || row.serverOnly ? "放弃" : "移除"}
            </Button>
          )}
        </span>
      </div>

      {/* Server-only multipart rows with no local progress carry a
          note explaining they can only be discarded. */}
      {row.note && <p className="mt-1.5 text-xs text-muted-foreground">{row.note}</p>}
    </div>
  );
}
