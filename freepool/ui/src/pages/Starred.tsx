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
  const [search, setSearch] = useState("");
  const [sortKey, setSortKey] = useState<FileSortKey>("name");
  const [sortDesc, setSortDesc] = useState(false);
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

  const q = search.trim().toLowerCase();
  const filtered = useMemo(() => {
    const list = items.filter((f) => !q || f.name.toLowerCase().includes(q));
    const cmp =
      sortKey === "name"
        ? (a: FileItem, b: FileItem) => a.name.localeCompare(b.name, "zh")
        : sortKey === "size"
          ? (a: FileItem, b: FileItem) => a.size - b.size
          : (a: FileItem, b: FileItem) => (a.updatedAt || a.createdAt) - (b.updatedAt || b.createdAt);
    return list.sort((a, b) => (sortDesc ? -cmp(a, b) : cmp(a, b)));
  }, [items, q, sortKey, sortDesc]);

  return (
    <div className="flex flex-col gap-4">
      <FileToolbar
        readOnly={readOnly}
        search={search}
        onSearchChange={setSearch}
        searchPlaceholder="搜索已加星标的文件…"
        sortKey={sortKey}
        onSortKeyChange={setSortKey}
        sortDesc={sortDesc}
        onSortDescChange={setSortDesc}
        viewMode={viewMode}
        onViewModeChange={setViewModePersist}
        showHelp
      />

      <FileList
        items={filtered}
        variant="starred"
        viewMode={viewMode}
        loading={loading}
        empty={
          <EmptyState
            icon={Star}
            title={q ? "没有匹配的文件" : "还没有加星标的文件"}
            description={q ? "换个关键词再试。" : "在文件菜单里选择「加星标」，这里会列出来。"}
          />
        }
        readOnly={readOnly}
        onDoubleClick={actions.handleDoubleClick}
        onAction={actions.handleAction}
        onToggleStar={actions.doStar}
        onBulkAction={actions.handleBulkAction}
        onMoveItems={actions.moveItems}
      />

      {actions.dialogs}
    </div>
  );
}
