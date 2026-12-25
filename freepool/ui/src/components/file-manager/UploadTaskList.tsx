// One unified upload task list: active and queued tasks on top,
// then failed and completed history below. Records live in
// localStorage in this browser only — a refresh drops the File
// objects, so interrupted tasks need the file re-selected.
import { Card, CardContent } from "@/components/ui/card";
import type { UploadTaskRow } from "@/lib/api";
import { UploadTaskRow as TaskRow } from "./UploadTaskRow";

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
      </CardContent>
    </Card>
  );
}
