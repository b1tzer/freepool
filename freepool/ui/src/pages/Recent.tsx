// 最近使用 (v0.14.0): files and folders ordered by updated_at,
// grouped by 今天 / 昨天 / 本周 / 更早. Same unified file
// manager as Files — same list/grid views, menus and
// interactions. Source: GET /api/files/search with an empty q
// (recent first); if the endpoint is unavailable the page renders
// its empty state.
import { Clock } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import {
  EmptyState,
  FileList,
  FileSelectionBar,
  FileToolbar,
  fileItemFromSearch,
  type FileItem,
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
  const [viewMode, setViewMode] = useState<"list" | "grid">(() => {
    try {
      return localStorage.getItem("freepool-files-view") === "grid" ? "grid" : "list";
    } catch {
      return "list";
    }
  });

  // Selection (Option B): each date group renders its own
  // FileList with its own selection, and this page swaps the
  // single toolbar above the groups for the selection bar while
  // anything is selected. 取消选择 bumps the nonce and every
  // FileList clears its set.
  const [selection, setSelection] = useState<FileItem[]>([]);
  const [clearSelectionNonce, setClearSelectionNonce] = useState(0);
  const groupSelectionsRef = useRef(new Map<string, FileItem[]>());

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

  // The list is inherently ordered by recency: most recent first,
  // always. There is no sort control on this page.
  const filtered = useMemo(() => {
    const list = [...items];
    return list.sort(
      (a, b) => (b.updatedAt || b.createdAt) - (a.updatedAt || a.createdAt),
    );
  }, [items]);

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

  // Merge the per-group selections into one, in group order,
  // dropping items that are no longer in the list (a group that
  // unmounts after a move/delete cannot report its own cleanup,
  // so the live filter is what keeps the count honest).
  const handleGroupSelection = useCallback(
    (label: string) => (groupItems: FileItem[]) => {
      const m = groupSelectionsRef.current;
      if (groupItems.length === 0) m.delete(label);
      else m.set(label, groupItems);
      const live = new Set(items.map((i) => i.id));
      const merged: FileItem[] = [];
      for (const g of groups) {
        const arr = m.get(g.label);
        if (!arr) continue;
        for (const it of arr) {
          if (live.has(it.id)) merged.push(it);
        }
      }
      setSelection(merged);
    },
    [groups, items],
  );

  // Drop per-group selections whose group no longer exists, so a
  // stale entry cannot resurrect a selection if the same items
  // come back in a later reload.
  useEffect(() => {
    const m = groupSelectionsRef.current;
    const liveGroups = new Set(groups.map((g) => g.label));
    for (const label of [...m.keys()]) {
      if (!liveGroups.has(label)) m.delete(label);
    }
  }, [groups]);

  return (
    <div className="flex flex-col gap-4">
      {selection.length > 0 ? (
        <FileSelectionBar
          items={selection}
          variant="recent"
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

      {groups.length === 0 && !loading ? (
        <EmptyState
          icon={Clock}
          title="暂无最近使用的文件"
          description="打开或上传文件后，这里会列出最近使用的内容。"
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
              onMoveItems={actions.moveItems}
              onSelectionChange={handleGroupSelection(g.label)}
              clearSelectionNonce={clearSelectionNonce}
            />
          </div>
        ))
      )}

      {actions.dialogs}
    </div>
  );
}
