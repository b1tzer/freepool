// 最近使用 (v0.14.0): files and folders ordered by updated_at,
// grouped by 今天 / 昨天 / 本周 / 更早. Same unified file
// manager as Files — same list/grid views, menus and
// interactions. Source: GET /api/files/search with an empty q
// (recent first); if the endpoint is unavailable the page renders
// its empty state.
import { Clock } from "lucide-react";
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

export function groupLabel(ts: number): string {
  const now = new Date();
  const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() / 1000;
  // Calendar-day difference: compare the local midnight of the
  // item's day, not the raw 24 h distance — otherwise a file from
  // yesterday evening (e.g. 23:30, checked at 00:30) is under
  // 24 h away and wrongly lands in "今天".
  const d = new Date(ts * 1000);
  const startOfDayTs = new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime() / 1000;
  // Math.round (not floor): across a DST change two local midnights
  // can be 23 h or 25 h apart, still exactly one calendar day.
  const diffDays = Math.round((startOfToday - startOfDayTs) / 86400);
  if (diffDays <= 0) return "今天";
  if (diffDays === 1) return "昨天";
  if (diffDays <= 6) return "本周";
  return "更早";
}

const GROUP_ORDER = ["今天", "昨天", "本周", "更早"];

export function RecentPage({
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
  const [sortKey, setSortKey] = useState<FileSortKey>("time");
  const [sortDesc, setSortDesc] = useState(true);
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
      const d = await searchFiles("");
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

  const groups = useMemo(() => {
    const map = new Map<string, FileItem[]>();
    for (const it of filtered) {
      const g = groupLabel(it.updatedAt || it.createdAt);
      const arr = map.get(g) || [];
      arr.push(it);
      map.set(g, arr);
    }
    return GROUP_ORDER.filter((g) => map.has(g)).map((g) => ({ label: g, items: map.get(g)! }));
  }, [filtered]);

  return (
    <div className="flex flex-col gap-4">
      <FileToolbar
        readOnly={readOnly}
        search={search}
        onSearchChange={setSearch}
        searchPlaceholder="搜索最近使用的文件…"
        sortKey={sortKey}
        onSortKeyChange={setSortKey}
        sortDesc={sortDesc}
        onSortDescChange={setSortDesc}
        viewMode={viewMode}
        onViewModeChange={setViewModePersist}
        showHelp
      />

      {groups.length === 0 && !loading ? (
        <EmptyState
          icon={Clock}
          title={q ? "没有匹配的文件" : "暂无最近使用的文件"}
          description={q ? "换个关键词再试。" : "打开或上传文件后，这里会列出最近使用的内容。"}
        />
      ) : (
        groups.map((g) => (
          <div key={g.label} className="flex flex-col gap-2">
            <p className="px-1 text-sm font-medium text-muted-foreground">{g.label}</p>
            <FileList
              items={g.items}
              variant="recent"
              timeFormat="relative"
              viewMode={viewMode}
              loading={loading}
              empty={
                <EmptyState icon={Clock} title="暂无内容" description="这个分组里没有文件。" />
              }
              readOnly={readOnly}
              onDoubleClick={actions.handleDoubleClick}
              onAction={actions.handleAction}
              onToggleStar={actions.doStar}
              onBulkAction={actions.handleBulkAction}
              onMoveItems={actions.moveItems}
            />
          </div>
        ))
      )}

      {actions.dialogs}
    </div>
  );
}
