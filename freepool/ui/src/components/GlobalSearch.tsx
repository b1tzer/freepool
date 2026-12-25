// Global search (v0.14.0): the large centered box in the top
// bar. Searches all backends and folders through
// GET /api/files/search?q=.
//
// - Empty input, focused: the 最近使用前 6 项.
// - Typed input: up to 8 results, each with path / backend / size.
// - Enter: the search results page.
// - Click a result: files open their containing folder with the
//   item selected; folders open directly.
// - ⌘K / Ctrl+K focuses this box (it does NOT open the palette).
import { Clock, File as FileIcon, Folder as FolderIcon, Search } from "lucide-react";
import { forwardRef, useCallback, useEffect, useRef, useState } from "react";

import { searchFiles } from "@/lib/api";
import type { SearchResult } from "@/lib/types";
import { fmtSize, fmtTime } from "@/lib/utils";

export const GlobalSearch = forwardRef<
  HTMLInputElement,
  {
    onSearchSubmit: (q: string) => void;
    onOpenResult: (r: SearchResult) => void;
  }
>(function GlobalSearch({ onSearchSubmit, onOpenResult }, ref) {
  const [value, setValue] = useState("");
  const [open, setOpen] = useState(false);
  const [results, setResults] = useState<SearchResult[]>([]);
  const [recent, setRecent] = useState<SearchResult[]>([]);
  const [loading, setLoading] = useState(false);
  const boxRef = useRef<HTMLDivElement>(null);
  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const queryRef = useRef("");

  const loadRecent = useCallback(async () => {
    try {
      const d = await searchFiles("");
      setRecent((d.results || []).slice(0, 6));
    } catch {
      setRecent([]);
    }
  }, []);

  // Click-outside closes the dropdown.
  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (boxRef.current && !boxRef.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, []);

  const onChange = (v: string) => {
    setValue(v);
    queryRef.current = v;
    if (debounceRef.current) clearTimeout(debounceRef.current);
    const q = v.trim();
    if (!q) {
      setResults([]);
      return;
    }
    setLoading(true);
    debounceRef.current = setTimeout(async () => {
      try {
        const d = await searchFiles(q);
        if (queryRef.current.trim() !== q) return;
        setResults((d.results || []).slice(0, 8));
      } catch {
        if (queryRef.current.trim() === q) setResults([]);
      } finally {
        if (queryRef.current.trim() === q) setLoading(false);
      }
    }, 300);
  };

  const submit = () => {
    const q = value.trim();
    if (!q) return;
    setOpen(false);
    onSearchSubmit(q);
  };

  const typed = value.trim().length > 0;
  const shown = typed ? results : recent;

  return (
    <div ref={boxRef} className="relative mx-auto w-full max-w-[800px] flex-1">
      <div className="flex h-10 items-center gap-2 rounded-lg border bg-muted/50 px-3 transition-colors focus-within:border-primary/50 focus-within:bg-background md:h-[50px] md:px-4">
        <Search className="size-4 shrink-0 text-muted-foreground md:size-5" />
        <input
          ref={ref}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          onFocus={() => {
            setOpen(true);
            if (!typed) void loadRecent();
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              submit();
            } else if (e.key === "Escape") {
              setOpen(false);
            }
          }}
          placeholder="搜索全部文件…"
          aria-label="搜索全部文件"
          className="h-full w-full bg-transparent text-sm outline-none placeholder:text-muted-foreground md:text-base"
        />
        <kbd className="hidden shrink-0 rounded border bg-background px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground md:inline">
          ⌘K
        </kbd>
      </div>
      {open && (
        <div className="absolute inset-x-0 top-full z-50 mt-2 overflow-hidden rounded-xl border bg-popover text-popover-foreground shadow-lg">
          {!typed && (
            <p className="flex items-center gap-1.5 border-b px-3 py-2 text-xs text-muted-foreground">
              <Clock className="size-3.5" />
              最近使用
            </p>
          )}
          {typed && loading && <p className="px-3 py-3 text-sm text-muted-foreground">搜索中…</p>}
          {shown.length === 0 && !loading && (
            <p className="px-3 py-3 text-sm text-muted-foreground">
              {typed ? "没有匹配的文件" : "暂无最近使用的文件"}
            </p>
          )}
          {shown.map((r) => {
            const Icon = r.type === "folder" ? FolderIcon : FileIcon;
            return (
              <button
                key={`${r.type}-${r.id}`}
                type="button"
                onClick={() => {
                  setOpen(false);
                  onOpenResult(r);
                }}
                className="flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm transition-colors hover:bg-accent"
              >
                <Icon className="size-4 shrink-0 text-muted-foreground" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium">{r.name}</span>
                  <span className="block truncate text-xs text-muted-foreground">
                    {r.path || (r.folder_id ? "文件夹" : "根目录")}
                    {r.backend ? ` · ${r.backend}` : ""}
                  </span>
                </span>
                <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
                  {r.type === "folder" ? fmtSize(r.size) : fmtSize(r.size)}
                </span>
                <span className="hidden shrink-0 text-xs text-muted-foreground tabular-nums sm:inline">
                  {r.updated_at ? fmtTime(r.updated_at) : ""}
                </span>
              </button>
            );
          })}
          {typed && shown.length > 0 && (
            <button
              type="button"
              onClick={submit}
              className="w-full border-t px-3 py-2 text-left text-xs text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
            >
              查看全部搜索结果 ↵
            </button>
          )}
        </div>
      )}
    </div>
  );
});
