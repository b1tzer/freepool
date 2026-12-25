import {
  Archive,
  ArrowDownWideNarrow,
  Download,
  File as FileIcon,
  FileCode2,
  FileText,
  Film,
  Folder as FolderIcon,
  FolderPlus,
  Image as ImageIcon,
  LayoutGrid,
  List,
  MoreHorizontal,
  Move,
  Music,
  Pencil,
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
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb";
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
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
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
  MULTIPART_PART_SIZE,
  MULTIPART_THRESHOLD_BYTES,
  abortMultipart,
  createFolder,
  deleteFolder,
  discardUpload,
  downloadUrl,
  fetchFolder,
  fetchFolderTree,
  fetchPendingUploads,
  loadMultipartStates,
  moveFile,
  moveFolder,
  removeMultipartState,
  renameFolder,
  runMultipartUpload,
  softDeleteFile,
  uploadFile,
} from "@/lib/api";
import type {
  MultipartState,
  PendingUpload,
} from "@/lib/api";
import type { FileRow, FolderEntry, FolderView, TreeFolder } from "@/lib/types";
import { fmtSize, fmtTime } from "@/lib/utils";

type SortKey = "name" | "size" | "time";

// File-type icon + tint (v0.9.0 grid view). Colours are semantic by
// type, not by backend: images violet, video rose, audio amber,
// documents blue, archives orange, code emerald, everything else zinc.
function fileType(name: string, contentType: string): { icon: typeof FileIcon; cls: string } {
  const ext = name.split(".").pop()?.toLowerCase() || "";
  const ct = contentType || "";
  if (
    ["jpg", "jpeg", "png", "gif", "webp", "svg", "heic", "avif", "bmp"].includes(ext) ||
    ct.startsWith("image/")
  )
    return { icon: ImageIcon, cls: "bg-violet-500/10 text-violet-600 dark:text-violet-400" };
  if (["mp4", "mov", "mkv", "webm", "avi"].includes(ext) || ct.startsWith("video/"))
    return { icon: Film, cls: "bg-rose-500/10 text-rose-600 dark:text-rose-400" };
  if (["mp3", "wav", "flac", "aac", "ogg"].includes(ext) || ct.startsWith("audio/"))
    return { icon: Music, cls: "bg-amber-500/10 text-amber-600 dark:text-amber-400" };
  if (["pdf", "doc", "docx", "txt", "md", "xls", "xlsx", "ppt", "pptx"].includes(ext))
    return { icon: FileText, cls: "bg-blue-500/10 text-blue-600 dark:text-blue-400" };
  if (["zip", "rar", "7z", "tar", "gz", "xz"].includes(ext))
    return { icon: Archive, cls: "bg-orange-500/10 text-orange-600 dark:text-orange-400" };
  if (["js", "ts", "jsx", "tsx", "py", "go", "rs", "json", "html", "css", "sh", "java", "c", "cpp"].includes(ext))
    return { icon: FileCode2, cls: "bg-emerald-500/10 text-emerald-600 dark:text-emerald-400" };
  return { icon: FileIcon, cls: "bg-zinc-500/10 text-zinc-500 dark:text-zinc-400" };
}

interface MoveTarget {
  kind: "file" | "folder";
  id: string;
  name: string;
  path?: string; // folder path, for excluding self + descendants
}

export function FilesPage({
  refreshTick,
  onLoaded,
  readOnly,
  uploadOpenRequest,
  onUploadOpenConsumed,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
  // v0.9.0: set by the ⌘K palette's 上传文件 action — open the file
  // picker once, then consume (same pattern as v0.8.1 add-device).
  uploadOpenRequest?: boolean;
  onUploadOpenConsumed?: () => void;
}) {
  const [folderId, setFolderId] = useState("");
  const [view, setView] = useState<FolderView | null>(null);
  const [loading, setLoading] = useState(true);
  const [search, setSearch] = useState("");
  const [sortKey, setSortKey] = useState<SortKey>("name");
  const [sortDesc, setSortDesc] = useState(false);
  const [viewMode, setViewMode] = useState<"list" | "grid">(() => {
    try {
      return localStorage.getItem("freepool-files-view") === "grid" ? "grid" : "list";
    } catch {
      return "list";
    }
  });
  const [dragOver, setDragOver] = useState(false);

  const [createOpen, setCreateOpen] = useState(false);
  const [createName, setCreateName] = useState("");
  const [renameTarget, setRenameTarget] = useState<{ id: string; name: string } | null>(null);
  const [renameName, setRenameName] = useState("");
  const [moveTarget, setMoveTarget] = useState<MoveTarget | null>(null);
  const [tree, setTree] = useState<TreeFolder[]>([]);
  const [moveDest, setMoveDest] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<
    { kind: "file" | "folder"; id: string; name: string; trashed?: number } | { kind: "folder-done"; name: string; trashed: number } | null
  >(null);
  const [uploading, setUploading] = useState<{ name: string; pct: number; status: string } | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  // v0.11.0: unfinished uploads (unexpired initiated/multipart rows
  // from the server, merged with the saved multipart progress in
  // localStorage). A refresh or navigation leaves a large upload
  // here with Resume / Discard instead of losing it silently.
  const [pending, setPending] = useState<PendingUpload[]>([]);
  const [mpStates, setMpStates] = useState<MultipartState[]>([]);
  const [resumeTarget, setResumeTarget] = useState<MultipartState | null>(null);
  const [discardTarget, setDiscardTarget] = useState<PendingUpload | null>(null);
  const resumeInputRef = useRef<HTMLInputElement>(null);

  const loadPending = useCallback(async () => {
    try {
      const d = await fetchPendingUploads();
      const rows = d.uploads || [];
      setPending(rows);
      // Drop saved progress whose server row is gone (completed or
      // expired): it can never resume.
      const live = new Set(rows.map((r) => r.id));
      const states = loadMultipartStates();
      const kept = states.filter((s) => live.has(s.file_id));
      if (kept.length !== states.length) {
        for (const s of states) if (!live.has(s.file_id)) removeMultipartState(s.file_id);
      }
      setMpStates(kept);
    } catch {
      // The pending list is advisory; a failed load must not block
      // the file list. Local progress is still shown on retry.
      setMpStates(loadMultipartStates());
    }
  }, []);

  useEffect(() => {
    void loadPending();
  }, [loadPending]);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const v = await fetchFolder(folderId);
      setView(v);
      onLoaded();
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [folderId, onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  // v0.9.0: the ⌘K palette's 上传文件 action navigates here with a
  // request to open the file picker. Open it once, then consume.
  useEffect(() => {
    if (!uploadOpenRequest) return;
    fileInputRef.current?.click();
    onUploadOpenConsumed?.();
  }, [uploadOpenRequest, onUploadOpenConsumed]);

  const setViewModePersist = (m: "list" | "grid") => {
    setViewMode(m);
    try {
      localStorage.setItem("freepool-files-view", m);
    } catch {
      // Storage unavailable — view mode just doesn't persist.
    }
  };

  const openMove = async (t: MoveTarget) => {
    setMoveTarget(t);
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
      if (moveTarget.kind === "file") {
        await moveFile(moveTarget.id, moveDest);
      } else {
        await moveFolder(moveTarget.id, moveDest);
      }
      toast.success("已移动");
      setMoveTarget(null);
      void load();
    } catch (e) {
      toast.error(`移动失败：${(e as Error).message}`);
    }
  };

  const doCreateFolder = async () => {
    const n = createName.trim();
    if (!n) {
      toast.error("文件夹名称不能为空");
      return;
    }
    try {
      await createFolder(folderId, n);
      toast.success("已创建文件夹");
      setCreateOpen(false);
      setCreateName("");
      void load();
    } catch (e) {
      toast.error(`创建失败：${(e as Error).message}`);
    }
  };

  const doRenameFolder = async () => {
    if (!renameTarget) return;
    const n = renameName.trim();
    if (!n || n === renameTarget.name) return;
    try {
      await renameFolder(renameTarget.id, n);
      toast.success("已重命名");
      setRenameTarget(null);
      void load();
    } catch (e) {
      toast.error(`重命名失败：${(e as Error).message}`);
    }
  };

  const doDelete = async () => {
    if (!deleteTarget || deleteTarget.kind === "folder-done") return;
    try {
      if (deleteTarget.kind === "file") {
        await softDeleteFile(deleteTarget.id);
        toast.success("已放进回收站");
      } else {
        const d = await deleteFolder(deleteTarget.id);
        setDeleteTarget({ kind: "folder-done", name: deleteTarget.name, trashed: d.files_trashed || 0 });
        void load();
        return;
      }
      setDeleteTarget(null);
      void load();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
    }
  };

  const doDownload = async (f: FileRow) => {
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
      // a refresh); smaller files keep the direct single PUT.
      if (file.size > MULTIPART_THRESHOLD_BYTES) {
        const r = await runMultipartUpload(file, {
          folderId,
          onProgress: (p) => {
            setUploading({
              name: file.name,
              pct: p.pct,
              status: `正在上传：${p.pct}%（${fmtSize(p.loaded)} / ${fmtSize(p.total)}）`,
            });
            void loadPending();
          },
        });
        setUploading({ name: file.name, pct: 100, status: "上传完成，已存到 " + r.backend + "。" });
        toast.success("上传完成");
      } else {
        const r = await uploadFile(file, folderId, (p) => {
          setUploading({ name: file.name, pct: p.pct, status: `正在上传：${p.pct}%（${fmtSize(p.loaded)} / ${fmtSize(p.total)}）` });
        });
        setUploading({ name: file.name, pct: 100, status: "上传完成，已存到 " + r.backend + "。" });
        toast.success(r.dedup ? "文件已存在，未重复上传" : "上传完成");
      }
      void load();
      void loadPending();
    } catch (e) {
      toast.error((e as Error).message);
      setUploading(null);
      void loadPending();
    } finally {
      setTimeout(() => setUploading(null), 2500);
    }
  };

  // v0.11.0: resume a multipart upload. The file bytes are gone
  // after a refresh, so the user re-selects the same file; the
  // runner checks name + size, then continues from the next
  // missing part.
  const doResume = async (file: File, state: MultipartState) => {
    setUploading({ name: file.name, pct: 0, status: "正在继续上传…" });
    try {
      const r = await runMultipartUpload(file, {
        folderId: state.folder_id,
        resume: state,
        onProgress: (p) => {
          setUploading({
            name: file.name,
            pct: p.pct,
            status: `正在上传：${p.pct}%（${fmtSize(p.loaded)} / ${fmtSize(p.total)}）`,
          });
          void loadPending();
        },
      });
      setUploading({ name: file.name, pct: 100, status: "上传完成，已存到 " + r.backend + "。" });
      toast.success("上传完成");
      void load();
      void loadPending();
    } catch (e) {
      toast.error((e as Error).message);
      setUploading(null);
      void loadPending();
    } finally {
      setTimeout(() => setUploading(null), 2500);
    }
  };

  const doDiscard = async () => {
    if (!discardTarget) return;
    const target = discardTarget;
    setDiscardTarget(null);
    try {
      if (target.status === "multipart") {
        const state = mpStates.find((s) => s.file_id === target.id);
        await abortMultipart(target.id, state?.upload_id);
      } else {
        await discardUpload(target.id);
      }
      removeMultipartState(target.id);
      toast.success("已放弃上传");
      void loadPending();
      void load();
    } catch (e) {
      toast.error(`放弃失败：${(e as Error).message}`);
      void loadPending();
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
    // Upload one by one, in order; each shows its own progress.
    void (async () => {
      for (const f of dropped) await doUpload(f);
    })();
  };

  const q = search.trim().toLowerCase();
  const folders = useMemo(() => {
    const list = (view?.folders || []).filter((f) => !q || f.name.toLowerCase().includes(q));
    return list.sort((a, b) => a.name.localeCompare(b.name, "zh"));
  }, [view, q]);
  const files = useMemo(() => {
    const list = (view?.files || []).filter((f) => !q || f.name.toLowerCase().includes(q));
    const cmp =
      sortKey === "name"
        ? (a: FileRow, b: FileRow) => a.name.localeCompare(b.name, "zh")
        : sortKey === "size"
          ? (a: FileRow, b: FileRow) => a.size - b.size
          : (a: FileRow, b: FileRow) => a.created_at - b.created_at;
    return list.sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [view, q, sortKey, sortDesc]);

  const breadcrumb = view?.breadcrumb || [{ id: "", name: "根目录" }];
  // Full path of the current folder, for excluding a moved folder
  // itself and its descendants from the move targets.
  const currentPath = breadcrumb
    .filter((c) => c.name !== "根目录")
    .map((c) => c.name)
    .join("/");
  const moveOptions = useMemo(() => {
    if (!moveTarget) return tree;
    if (moveTarget.kind === "file" || !moveTarget.path) return tree;
    // Moving a folder: exclude itself and its descendants.
    return tree.filter((f) => f.path !== moveTarget.path && !f.path.startsWith(moveTarget.path + "/"));
  }, [tree, moveTarget]);

  return (
    <div className="flex flex-col gap-4">
      {/* Toolbar */}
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
        {/* v0.11.0: resume picker — re-select the same file to
            continue an unfinished multipart upload. */}
        <input
          ref={resumeInputRef}
          type="file"
          className="hidden"
          onChange={(e) => {
            const f = e.target.files?.[0];
            e.target.value = "";
            const target = resumeTarget;
            setResumeTarget(null);
            if (f && target) void doResume(f, target);
          }}
        />
        <RoButton readOnly={readOnly}>
          <Button disabled={readOnly} onClick={() => fileInputRef.current?.click()}>
            <Upload className="size-4" />
            选择文件上传
          </Button>
        </RoButton>
        <RoButton readOnly={readOnly}>
          <Button variant="outline" disabled={readOnly} onClick={() => setCreateOpen(true)}>
            <FolderPlus className="size-4" />
            新建文件夹
          </Button>
        </RoButton>
        <div className="relative min-w-44 flex-1 sm:max-w-xs">
          <Search className="absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
          <input
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder="搜索当前目录的文件名…"
            className="border-input flex h-9 w-full rounded-md border bg-transparent pl-8 pr-3 text-sm shadow-xs outline-none placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-ring/50 focus-visible:ring-[3px]"
          />
        </div>
        <Select value={sortKey} onValueChange={(v) => setSortKey(v as SortKey)}>
          <SelectTrigger className="w-32">
            <ArrowDownWideNarrow className="size-4 text-muted-foreground" />
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="name">按名称</SelectItem>
            <SelectItem value="size">按大小</SelectItem>
            <SelectItem value="time">按时间</SelectItem>
          </SelectContent>
        </Select>
        <Button variant="outline" size="sm" onClick={() => setSortDesc(!sortDesc)}>
          {sortDesc ? "降序" : "升序"}
        </Button>
        <div className="flex rounded-lg border p-0.5">
          <Button
            variant={viewMode === "list" ? "secondary" : "ghost"}
            size="sm"
            onClick={() => setViewModePersist("list")}
            className="h-7 px-2"
            title="列表视图"
          >
            <List className="size-4" />
            <span className="sr-only">列表视图</span>
          </Button>
          <Button
            variant={viewMode === "grid" ? "secondary" : "ghost"}
            size="sm"
            onClick={() => setViewModePersist("grid")}
            className="h-7 px-2"
            title="网格视图"
          >
            <LayoutGrid className="size-4" />
            <span className="sr-only">网格视图</span>
          </Button>
        </div>
        <span className="text-xs text-muted-foreground">单文件最大 5 GiB；更大文件请用 rclone 或 API 分片上传。</span>
      </div>

      {/* Breadcrumb */}
      <Breadcrumb>
        <BreadcrumbList>
          {breadcrumb.map((c, i) =>
            i === breadcrumb.length - 1 ? (
              <BreadcrumbItem key={c.id || "root"}>
                <BreadcrumbPage>{c.name}</BreadcrumbPage>
              </BreadcrumbItem>
            ) : (
              <span key={c.id || "root"} className="inline-flex items-center gap-1.5">
                <BreadcrumbItem>
                  <BreadcrumbLink
                    href="#"
                    onClick={(e) => {
                      e.preventDefault();
                      setFolderId(c.id);
                    }}
                  >
                    {c.name}
                  </BreadcrumbLink>
                </BreadcrumbItem>
                <BreadcrumbSeparator />
              </span>
            ),
          )}
        </BreadcrumbList>
      </Breadcrumb>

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

      {/* v0.11.0: unfinished uploads — a refresh or navigation leaves
          a large upload here instead of losing it. Multipart rows
          with saved progress resume from the next missing part (the
          user re-selects the same file); rows without saved progress
          can only be discarded. Expired rows disappear on their own
          (2-hour window for multipart, 15 minutes for single-PUT). */}
      {pending.length > 0 && (
        <Card className="gap-2 py-4">
          <CardContent className="flex flex-col gap-3 px-4">
            <p className="text-sm font-medium">未完成的上传</p>
            {pending.map((u) => {
              const state = mpStates.find((s) => s.file_id === u.id);
              const totalParts = Math.ceil(u.size / (state?.part_size || MULTIPART_PART_SIZE));
              const doneParts = state ? state.done.length : 0;
              const statusText =
                u.status === "multipart"
                  ? state
                    ? `已上传 ${doneParts} / ${totalParts} 部分`
                    : "此浏览器没有该上传的进度，只能放弃"
                  : "上传未完成";
              return (
                <div key={u.id} className="flex flex-wrap items-center gap-2 rounded-lg border px-3 py-2">
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm font-medium">{u.name}</p>
                    <p className="text-xs text-muted-foreground">
                      {fmtSize(u.size)} · {u.backend} · {statusText} · 有效期至 {fmtTime(u.expires_at)}
                    </p>
                  </div>
                  {u.status === "multipart" && state && (
                    <Button
                      size="sm"
                      disabled={readOnly}
                      onClick={() => {
                        setResumeTarget(state);
                        resumeInputRef.current?.click();
                      }}
                    >
                      继续上传
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={readOnly}
                    onClick={() => setDiscardTarget(u)}
                  >
                    放弃
                  </Button>
                </div>
              );
            })}
          </CardContent>
        </Card>
      )}

      {/* Listing — drag files here to upload into the current folder. */}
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
            <p className="text-sm font-medium text-primary">松开以上传到当前目录</p>
          </div>
        )}
        <CardContent className="px-0">
          {loading ? (
            <div className="flex flex-col gap-3 p-4">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          ) : folders.length === 0 && files.length === 0 ? (
            <div className="flex flex-col items-center gap-2 px-4 py-16 text-center">
              <span className="flex size-14 items-center justify-center rounded-2xl bg-primary/10">
                <FolderIcon className="size-7 text-primary" />
              </span>
              <p className="font-medium tracking-tight">这个目录是空的</p>
              <p className="text-sm text-muted-foreground">上传文件或新建文件夹，也可以直接把文件拖进来。</p>
              <RoButton readOnly={readOnly}>
                <Button disabled={readOnly} onClick={() => fileInputRef.current?.click()} className="mt-2">
                  <Upload className="size-4" />
                  选择文件上传
                </Button>
              </RoButton>
            </div>
          ) : viewMode === "grid" ? (
            <div className="grid grid-cols-2 gap-3 p-4 sm:grid-cols-3 lg:grid-cols-4">
              {folders.map((f: FolderEntry) => (
                <div
                  key={`f-${f.id}`}
                  className="group relative flex flex-col gap-2 rounded-xl border p-3 transition-colors hover:border-primary/40 hover:bg-accent/40"
                >
                  <button onClick={() => setFolderId(f.id)} className="flex flex-col items-start gap-2 text-left">
                    <span className="flex size-10 items-center justify-center rounded-lg bg-amber-500/10 text-amber-600 dark:text-amber-400">
                      <FolderIcon className="size-5" />
                    </span>
                    <span className="w-full truncate text-sm font-medium" title={f.name}>
                      {f.name}
                    </span>
                    <span className="text-xs text-muted-foreground">文件夹 · {f.count} 个文件</span>
                  </button>
                  <span className="absolute top-2 right-2">
                    <RowMenu
                      items={[
                        { label: "打开", icon: FolderIcon, onClick: () => setFolderId(f.id) },
                        {
                          label: "重命名",
                          icon: Pencil,
                          disabled: readOnly,
                          onClick: () => {
                            setRenameTarget({ id: f.id, name: f.name });
                            setRenameName(f.name);
                          },
                        },
                        {
                          label: "移动",
                          icon: Move,
                          disabled: readOnly,
                          onClick: () =>
                            void openMove({
                              kind: "folder",
                              id: f.id,
                              name: f.name,
                              path: currentPath ? `${currentPath}/${f.name}` : f.name,
                            }),
                        },
                        {
                          label: "删除",
                          icon: Trash2,
                          destructive: true,
                          disabled: readOnly,
                          onClick: () => setDeleteTarget({ kind: "folder", id: f.id, name: f.name }),
                        },
                      ]}
                    />
                  </span>
                </div>
              ))}
              {files.map((f) => {
                const t = fileType(f.name, f.content_type);
                const TIcon = t.icon;
                return (
                  <div
                    key={f.id}
                    className="group relative flex flex-col gap-2 rounded-xl border p-3 transition-colors hover:border-primary/40 hover:bg-accent/40"
                  >
                    <button onClick={() => void doDownload(f)} className="flex flex-col items-start gap-2 text-left">
                      <span className={`flex size-10 items-center justify-center rounded-lg ${t.cls}`}>
                        <TIcon className="size-5" />
                      </span>
                      <span className="w-full truncate text-sm font-medium" title={f.name}>
                        {f.name}
                      </span>
                      <span className="text-xs text-muted-foreground tabular-nums">
                        {fmtSize(f.size)} · {f.backend}
                      </span>
                    </button>
                    <span className="absolute top-2 right-2">
                      <RowMenu
                        items={[
                          { label: "下载", icon: Download, onClick: () => void doDownload(f) },
                          {
                            label: "移动",
                            icon: Move,
                            disabled: readOnly,
                            onClick: () => void openMove({ kind: "file", id: f.id, name: f.name }),
                          },
                          {
                            label: "删除",
                            icon: Trash2,
                            destructive: true,
                            disabled: readOnly,
                            onClick: () => setDeleteTarget({ kind: "file", id: f.id, name: f.name }),
                          },
                        ]}
                      />
                    </span>
                  </div>
                );
              })}
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>文件名</TableHead>
                  <TableHead>大小</TableHead>
                  <TableHead>后端</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead>时间</TableHead>
                  <TableHead className="w-12">
                    <span className="sr-only">操作</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {folders.map((f: FolderEntry) => (
                  <TableRow key={`f-${f.id}`}>
                    <TableCell>
                      <button
                        className="flex items-center gap-2 font-medium hover:underline"
                        onClick={() => setFolderId(f.id)}
                      >
                        <FolderIcon className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />
                        {f.name}
                      </button>
                      <span className="ml-6 text-xs text-muted-foreground">文件夹 · {f.count} 个文件</span>
                    </TableCell>
                    <TableCell>{fmtSize(f.size)}</TableCell>
                    <TableCell />
                    <TableCell />
                    <TableCell />
                    <TableCell>
                      <RowMenu
                        items={[
                          { label: "打开", icon: FolderIcon, onClick: () => setFolderId(f.id) },
                          {
                            label: "重命名",
                            icon: Pencil,
                            disabled: readOnly,
                            onClick: () => {
                              setRenameTarget({ id: f.id, name: f.name });
                              setRenameName(f.name);
                            },
                          },
                          {
                            label: "移动",
                            icon: Move,
                            disabled: readOnly,
                            onClick: () =>
                              void openMove({
                                kind: "folder",
                                id: f.id,
                                name: f.name,
                                path: currentPath ? `${currentPath}/${f.name}` : f.name,
                              }),
                          },
                          {
                            label: "删除",
                            icon: Trash2,
                            destructive: true,
                            disabled: readOnly,
                            onClick: () => setDeleteTarget({ kind: "folder", id: f.id, name: f.name }),
                          },
                        ]}
                      />
                    </TableCell>
                  </TableRow>
                ))}
                {files.map((f) => {
                  const t = fileType(f.name, f.content_type);
                  const TIcon = t.icon;
                  return (
                    <TableRow key={f.id}>
                      <TableCell>
                        <span className="flex items-center gap-2">
                          <span className={`flex size-7 shrink-0 items-center justify-center rounded-md ${t.cls}`}>
                            <TIcon className="size-4" />
                          </span>
                          {f.name}
                        </span>
                      </TableCell>
                      <TableCell>{fmtSize(f.size)}</TableCell>
                      <TableCell>{f.backend}</TableCell>
                      <TableCell>{f.status === "completed" ? "已完成" : f.status}</TableCell>
                      <TableCell>{fmtTime(f.created_at)}</TableCell>
                      <TableCell>
                        <RowMenu
                          items={[
                            { label: "下载", icon: Download, onClick: () => void doDownload(f) },
                            {
                              label: "移动",
                              icon: Move,
                              disabled: readOnly,
                              onClick: () => void openMove({ kind: "file", id: f.id, name: f.name }),
                            },
                            {
                              label: "删除",
                              icon: Trash2,
                              destructive: true,
                              disabled: readOnly,
                              onClick: () => setDeleteTarget({ kind: "file", id: f.id, name: f.name }),
                            },
                          ]}
                        />
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {/* Create folder dialog */}
      <Dialog open={createOpen} onOpenChange={setCreateOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>新建文件夹</DialogTitle>
            <DialogDescription>在当前目录下创建一个文件夹。</DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-2">
            <Label htmlFor="new-folder-name">文件夹名称</Label>
            <Input
              id="new-folder-name"
              value={createName}
              autoFocus
              onChange={(e) => setCreateName(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void doCreateFolder();
              }}
              placeholder="例如：照片"
            />
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setCreateOpen(false)}>
              取消
            </Button>
            <Button onClick={() => void doCreateFolder()}>创建</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Rename folder dialog */}
      <Dialog open={renameTarget !== null} onOpenChange={(o) => !o && setRenameTarget(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>重命名文件夹</DialogTitle>
            <DialogDescription>仅修改文件夹名称。</DialogDescription>
          </DialogHeader>
          <div className="flex flex-col gap-2">
            <Label htmlFor="rename-folder-name">新名称</Label>
            <Input
              id="rename-folder-name"
              value={renameName}
              autoFocus
              onChange={(e) => setRenameName(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void doRenameFolder();
              }}
            />
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setRenameTarget(null)}>
              取消
            </Button>
            <Button onClick={() => void doRenameFolder()}>保存</Button>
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
                name="move-dest"
                checked={moveDest === ""}
                onChange={() => setMoveDest("")}
              />
              （根目录）
            </label>
            {moveOptions.map((f) => (
              <label
                key={f.id}
                className="flex cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-sm hover:bg-accent"
              >
                <input
                  type="radio"
                  name="move-dest"
                  checked={moveDest === f.id}
                  onChange={() => setMoveDest(f.id)}
                />
                {f.path}
              </label>
            ))}
            {moveOptions.length === 0 && (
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
      <AlertDialog
        open={!!deleteTarget && deleteTarget.kind !== "folder-done"}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {deleteTarget?.kind === "folder" ? `删除文件夹「${deleteTarget.name}」？` : `删除「${deleteTarget?.name}」？`}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {deleteTarget?.kind === "folder"
                ? "里面的文件会全部进回收站，文件夹本身消失。"
                : "只是放进回收站，7 天内可以恢复。"}
            </AlertDialogDescription>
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

      {/* Discard unfinished upload confirm (v0.11.0) */}
      <AlertDialog open={!!discardTarget} onOpenChange={(o) => !o && setDiscardTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>放弃上传「{discardTarget?.name}」？</AlertDialogTitle>
            <AlertDialogDescription>
              {discardTarget?.status === "multipart"
                ? "已上传的部分会一起删除，预留的空间会释放。之后要传只能重新开始。"
                : "这个没传完的文件会被丢弃，预留的空间会释放。"}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              className="bg-destructive text-white hover:bg-destructive/90"
              onClick={() => void doDiscard()}
            >
              放弃
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      {/* Folder deleted notice (v0.5: files went to trash) */}
      <AlertDialog
        open={!!deleteTarget && deleteTarget.kind === "folder-done"}
        onOpenChange={(o) => !o && setDeleteTarget(null)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>已删除文件夹</AlertDialogTitle>
            <AlertDialogDescription>
              「{deleteTarget?.kind === "folder-done" ? deleteTarget.name : ""}」已删除，
              {deleteTarget?.kind === "folder-done" ? deleteTarget.trashed : 0} 个文件进了回收站。
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogAction onClick={() => setDeleteTarget(null)}>知道了</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function RowMenu({
  items,
}: {
  items: { label: string; icon: typeof Download; destructive?: boolean; disabled?: boolean; onClick: () => void }[];
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" className="size-8">
          <MoreHorizontal className="size-4" />
          <span className="sr-only">操作</span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {items.map((it) => {
          const Icon = it.icon;
          return (
            <DropdownMenuItem
              key={it.label}
              variant={it.destructive ? "destructive" : "default"}
              disabled={it.disabled}
              onClick={it.onClick}
            >
              <Icon className="size-4" />
              {it.label}
            </DropdownMenuItem>
          );
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
