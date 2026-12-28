// 已加星标 (v0.14.0): starred files AND folders, in one list.
// Same unified file manager as Files — same list/grid views,
// menus and interactions. Source: GET /api/files/search with an
// empty q with starred=true, filtered server-side; if the endpoint
// is unavailable the page renders its empty state. Default starred:
// none — nothing is pre-starred.
import { Star } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";

import {
  EmptyState,
  FileList,
  FileSelectionBar,
  FileToolbar,
  fileItemFromSearch,
  type FileItem,
  type FileSortKey,
} from "@/components/file-manager";
import { searchFiles } from "@/lib/api";
import { useFileItemActions } from "./fileActions";

export function StarredPage({
  refreshTick,
  onLoaded,
  readOnly,
  onOpenFolder,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
  onOpenFolder: (folderId: string, selectId?: string) => void;
}) {
  const [items, setItems] = useState<FileItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [sortKey, setSortKey] = useState<FileSortKey>("name");
  const [sortDesc, setSortDesc] = useState(false);
  // Selection (Option B): FileList reports its selection up and
  // this page swaps the toolbar above the list for the selection
  // bar while anything is selected. 取消选择 bumps the nonce and
  // FileList clears its set.
  const [selection, setSelection] = useState<FileItem[]>([]);
  const [clearSelectionNonce, setClearSelectionNonce] = useState(0);
  const [viewMode, setViewMode] = useState<"list" | "grid">(() => {
    try {
      return localStorage.getItem("freepool-files-view") === "grid" ? "grid" : "list";
    } catch {
      return "list";
    }
  });

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const d = await searchFiles("", { starred: true, limit: 200 });
      setItems((d.results || []).map(fileItemFromSearch));
      onLoaded();
    } catch {
      // New endpoint: render the empty state rather than a toast
      // on every visit when the backend does not have it yet.
      setItems([]);
    } finally {
      setLoading(false);
    }
  }, [onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  const actions = useFileItemActions({
    onChanged: () => void load(),
    onOpenFolder,
  });

  const setViewModePersist = (m: "list" | "grid") => {
    setViewMode(m);
    try {
      localStorage.setItem("freepool-files-view", m);
    } catch {
      // Storage unavailable — view mode just doesn't persist.
    }
  };

  const filtered = useMemo(() => {
    const list = [...items];
    const cmp =
      sortKey === "name"
        ? (a: FileItem, b: FileItem) => a.name.localeCompare(b.name, "zh")
        : sortKey === "size"
          ? (a: FileItem, b: FileItem) => a.size - b.size
          : (a: FileItem, b: FileItem) => (a.updatedAt || a.createdAt) - (b.updatedAt || b.createdAt);
    return list.sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [items, sortKey, sortDesc]);

  return (
    <div className="flex flex-col gap-4">
      {selection.length > 0 ? (
        <FileSelectionBar
          items={selection}
          variant="starred"
          readOnly={readOnly}
          onBulkAction={actions.handleBulkAction}
          onClearSelection={() => setClearSelectionNonce((n) => n + 1)}
        />
      ) : (
        <FileToolbar
          readOnly={readOnly}
          viewMode={viewMode}
          onViewModeChange={setViewModePersist}
          showHelp
        />
      )}

      <FileList
        items={filtered}
        variant="starred"
        viewMode={viewMode}
        loading={loading}
        empty={
          <EmptyState
            icon={Star}
            title="还没有加星标的文件"
            description="在文件菜单里选择「加星标」，这里会列出来。"
          />
        }
        readOnly={readOnly}
        onDoubleClick={actions.handleDoubleClick}
        onAction={actions.handleAction}
        onToggleStar={actions.doStar}
        onMoveItems={actions.moveItems}
        onSelectionChange={setSelection}
        clearSelectionNonce={clearSelectionNonce}
        sortKey={sortKey}
        sortDesc={sortDesc}
        onSortChange={(key, desc) => {
          setSortKey(key);
          setSortDesc(desc);
        }}
      />

      {actions.dialogs}
    </div>
  );
}
