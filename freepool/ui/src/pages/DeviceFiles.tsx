// Per-device file browser (v0.10.0): the live files of one backend,
// flat list with virtual paths. Uploads here are pinned to this
// backend and relayed through FreePool (the browser cannot PUT
// directly to a disk backend); rename / move / delete work the same
// as in Files.
import {
  ArrowLeft,
  Download,
  File as FileIcon,
  MoreHorizontal,
  Move,
  Pencil,
  RefreshCw,
  Search,
  Trash2,
  Upload,
} from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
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
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Progress } from "@/components/ui/progress";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import {
  MAX_UPLOAD_BYTES,
  MULTIPART_THRESHOLD_BYTES,
  downloadUrl,
  fetchBackendFiles,
  fetchFolderTree,
  moveFile,
  renameFile,
  runMultipartUpload,
  softDeleteFile,
  uploadFileViaRelay,
} from "@/lib/api";
import type { BackendFileView, BackendInfo, TreeFolder } from "@/lib/types";
import { fmtSize, fmtTime } from "@/lib/utils";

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
  const [dragOver, setDragOver] = useState(false);
  const [uploading, setUploading] = useState<{ name: string; pct: number; status: string } | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);

  const [renameTarget, setRenameTarget] = useState<BackendFileView | null>(null);
  const [renameName, setRenameName] = useState("");
  const [moveTarget, setMoveTarget] = useState<BackendFileView | null>(null);
  const [tree, setTree] = useState<TreeFolder[]>([]);
  const [moveDest, setMoveDest] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<BackendFileView | null>(null);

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

  const doDownload = async (f: BackendFileView) => {
    try {
      const d = await downloadUrl(f.id);
      window.open(d.url, "_blank");
    } catch (e) {
      toast.error(`下载失败：${(e as Error).message}`);
    }
  };

  const doUpload = async (file: File) => {
    if (file.size > MAX_UPLOAD_BYTES) {
      toast.error("文件超过 5 GiB，网页暂不支持，请用 rclone 或 API 分片上传。");
      return;
    }
    if (file.size <= 0) {
      toast.error("空文件无法上传。");
      return;
    }
    setUploading({ name: file.name, pct: 0, status: "正在申请上传…" });
    try {
      // v0.11.0: files over 100 MiB go multipart (resumable after
      // a refresh), pinned to this backend; smaller files keep the
      // single-stream relay.
      if (file.size > MULTIPART_THRESHOLD_BYTES) {
        const r = await runMultipartUpload(file, {
          folderId: "",
          backend: backend.name,
          onProgress: (p) => {
            setUploading({
              name: file.name,
              pct: p.pct,
              status: `正在上传：${p.pct}%（${fmtSize(p.loaded)} / ${fmtSize(p.total)}）`,
            });
          },
        });
        setUploading({ name: file.name, pct: 100, status: `上传完成，已存到 ${r.backend}。` });
        toast.success("上传完成");
        void load();
        onFilesChanged?.();
        return;
      }
      // Relay upload: the browser cannot PUT directly to a disk
      // backend (plain-http Tailscale endpoint, cross-origin and
      // mixed content), so the bytes go through FreePool.
      const r = await uploadFileViaRelay(
        file,
        backend.name,
        (p) => {
          setUploading({
            name: file.name,
            pct: p.pct,
            status: `正在上传：${p.pct}%（${fmtSize(p.loaded)} / ${fmtSize(p.total)}）`,
          });
        },
      );
      setUploading({ name: file.name, pct: 100, status: `上传完成，已存到 ${r.backend}。` });
      toast.success("上传完成");
      void load();
      onFilesChanged?.();
    } catch (e) {
      toast.error((e as Error).message);
      setUploading(null);
    } finally {
      setTimeout(() => setUploading(null), 2500);
    }
  };

  const handleDrop = (e: React.DragEvent) => {
    e.preventDefault();
    setDragOver(false);
    if (readOnly) {
      toast.error("迁移进行中，当前为只读模式，写操作已暂停。");
      return;
    }
    const dropped = Array.from(e.dataTransfer.files || []);
    if (!dropped.length) return;
    void (async () => {
      for (const f of dropped) await doUpload(f);
    })();
  };

  const openMove = async (f: BackendFileView) => {
    setMoveTarget(f);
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
    if (!moveTarget) return;
    try {
      await moveFile(moveTarget.id, moveDest);
      toast.success("已移动");
      setMoveTarget(null);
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

  const q = search.trim().toLowerCase();
  const shown = useMemo(
    () => files.filter((f) => !q || f.name.toLowerCase().includes(q) || f.path.toLowerCase().includes(q)),
    [files, q],
  );

  return (
    <div className="flex flex-col gap-4">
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

      {/* Toolbar: upload + search */}
      <div className="flex flex-wrap items-center gap-2">
        <input
          ref={fileInputRef}
          type="file"
          className="hidden"
          onChange={(e) => {
            const f = e.target.files?.[0];
            e.target.value = "";
            if (f) void doUpload(f);
          }}
        />
        <RoButton readOnly={readOnly}>
          <Button disabled={readOnly} onClick={() => fileInputRef.current?.click()}>
            <Upload className="size-4" />
            上传到该设备
          </Button>
        </RoButton>
        <div className="relative min-w-44 flex-1 sm:max-w-xs">
          <Search className="absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
          <input
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="搜索该设备的文件名或路径…"
            className="border-input flex h-9 w-full rounded-md border bg-transparent pl-8 pr-3 text-sm shadow-xs outline-none placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-ring/50 focus-visible:ring-[3px]"
          />
        </div>
        <span className="text-xs text-muted-foreground">单文件最大 5 GiB；更大文件请用 rclone 或 API 分片上传。</span>
      </div>

      {/* Upload progress */}
      {uploading && (
        <Card className="gap-2 py-4">
          <CardContent className="flex flex-col gap-2 px-4">
            <p className="text-sm font-medium">{uploading.name}</p>
            <Progress value={uploading.pct} />
            <p className="text-xs text-muted-foreground">{uploading.status}</p>
          </CardContent>
        </Card>
      )}

      {/* Listing — drag files here to upload into this backend. */}
      <Card
        className="relative py-0"
        onDragOver={(e) => {
          e.preventDefault();
          if (!readOnly) setDragOver(true);
        }}
        onDragLeave={() => setDragOver(false)}
        onDrop={handleDrop}
      >
        {dragOver && (
          <div className="pointer-events-none absolute inset-0 z-10 flex flex-col items-center justify-center gap-2 rounded-xl border-2 border-dashed border-primary bg-primary/5">
            <Upload className="size-8 text-primary" />
            <p className="text-sm font-medium text-primary">松开以上传到 {backend.name}</p>
          </div>
        )}
        <CardContent className="px-0">
          {loading ? (
            <div className="flex flex-col gap-3 p-4">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          ) : shown.length === 0 ? (
            <div className="flex flex-col items-center gap-2 px-4 py-16 text-center">
              <span className="flex size-14 items-center justify-center rounded-2xl bg-primary/10">
                <FileIcon className="size-7 text-primary" />
              </span>
              <p className="font-medium tracking-tight">{q ? "没有匹配的文件" : "该设备上没有文件"}</p>
              <p className="text-sm text-muted-foreground">
                {q ? "换个关键词再试。" : "选择文件上传到该设备，也可以直接把文件拖进来。"}
              </p>
              {!q && (
                <RoButton readOnly={readOnly}>
                  <Button disabled={readOnly} onClick={() => fileInputRef.current?.click()} className="mt-2">
                    <Upload className="size-4" />
                    上传到该设备
                  </Button>
                </RoButton>
              )}
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>文件名</TableHead>
                  <TableHead>大小</TableHead>
                  <TableHead>创建时间</TableHead>
                  <TableHead className="w-12">
                    <span className="sr-only">操作</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {shown.map((f) => (
                  <TableRow key={f.id}>
                    <TableCell>
                      <span className="flex items-center gap-2">
                        <span className="flex size-7 shrink-0 items-center justify-center rounded-md bg-zinc-500/10 text-zinc-500 dark:text-zinc-400">
                          <FileIcon className="size-4" />
                        </span>
                        <span className="min-w-0">
                          <span className="block truncate font-medium">{f.name}</span>
                          <span className="block truncate text-xs text-muted-foreground" title={f.path}>
                            {f.path}
                          </span>
                        </span>
                      </span>
                    </TableCell>
                    <TableCell className="tabular-nums">{fmtSize(f.size)}</TableCell>
                    <TableCell>{fmtTime(f.created_at)}</TableCell>
                    <TableCell>
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <Button variant="ghost" size="icon" className="size-8">
                            <MoreHorizontal className="size-4" />
                            <span className="sr-only">操作</span>
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem onClick={() => void doDownload(f)}>
                            <Download className="size-4" />
                            下载
                          </DropdownMenuItem>
                          <DropdownMenuItem
                            disabled={readOnly}
                            onClick={() => {
                              setRenameTarget(f);
                              setRenameName(f.name);
                            }}
                          >
                            <Pencil className="size-4" />
                            重命名
                          </DropdownMenuItem>
                          <DropdownMenuItem disabled={readOnly} onClick={() => void openMove(f)}>
                            <Move className="size-4" />
                            移动
                          </DropdownMenuItem>
                          <DropdownMenuItem
                            variant="destructive"
                            disabled={readOnly}
                            onClick={() => setDeleteTarget(f)}
                          >
                            <Trash2 className="size-4" />
                            删除
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {/* Rename dialog */}
      <Dialog open={renameTarget !== null} onOpenChange={(o) => !o && setRenameTarget(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>重命名文件</DialogTitle>
            <DialogDescription>仅修改文件名。</DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-2">
            <Label htmlFor="rename-device-file-name">新名称</Label>
            <Input
              id="rename-device-file-name"
              value={renameName}
              autoFocus
              onChange={(e) => setRenameName(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void doRename();
              }}
            />
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setRenameTarget(null)}>
              取消
            </Button>
            <Button onClick={() => void doRename()}>保存</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Move dialog */}
      <Dialog open={moveTarget !== null} onOpenChange={(o) => !o && setMoveTarget(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>移动「{moveTarget?.name}」</DialogTitle>
            <DialogDescription>选择目标文件夹。</DialogDescription>
          </DialogHeader>
          <div className="flex max-h-72 flex-col gap-1 overflow-y-auto">
            <label className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm hover:bg-accent">
              <input
                type="radio"
                name="device-move-dest"
                checked={moveDest === ""}
                onChange={() => setMoveDest("")}
              />
              （根目录）
            </label>
            {tree.map((f) => (
              <label
                key={f.id}
                className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm hover:bg-accent"
              >
                <input
                  type="radio"
                  name="device-move-dest"
                  checked={moveDest === f.id}
                  onChange={() => setMoveDest(f.id)}
                />
                {f.path}
              </label>
            ))}
            {tree.length === 0 && (
              <p className="px-2 py-1.5 text-sm text-muted-foreground">没有可用的目标文件夹。</p>
            )}
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setMoveTarget(null)}>
              取消
            </Button>
            <Button onClick={() => void doMove()}>移动</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete confirm */}
      <AlertDialog open={deleteTarget !== null} onOpenChange={(o) => !o && setDeleteTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>删除「{deleteTarget?.name}」？</AlertDialogTitle>
            <AlertDialogDescription>只是放进回收站，7 天内可以恢复。</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              className="bg-destructive text-white hover:bg-destructive/90"
              onClick={() => void doDelete()}
            >
              删除
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
