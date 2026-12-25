// Trash page (v0.13.0): thin — state + API calls only. Rendering
// goes through the shared file-manager set: FileToolbar (with the
// 清空回收站 action), FileBreadcrumbs, FileList (variant trash:
// restore / purge menu, bulk restore / purge) and FileDialogs.
import { Trash2 } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
import { Button } from "@/components/ui/button";
import {
  ConfirmDialog,
  EmptyState,
  FileBreadcrumbs,
  FileList,
  FileToolbar,
  fileItemFromRow,
  folderItemFromEntry,
  type FileBulkAction,
  type FileItem,
  type FileMenuAction,
} from "@/components/file-manager";
import { fetchFolder, fetchSettings, purgeAll, purgeFile, restoreFile } from "@/lib/api";
import type { FolderView } from "@/lib/types";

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
  const [bulkPurgeTargets, setBulkPurgeTargets] = useState<FileItem[] | null>(null);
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
  const items: FileItem[] = useMemo(() => {
    const folders = (view?.folders || []).map((f) => ({ ...folderItemFromEntry(f), selectable: false }));
    const files = (view?.files || []).map(fileItemFromRow);
    return [...folders, ...files];
  }, [view]);

  const doRestore = async (id: string) => {
    try {
      await restoreFile(id);
      toast.success("已恢复");
      void load();
    } catch (e) {
      toast.error(`恢复失败：${(e as Error).message}`);
    }
  };

  const doBulkRestore = async (targets: FileItem[]) => {
    try {
      for (const t of targets) await restoreFile(t.id);
      toast.success(`已恢复 ${targets.length} 个文件`);
      void load();
    } catch (e) {
      toast.error(`恢复失败：${(e as Error).message}`);
      void load();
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

  const doBulkPurge = async () => {
    if (!bulkPurgeTargets) return;
    const targets = bulkPurgeTargets;
    setBulkPurgeTargets(null);
    try {
      for (const t of targets) await purgeFile(t.id);
      toast.success(`已彻底删除 ${targets.length} 个文件`);
      void load();
    } catch (e) {
      toast.error(`彻底删除失败：${(e as Error).message}`);
      void load();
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

  const handleOpen = (item: FileItem) => {
    if (item.kind === "folder") setFolderId(item.id);
  };

  const handleAction = (item: FileItem, action: FileMenuAction) => {
    switch (action) {
      case "open":
        if (item.kind === "folder") setFolderId(item.id);
        break;
      case "restore":
        void doRestore(item.id);
        break;
      case "purge":
        setPurgeTarget({ id: item.id, name: item.name });
        break;
      default:
        break;
    }
  };

  const handleBulkAction = (action: FileBulkAction, selected: FileItem[]) => {
    if (action === "restore") void doBulkRestore(selected);
    else if (action === "purge") setBulkPurgeTargets(selected);
  };

  return (
    <div className="flex flex-col gap-4">
      <FileToolbar
        readOnly={readOnly}
        extra={
          <RoButton readOnly={readOnly}>
            <Button variant="destructive" disabled={readOnly} onClick={() => setPurgeAllOpen(true)}>
              <Trash2 className="size-4" />
              清空回收站
            </Button>
          </RoButton>
        }
        hint="彻底删除会删掉远端文件，无法恢复。"
      />

      <FileBreadcrumbs items={breadcrumb} onNavigate={setFolderId} />

      <FileList
        items={items}
        variant="trash"
        viewMode="list"
        loading={loading}
        empty={
          <EmptyState
            icon={Trash2}
            title="回收站是空的"
            description={`删除的文件会在这里保留 ${retentionDays} 天，期间可以恢复。`}
          />
        }
        readOnly={readOnly}
        onOpen={handleOpen}
        onAction={handleAction}
        onBulkAction={handleBulkAction}
      />

      <p className="text-sm text-muted-foreground">
        回收站文件保留 {retentionDays} 天，到期后自动彻底删除。
      </p>

      <ConfirmDialog
        open={purgeTarget !== null}
        title={`彻底删除「${purgeTarget?.name}」？`}
        description="远端文件也会删掉，无法恢复。"
        confirmLabel="彻底删除"
        onConfirm={() => void doPurge()}
        onClose={() => setPurgeTarget(null)}
      />

      <ConfirmDialog
        open={bulkPurgeTargets !== null}
        title={`彻底删除 ${bulkPurgeTargets?.length ?? 0} 个文件？`}
        description="远端文件也会删掉，无法恢复。"
        confirmLabel="彻底删除"
        onConfirm={() => void doBulkPurge()}
        onClose={() => setBulkPurgeTargets(null)}
      />

      <ConfirmDialog
        open={purgeAllOpen}
        title="清空回收站？"
        description="所有回收站文件都会被彻底删除，无法恢复。"
        confirmLabel="清空"
        onConfirm={() => void doPurgeAll()}
        onClose={() => setPurgeAllOpen(false)}
      />
    </div>
  );
}
