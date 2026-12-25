import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import type { UploadTaskRow } from "@/lib/api";
import { fmtSize, fmtTime } from "@/lib/utils";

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

// One unified upload task list: active and queued tasks on top,
// then failed and completed history below. Records live in
// localStorage in this browser only — a refresh drops the File
// objects, so interrupted tasks need the file re-selected.
export function UploadTaskList({
  rows,
  readOnly,
  onResume,
  onRetry,
  onDiscard,
  onCancel,
}: {
  rows: UploadTaskRow[];
  readOnly?: boolean;
  onResume: (row: UploadTaskRow) => void;
  onRetry: (row: UploadTaskRow) => void;
  onDiscard: (row: UploadTaskRow) => void;
  onCancel: (row: UploadTaskRow) => void;
}) {
  if (rows.length === 0) return null;
  return (
    <Card className="gap-2 py-4">
      <CardContent className="flex flex-col gap-3 px-4">
        <div>
          <p className="text-sm font-medium">上传任务</p>
          <p className="text-xs text-muted-foreground">任务记录仅保存在本浏览器。</p>
        </div>
        {rows.map((row) => {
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
            <div key={row.key} className="flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2">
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
        })}
      </CardContent>
    </Card>
  );
}
