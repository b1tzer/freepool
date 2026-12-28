// Search results (v0.14.0): the results page for a global
// search (Enter in the top-bar box). Same unified file manager
// as Files — same list/grid views, menus and interactions.
// Opening a result navigates to Files: a folder opens directly,
// a file opens its containing folder with the item selected.
import { Search } from "lucide-react";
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

export function SearchResultsPage({
  query,
  refreshTick,
  onLoaded,
  readOnly,
  onOpenFolder,
}: {
  query: string;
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
    if (!query.trim()) {
      setItems([]);
      setLoading(false);
      return;
    }
    setLoading(true);
    try {
      const d = await searchFiles(query.trim());
      setItems((d.results || []).map(fileItemFromSearch));
      onLoaded();
    } catch {
      setItems([]);
    } finally {
      setLoading(false);
    }
  }, [query, onLoaded]);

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

  // Opening a search result goes to Files: a folder opens
  // directly, a file opens its containing folder with the item
  // selected.
  const handleOpenResult = useCallback(
    (item: FileItem) => {
      if (item.kind === "folder") onOpenFolder(item.id);
      else onOpenFolder(item.folderId ?? "", item.id);
    },
    [onOpenFolder],
  );

  const sorted = useMemo(() => {
    const cmp =
      sortKey === "name"
        ? (a: FileItem, b: FileItem) => a.name.localeCompare(b.name, "zh")
        : sortKey === "size"
          ? (a: FileItem, b: FileItem) => a.size - b.size
          : (a: FileItem, b: FileItem) => (a.updatedAt || a.createdAt) - (b.updatedAt || b.createdAt);
    return [...items].sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [items, sortKey, sortDesc]);

  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm text-muted-foreground">
        搜索「{query}」{!loading && ` · 找到 ${sorted.length} 个结果`}
      </p>

      {selection.length > 0 ? (
        <FileSelectionBar
          items={selection}
          variant="search"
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
        items={sorted}
        variant="search"
        viewMode={viewMode}
        loading={loading}
        empty={
          <EmptyState
            icon={Search}
            title="没有匹配的文件"
            description="换个关键词再试。"
          />
        }
        readOnly={readOnly}
        onDoubleClick={handleOpenResult}
        onAction={(item, action) => {
          if (action === "open") handleOpenResult(item);
          else actions.handleAction(item, action);
        }}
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
