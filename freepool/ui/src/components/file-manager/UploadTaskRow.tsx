// One row of the unified upload task list (v0.12.0), restyled in
// v0.13.0 into the same row language as file rows: a tinted
// file-type badge, the same type scale, the same bordered row.
import { Button } from "@/components/ui/button";
import { Progress } from "@/components/ui/progress";
import type { UploadTaskRow } from "@/lib/api";
import { fmtSize, fmtTime } from "@/lib/utils";
import { FileTypeIcon } from "./FileIcon";

function statusText(row: UploadTaskRow): string {
  switch (row.status) {
    case "uploading":
      return `上传中 ${row.pct}%（${fmtSize(row.loaded)} / ${fmtSize(row.size)}）`;
    case "queued":
      return "等待中";
    case "completed":
      return row.dedup ? "已完成 · 文件已存在" : "已完成";
    case "failed":
      return row.error ? `失败：${row.error}` : "失败";
  }
}

export function UploadTaskRow({
  row,
  readOnly,
  onResume,
  onRetry,
  onDiscard,
  onCancel,
}: {
  row: UploadTaskRow;
  readOnly?: boolean;
  onResume: (row: UploadTaskRow) => void;
  onRetry: (row: UploadTaskRow) => void;
  onDiscard: (row: UploadTaskRow) => void;
  onCancel: (row: UploadTaskRow) => void;
}) {
  const partText =
    row.kind === "multipart" && row.totalParts !== undefined && row.doneParts !== undefined
      ? ` · 已上传 ${row.doneParts} / ${row.totalParts} 部分`
      : "";
  const timeText =
    row.status === "completed" || row.status === "failed"
      ? row.finishedAt
        ? ` · 开始 ${fmtTime(row.startedAt)} · 完成 ${fmtTime(row.finishedAt)}`
        : ` · 开始 ${fmtTime(row.startedAt)}`
      : row.expiresAt
        ? ` · 开始 ${fmtTime(row.startedAt)} · 有效期至 ${fmtTime(row.expiresAt)}`
        : ` · 开始 ${fmtTime(row.startedAt)}`;
  return (
    <div className="flex flex-wrap items-center gap-2 rounded-xl border px-3 py-2">
      <FileTypeIcon name={row.name} size="md" />
      <div className="min-w-0 flex-1">
        <p className="truncate text-sm font-medium">{row.name}</p>
        <p className="text-xs text-muted-foreground">
          {fmtSize(row.size)} · {row.backend || "自动选择"} · {statusText(row)}
          {partText}
          {timeText}
        </p>
        {row.note && <p className="text-xs text-muted-foreground">{row.note}</p>}
        {row.status === "uploading" && <Progress value={row.pct} className="mt-2" />}
      </div>
      {row.canCancel && (
        <Button size="sm" variant="outline" disabled={readOnly} onClick={() => onCancel(row)}>
          取消
        </Button>
      )}
      {row.canResume && (
        <Button size="sm" disabled={readOnly} onClick={() => onResume(row)}>
          继续上传
        </Button>
      )}
      {row.canRetry && (
        <Button size="sm" disabled={readOnly} onClick={() => onRetry(row)}>
          重新上传
        </Button>
      )}
      {row.canDiscard && (
        <Button size="sm" variant="outline" disabled={readOnly} onClick={() => onDiscard(row)}>
          {row.status === "queued" || row.serverOnly ? "放弃" : "移除"}
        </Button>
      )}
    </div>
  );
}
