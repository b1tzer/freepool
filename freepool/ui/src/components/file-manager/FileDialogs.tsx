// One shared set of file dialogs. Pages hold the open-state and
// the submit handlers; the dialogs themselves are defined once,
// here — no per-page copies of rename / move / delete confirm.
import { Button } from "@/components/ui/button";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { TreeFolder } from "@/lib/types";
import { fmtSize, fmtTime } from "@/lib/utils";
import type { FileItem } from "./types";

export function validateFolderName(name: string, existingNames: string[]): string {
  const n = name.trim();
  if (!n) return "文件夹名称不能为空。";
  if (n === "." || n === "..") return "文件夹名称不能是 . 或 ..。";
  if (n.includes("/")) return "文件夹名称不能包含 /。";
  if (n.length > 255) return "文件夹名称不能超过 255 个字符。";
  if (existingNames.some((e) => e === n)) return "同目录下已有同名文件夹。";
  return "";
}

export function CreateFolderDialog({
  open,
  name,
  onNameChange,
  existingNames = [],
  onCreate,
  onClose,
}: {
  open: boolean;
  name: string;
  onNameChange: (v: string) => void;
  existingNames?: string[];
  onCreate: () => void;
  onClose: () => void;
}) {
  const error = validateFolderName(name, existingNames);
  // Only show the error once the user has typed something (or
  // tried to submit with an empty name) — a pristine empty input
  // is not an error state.
  const showError = name.length > 0 ? error : "";
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>新建文件夹</DialogTitle>
          <DialogDescription>在当前目录下创建一个文件夹。</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-2">
          <Label htmlFor="fm-new-folder-name">文件夹名称</Label>
          <Input
            id="fm-new-folder-name"
            value={name}
            autoFocus
            onChange={(e) => onNameChange(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !error) onCreate();
            }}
          />
          {showError && <p className="text-sm text-destructive">{showError}</p>}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            取消
          </Button>
          <Button onClick={onCreate} disabled={!!error}>
            创建
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function RenameDialog({
  open,
  title,
  description,
  name,
  onNameChange,
  onSave,
  onClose,
}: {
  open: boolean;
  title: string;
  description: string;
  name: string;
  onNameChange: (v: string) => void;
  onSave: () => void;
  onClose: () => void;
}) {
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-2">
          <Label htmlFor="fm-rename-name">新名称</Label>
          <Input
            id="fm-rename-name"
            value={name}
            autoFocus
            // Double-click rename opens with the name preselected.
            onFocus={(e) => e.target.select()}
            onChange={(e) => onNameChange(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") onSave();
            }}
          />
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            取消
          </Button>
          <Button onClick={onSave}>保存</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

export function MoveDialog({
  open,
  title,
  options,
  value,
  onValueChange,
  onMove,
  onClose,
}: {
  open: boolean;
  title: string;
  options: TreeFolder[];
  value: string;
  onValueChange: (v: string) => void;
  onMove: () => void;
  onClose: () => void;
}) {
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>选择目标文件夹。</DialogDescription>
        </DialogHeader>
        <div className="flex max-h-72 flex-col gap-1 overflow-y-auto">
          <label className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm hover:bg-accent">
            <input type="radio" name="fm-move-dest" checked={value === ""} onChange={() => onValueChange("")} />
            （根目录）
          </label>
          {options.map((f) => {
            // Tree indent by depth, capped so deep trees stay
            // readable; the list scrolls.
            const depth = Math.min(f.path.split("/").filter(Boolean).length - 1, 4);
            return (
              <label
                key={f.id}
                className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm hover:bg-accent"
                style={{ paddingLeft: `${8 + depth * 16}px` }}
              >
                <input
                  type="radio"
                  name="fm-move-dest"
                  checked={value === f.id}
                  onChange={() => onValueChange(f.id)}
                />
                <span className="truncate" title={f.path}>
                  {f.name}
                </span>
              </label>
            );
          })}
          {options.length === 0 && (
            <p className="px-2 py-1.5 text-sm text-muted-foreground">没有可用的目标文件夹。</p>
          )}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            取消
          </Button>
          <Button onClick={onMove}>移动</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

// Destructive confirm (delete file/folder, purge, purge-all,
// discard upload) — same dialog, different copy.
// formatConflictItem renders one conflicting file for the
// overwrite confirmation dialogs (v0.14.6): the path plus the
// existing file's size, so the user can tell what would be
// replaced. Shared by the upload and restore dialogs so both
// lists read the same way.
export function formatConflictItem(path: string, size?: number): string {
  return size === undefined ? path : `${path}（${fmtSize(size)}）`;
}

export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel,
  onConfirm,
  onClose,
  items,
}: {
  open: boolean;
  title: string;
  description: string;
  confirmLabel: string;
  onConfirm: () => void;
  onClose: () => void;
  // Optional list rendered under the description, e.g. the files
  // an overwrite confirmation covers (v0.14.6).
  items?: string[];
}) {
  return (
    <AlertDialog open={open} onOpenChange={(o) => !o && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        {items && items.length > 0 ? (
          <ul className="max-h-48 list-disc overflow-y-auto pl-5 text-sm text-muted-foreground">
            {items.map((item) => (
              <li key={item}>{item}</li>
            ))}
          </ul>
        ) : null}
        <AlertDialogFooter>
          <AlertDialogCancel>取消</AlertDialogCancel>
          <AlertDialogAction
            className="bg-destructive text-white hover:bg-destructive/90"
            onClick={onConfirm}
          >
            {confirmLabel}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

// v0.5: deleting a folder trashes its files; the notice reports
// how many went to trash.
export function FolderDeletedDialog({
  open,
  name,
  trashed,
  onClose,
}: {
  open: boolean;
  name: string;
  trashed: number;
  onClose: () => void;
}) {
  return (
    <AlertDialog open={open} onOpenChange={(o) => !o && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>已删除文件夹</AlertDialogTitle>
          <AlertDialogDescription>
            「{name}」已删除，{trashed} 个文件进了回收站。
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogAction onClick={onClose}>知道了</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

// File details (read-only): the list shows only the last upload
// time, so both times live here — first upload (created_at) and
// last upload (updated_at). There was no file detail surface
// before this dialog; it is opened from the file menu's 详情 item.
export function FileDetailsDialog({
  open,
  item,
  onClose,
}: {
  open: boolean;
  item: FileItem | null;
  onClose: () => void;
}) {
  if (!item) return null;
  const firstUpload = item.createdAt;
  const lastUpload = item.updatedAt || item.createdAt;
  return (
    <Dialog open={open} onOpenChange={(o) => !o && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>文件详情</DialogTitle>
          <DialogDescription className="truncate">{item.name}</DialogDescription>
        </DialogHeader>
        <dl className="flex flex-col gap-2 text-sm">
          <div className="flex items-baseline justify-between gap-4">
            <dt className="text-muted-foreground">大小</dt>
            <dd className="tabular-nums">{fmtSize(item.size)}</dd>
          </div>
          <div className="flex items-baseline justify-between gap-4">
            <dt className="text-muted-foreground">后端</dt>
            <dd>{item.backend || "—"}</dd>
          </div>
          <div className="flex items-baseline justify-between gap-4">
            <dt className="text-muted-foreground">首次上传</dt>
            <dd className="tabular-nums">{firstUpload ? fmtTime(firstUpload) : "—"}</dd>
          </div>
          <div className="flex items-baseline justify-between gap-4">
            <dt className="text-muted-foreground">上次上传</dt>
            <dd className="tabular-nums">{lastUpload ? fmtTime(lastUpload) : "—"}</dd>
          </div>
        </dl>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            关闭
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
