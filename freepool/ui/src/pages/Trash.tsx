import { Folder as FolderIcon, RotateCcw, Trash2 } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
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
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { fetchFolder, fetchSettings, purgeAll, purgeFile, restoreFile } from "@/lib/api";
import type { FolderView } from "@/lib/types";
import { fmtSize, fmtTime } from "@/lib/utils";

export function TrashPage({
  refreshTick,
  onLoaded,
  readOnly,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
}) {
  const [folderId, setFolderId] = useState("");
  const [view, setView] = useState<FolderView | null>(null);
  const [loading, setLoading] = useState(true);
  const [retentionDays, setRetentionDays] = useState(7);
  const [purgeTarget, setPurgeTarget] = useState<{ id: string; name: string } | null>(null);
  const [purgeAllOpen, setPurgeAllOpen] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [v, s] = await Promise.all([fetchFolder(folderId, true), fetchSettings()]);
      setView(v);
      setRetentionDays(s.trash_retention_days);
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

  const breadcrumb = view?.breadcrumb || [{ id: "", name: "根目录" }];
  const folders = view?.folders || [];
  const files = view?.files || [];

  const doRestore = async (id: string) => {
    try {
      await restoreFile(id);
      toast.success("已恢复");
      void load();
    } catch (e) {
      toast.error(`恢复失败：${(e as Error).message}`);
    }
  };

  const doPurge = async () => {
    if (!purgeTarget) return;
    try {
      await purgeFile(purgeTarget.id);
      toast.success("已彻底删除");
      setPurgeTarget(null);
      void load();
    } catch (e) {
      toast.error(`彻底删除失败：${(e as Error).message}`);
    }
  };

  const doPurgeAll = async () => {
    try {
      const d = await purgeAll();
      const ok = (d.purged || []).length;
      const bad = (d.failed || []).length;
      toast.success(`清空完成：删掉 ${ok} 个${bad ? `，失败 ${bad} 个` : ""}`);
      setPurgeAllOpen(false);
      void load();
    } catch (e) {
      toast.error(`清空失败：${(e as Error).message}`);
    }
  };

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <RoButton readOnly={readOnly}>
          <Button variant="destructive" disabled={readOnly} onClick={() => setPurgeAllOpen(true)}>
            <Trash2 className="size-4" />
            清空回收站
          </Button>
        </RoButton>
        <span className="text-sm text-muted-foreground">彻底删除会删掉远端文件，无法恢复。</span>
      </div>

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

      <Card className="py-0">
        <CardContent className="px-0">
          {loading ? (
            <div className="flex flex-col gap-3 p-4">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          ) : folders.length === 0 && files.length === 0 ? (
            <div className="flex flex-col items-center gap-2 px-4 py-16 text-center">
              <span className="flex size-14 items-center justify-center rounded-2xl bg-primary/10">
                <Trash2 className="size-7 text-primary" />
              </span>
              <p className="font-medium tracking-tight">回收站是空的</p>
              <p className="text-sm text-muted-foreground">删除的文件会在这里保留 {retentionDays} 天，期间可以恢复。</p>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>文件名</TableHead>
                  <TableHead>大小</TableHead>
                  <TableHead>后端</TableHead>
                  <TableHead>删除时间</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {folders.map((f) => (
                  <TableRow key={`f-${f.id}`}>
                    <TableCell>
                      <button
                        className="flex items-center gap-2 font-medium hover:underline"
                        onClick={() => setFolderId(f.id)}
                      >
                        <FolderIcon className="size-4 shrink-0 text-muted-foreground" />
                        {f.name}
                      </button>
                      <span className="ml-6 text-xs text-muted-foreground">文件夹 · {f.count} 个文件</span>
                    </TableCell>
                    <TableCell>{fmtSize(f.size)}</TableCell>
                    <TableCell />
                    <TableCell />
                    <TableCell className="text-right">
                      <Button variant="outline" size="sm" onClick={() => setFolderId(f.id)}>
                        打开
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
                {files.map((f) => (
                  <TableRow key={f.id}>
                    <TableCell>{f.name}</TableCell>
                    <TableCell>{fmtSize(f.size)}</TableCell>
                    <TableCell>{f.backend}</TableCell>
                    <TableCell>{fmtTime(f.deleted_at)}</TableCell>
                    <TableCell className="text-right">
                      <div className="flex justify-end gap-2">
                        <Button variant="outline" size="sm" disabled={readOnly} onClick={() => void doRestore(f.id)}>
                          <RotateCcw className="size-4" />
                          恢复
                        </Button>
                        <Button
                          variant="destructive"
                          size="sm"
                          disabled={readOnly}
                          onClick={() => setPurgeTarget({ id: f.id, name: f.name })}
                        >
                          彻底删除
                        </Button>
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <p className="text-sm text-muted-foreground">
        删除只是软删除，远端文件保留 {retentionDays}{" "}
        天，期间可以在这里恢复；到期后对账会自动彻底删除，也可以手动彻底删除或清空回收站。
      </p>

      <AlertDialog open={purgeTarget !== null} onOpenChange={(o) => !o && setPurgeTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>彻底删除「{purgeTarget?.name}」？</AlertDialogTitle>
            <AlertDialogDescription>远端文件也会删掉，无法恢复。</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              className="bg-destructive text-white hover:bg-destructive/90"
              onClick={() => void doPurge()}
            >
              彻底删除
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={purgeAllOpen} onOpenChange={setPurgeAllOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>清空回收站？</AlertDialogTitle>
            <AlertDialogDescription>所有回收站文件都会被彻底删除，无法恢复。</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction
              className="bg-destructive text-white hover:bg-destructive/90"
              onClick={() => void doPurgeAll()}
            >
              清空
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
