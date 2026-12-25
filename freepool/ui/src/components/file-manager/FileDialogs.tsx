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

export function CreateFolderDialog({
  open,
  name,
  onNameChange,
  onCreate,
  onClose,
}: {
  open: boolean;
  name: string;
  onNameChange: (v: string) => void;
  onCreate: () => void;
  onClose: () => void;
}) {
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
              if (e.key === "Enter") onCreate();
            }}
            placeholder="例如：照片"
          />
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            取消
          </Button>
          <Button onClick={onCreate}>创建</Button>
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
          {options.map((f) => (
            <label
              key={f.id}
              className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm hover:bg-accent"
            >
              <input
                type="radio"
                name="fm-move-dest"
                checked={value === f.id}
                onChange={() => onValueChange(f.id)}
              />
              {f.path}
            </label>
          ))}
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
export function ConfirmDialog({
  open,
  title,
  description,
  confirmLabel,
  onConfirm,
  onClose,
}: {
  open: boolean;
  title: string;
  description: string;
  confirmLabel: string;
  onConfirm: () => void;
  onClose: () => void;
}) {
  return (
    <AlertDialog open={open} onOpenChange={(o) => !o && onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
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
