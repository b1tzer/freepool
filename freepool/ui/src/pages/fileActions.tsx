// Shared item actions for the list pages that are not Files:
// 最近使用, 已加星标, search results. Rename / move / delete /
// download / star, with the shared dialogs. Files keeps its own
// (older, upload-coupled) handlers; Trash has its own restore /
// purge handlers. The move validation helper is shared with
// Files' drag-to-move.
import { useCallback, useMemo, useState } from "react";
import { toast } from "sonner";

import {
  ConfirmDialog,
  FileDetailsDialog,
  MoveDialog,
  RenameDialog,
  type FileItem,
  type FileMenuAction,
} from "@/components/file-manager";
import {
  deleteFolder,
  downloadUrl,
  fetchFolder,
  fetchFolderTree,
  moveFile,
  moveFolder,
  renameFile,
  renameFolder,
  softDeleteFile,
  starItem,
} from "@/lib/api";
import type { TreeFolder } from "@/lib/types";

// Moving into self/descendants or onto a same-named item is
// blocked with a reason. Returns the reason, or null when the
// move is allowed.
export async function validateMove(items: FileItem[], targetId: string): Promise<string | null> {
  let tree: TreeFolder[] = [];
  try {
    const d = await fetchFolderTree();
    tree = d.folders || [];
  } catch {
    // Without the tree the self/descendant check cannot run; the
    // same-name check below still applies.
  }
  const byId = new Map(tree.map((f) => [f.id, f.path]));
  for (const it of items) {
    if (it.kind === "folder") {
      const p = byId.get(it.id);
      if (targetId === it.id) return "不能移动到自身。";
      const targetPath = targetId === "" ? "" : byId.get(targetId);
      if (p && targetPath !== undefined && targetPath.startsWith(p + "/")) {
        return "不能移动到自身或子文件夹。";
      }
    } else if (it.folderId !== undefined && it.folderId === targetId) {
      return `「${it.name}」已经在目标文件夹。`;
    }
  }
  try {
    const v = await fetchFolder(targetId);
    const names = new Set([...(v.files || []).map((f) => f.name), ...(v.folders || []).map((f) => f.name)]);
    const dup = items.find((it) => names.has(it.name));
    if (dup) return `目标文件夹已有同名项目「${dup.name}」。`;
  } catch {
    // A failed listing must not block the move; the server is the
    // final check.
  }
  return null;
}

export function useFileItemActions({
  onChanged,
  onOpenFolder,
}: {
  onChanged: () => void;
  onOpenFolder?: (folderId: string, selectId?: string) => void;
}) {
  const [renameTarget, setRenameTarget] = useState<{ kind: "file" | "folder"; id: string; name: string } | null>(null);
  const [renameName, setRenameName] = useState("");
  const [moveTargets, setMoveTargets] = useState<FileItem[] | null>(null);
  const [tree, setTree] = useState<TreeFolder[]>([]);
  const [moveDest, setMoveDest] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<{ kind: "file" | "folder"; id: string; name: string } | null>(null);
  const [bulkDeleteTargets, setBulkDeleteTargets] = useState<FileItem[] | null>(null);
  const [detailsTarget, setDetailsTarget] = useState<FileItem | null>(null);

  const doDownload = useCallback(async (id: string) => {
    try {
      const d = await downloadUrl(id);
      window.open(d.url, "_blank");
    } catch (e) {
      toast.error(`下载失败：${(e as Error).message}`);
    }
  }, []);

  const openMove = useCallback(async (targets: FileItem[]) => {
    setMoveTargets(targets);
    setMoveDest("");
    try {
      const d = await fetchFolderTree();
      setTree(d.folders || []);
    } catch (e) {
      toast.error(`加载文件夹列表失败：${(e as Error).message}`);
      setTree([]);
    }
  }, []);

  // Full path of a folder item, for excluding the moved folders
  // themselves and their descendants from the move targets.
  const moveOptions = useMemo(() => {
    if (!moveTargets) return tree;
    const byId = new Map(tree.map((f) => [f.id, f.path]));
    const excluded = moveTargets
      .filter((t) => t.kind === "folder")
      .map((t) => byId.get(t.id))
      .filter((p): p is string => !!p);
    if (excluded.length === 0) return tree;
    return tree.filter((f) => !excluded.some((p) => f.path === p || f.path.startsWith(p + "/")));
  }, [tree, moveTargets]);

  const doMove = useCallback(async () => {
    if (!moveTargets) return;
    const reason = await validateMove(moveTargets, moveDest);
    if (reason) {
      toast.error(reason);
      return;
    }
    try {
      for (const t of moveTargets) {
        if (t.kind === "file") await moveFile(t.id, moveDest);
        else await moveFolder(t.id, moveDest);
      }
      toast.success(moveTargets.length > 1 ? `已移动 ${moveTargets.length} 个项目` : "已移动");
      setMoveTargets(null);
      onChanged();
    } catch (e) {
      toast.error(`移动失败：${(e as Error).message}`);
    }
  }, [moveTargets, moveDest, onChanged]);

  // Drag-to-move: the target is already chosen, so validate and
  // move directly (no dialog).
  const moveItems = useCallback(
    async (targets: FileItem[], targetId: string) => {
      const reason = await validateMove(targets, targetId);
      if (reason) {
        toast.error(reason);
        return;
      }
      try {
        for (const t of targets) {
          if (t.kind === "file") await moveFile(t.id, targetId);
          else await moveFolder(t.id, targetId);
        }
        toast.success(targets.length > 1 ? `已移动 ${targets.length} 个项目` : "已移动");
        onChanged();
      } catch (e) {
        toast.error(`移动失败：${(e as Error).message}`);
      }
    },
    [onChanged],
  );

  const doRename = useCallback(async () => {
    if (!renameTarget) return;
    const n = renameName.trim();
    if (!n || n === renameTarget.name) return;
    try {
      if (renameTarget.kind === "file") await renameFile(renameTarget.id, n);
      else await renameFolder(renameTarget.id, n);
      toast.success("已重命名");
      setRenameTarget(null);
      onChanged();
    } catch (e) {
      toast.error(`重命名失败：${(e as Error).message}`);
    }
  }, [renameTarget, renameName, onChanged]);

  const doDelete = useCallback(async () => {
    if (!deleteTarget) return;
    try {
      if (deleteTarget.kind === "file") {
        await softDeleteFile(deleteTarget.id);
        toast.success("已放进回收站");
      } else {
        await deleteFolder(deleteTarget.id);
        toast.success("已放进回收站");
      }
      setDeleteTarget(null);
      onChanged();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
    }
  }, [deleteTarget, onChanged]);

  const doBulkDelete = useCallback(async () => {
    if (!bulkDeleteTargets) return;
    const targets = bulkDeleteTargets;
    setBulkDeleteTargets(null);
    let trashedFiles = 0;
    try {
      for (const t of targets) {
        if (t.kind === "file") {
          await softDeleteFile(t.id);
          trashedFiles++;
        } else {
          const d = await deleteFolder(t.id);
          trashedFiles += d.files_trashed || 0;
        }
      }
      toast.success(`已删除 ${targets.length} 个项目，${trashedFiles} 个文件进了回收站`);
      onChanged();
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
      onChanged();
    }
  }, [bulkDeleteTargets, onChanged]);

  const doStar = useCallback(
    async (item: FileItem) => {
      const next = !item.starred;
      try {
        await starItem(item.kind, item.id, next);
        onChanged();
      } catch (e) {
        toast.error(`星标失败：${(e as Error).message}`);
      }
    },
    [onChanged],
  );

  const handleAction = useCallback(
    (item: FileItem, action: FileMenuAction) => {
      switch (action) {
        case "open":
          if (item.kind === "folder") onOpenFolder?.(item.id);
          else void doDownload(item.id);
          break;
        case "download":
          void doDownload(item.id);
          break;
        case "rename":
          setRenameTarget({ kind: item.kind, id: item.id, name: item.name });
          setRenameName(item.name);
          break;
        case "move":
          void openMove([item]);
          break;
        case "delete":
          setDeleteTarget({ kind: item.kind, id: item.id, name: item.name });
          break;
        case "details":
          setDetailsTarget(item);
          break;
        case "star":
          void doStar(item);
          break;
        default:
          break;
      }
    },
    [doDownload, doStar, onOpenFolder, openMove],
  );

  const handleDoubleClick = useCallback(
    (item: FileItem) => {
      if (item.kind === "folder") onOpenFolder?.(item.id);
      else {
        setRenameTarget({ kind: "file", id: item.id, name: item.name });
        setRenameName(item.name);
      }
    },
    [onOpenFolder],
  );

  const handleOpen = useCallback(
    (item: FileItem) => {
      if (item.kind === "folder") onOpenFolder?.(item.id);
      else void doDownload(item.id);
    },
    [doDownload, onOpenFolder],
  );

  const handleBulkAction = useCallback(
    (action: "move" | "delete" | "restore" | "purge", selected: FileItem[]) => {
      if (action === "move") void openMove(selected);
      else if (action === "delete") setBulkDeleteTargets(selected);
    },
    [openMove],
  );

  const dialogs = (
    <>
      <RenameDialog
        open={renameTarget !== null}
        title={renameTarget?.kind === "file" ? "重命名文件" : "重命名文件夹"}
        description="仅修改名称。"
        name={renameName}
        onNameChange={setRenameName}
        onSave={() => void doRename()}
        onClose={() => setRenameTarget(null)}
      />
      <MoveDialog
        open={moveTargets !== null}
        title={
          moveTargets && moveTargets.length > 1
            ? `移动 ${moveTargets.length} 个项目`
            : `移动「${moveTargets?.[0]?.name ?? ""}」`
        }
        options={moveOptions}
        value={moveDest}
        onValueChange={setMoveDest}
        onMove={() => void doMove()}
        onClose={() => setMoveTargets(null)}
      />
      <ConfirmDialog
        open={deleteTarget !== null}
        title={`删除「${deleteTarget?.name}」？`}
        description="只是放进回收站，可以恢复。"
        confirmLabel="删除"
        onConfirm={() => void doDelete()}
        onClose={() => setDeleteTarget(null)}
      />
      <ConfirmDialog
        open={bulkDeleteTargets !== null}
        title={`删除 ${bulkDeleteTargets?.length ?? 0} 个项目？`}
        description="文件会进回收站，文件夹里面的文件会全部进回收站，可以恢复。"
        confirmLabel="删除"
        onConfirm={() => void doBulkDelete()}
        onClose={() => setBulkDeleteTargets(null)}
      />
      <FileDetailsDialog
        open={detailsTarget !== null}
        item={detailsTarget}
        onClose={() => setDetailsTarget(null)}
      />
    </>
  );

  return {
    handleAction,
    handleDoubleClick,
    handleOpen,
    handleBulkAction,
    doStar,
    openMove,
    moveItems,
    dialogs,
  };
}
