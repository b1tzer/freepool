// ⌘K command palette (v0.9.0, v0.14.0): navigation + common
// actions, no new dependency — a controlled Dialog. It opens
// ONLY from the terminal-icon button in the top bar; ⌘K now
// focuses the global search box instead.
import {
  ArrowUpToLine,
  Clock,
  FileSearch,
  FolderOpen,
  HardDrive,
  Moon,
  Plus,
  RefreshCw,
  ScrollText,
  Settings,
  Star,
  Sun,
  Trash2,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useMemo, useState } from "react";

import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import { cn } from "@/lib/utils";
import { fetchBackends } from "@/lib/api";
import { useTheme } from "@/lib/theme";
import type { View } from "@/components/layout";

interface PaletteItem {
  id: string;
  label: string;
  hint?: string;
  keywords: string;
  icon: LucideIcon;
  run: () => void;
}

export function CommandPalette({
  open,
  onOpenChange,
  onNavigate,
  onAddDevice,
  onUpload,
  onRefresh,
  onViewFiles,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onNavigate: (v: View) => void;
  onAddDevice: () => void;
  onUpload: () => void;
  onRefresh: () => void;
  onViewFiles: (backend: string) => void;
}) {
  const { resolved, setTheme } = useTheme();
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState(0);
  const [backendNames, setBackendNames] = useState<string[]>([]);

  // Per-backend entries need the backend list; load it when the
  // palette opens.
  useEffect(() => {
    if (!open) return;
    fetchBackends()
      .then((d) => setBackendNames((d.backends || []).map((b) => b.name)))
      .catch(() => setBackendNames([]));
  }, [open ]);

  const items: PaletteItem[] = useMemo(
    () => [
      {
        id: "nav-files",
        label: "前往文件",
        keywords: "文件 files folder browse",
        icon: FolderOpen,
        run: () => onNavigate("files"),
      },
      {
        id: "nav-recent",
        label: "前往最近使用",
        keywords: "最近使用 recent history",
        icon: Clock,
        run: () => onNavigate("recent"),
      },
      {
        id: "nav-starred",
        label: "前往已加星标",
        keywords: "已加星标 starred favorite star",
        icon: Star,
        run: () => onNavigate("starred"),
      },
      {
        id: "nav-trash",
        label: "前往回收站",
        keywords: "回收站 trash recycle deleted",
        icon: Trash2,
        run: () => onNavigate("trash"),
      },
      {
        id: "nav-storage",
        label: "前往存储",
        keywords: "存储 storage backend capacity",
        icon: HardDrive,
        run: () => onNavigate("storage"),
      },
      {
        id: "nav-audit",
        label: "前往审计日志",
        keywords: "审计日志 audit log history",
        icon: ScrollText,
        run: () => onNavigate("audit"),
      },
      {
        id: "nav-settings",
        label: "前往设置",
        keywords: "设置 settings config webdav",
        icon: Settings,
        run: () => onNavigate("settings"),
      },
      ...backendNames.map((name) => ({
        id: `backend-${name}`,
        label: `查看文件：${name}`,
        keywords: `查看文件 ${name} backend`,
        icon: HardDrive,
        run: () => onViewFiles(name),
      })),
      {
        id: "act-add-device",
        label: "添加设备",
        hint: "服务器 / S3",
        keywords: "添加设备 add device server s3",
        icon: Plus,
        run: onAddDevice,
      },
      {
        id: "act-upload",
        label: "上传文件",
        hint: "去文件页选择",
        keywords: "上传 upload file",
        icon: ArrowUpToLine,
        run: onUpload,
      },
      {
        id: "act-refresh",
        label: "刷新当前页",
        keywords: "刷新 refresh reload",
        icon: RefreshCw,
        run: onRefresh,
      },
      {
        id: "act-theme",
        label: resolved === "dark" ? "切换到浅色" : "切换到深色",
        keywords: "主题 theme dark light",
        icon: resolved === "dark" ? Sun : Moon,
        run: () => setTheme(resolved === "dark" ? "light" : "dark"),
      },
    ],
    [onNavigate, onAddDevice, onUpload, onRefresh, onViewFiles, backendNames, resolved, setTheme],
  );

  const q = query.trim().toLowerCase();
  const filtered = useMemo(
    () =>
      q
        ? items.filter((it) => it.label.toLowerCase().includes(q) || it.keywords.includes(q))
        : items,
    [items, q],
  );

  // Reset on open; keep the selection in range as the list filters.
  useEffect(() => {
    if (open) {
      setQuery("");
      setSelected(0);
    }
  }, [open ]);
  useEffect(() => {
    setSelected((s) => Math.min(s, Math.max(0, filtered.length - 1)));
  }, [filtered.length]);

  const runItem = (it: PaletteItem) => {
    onOpenChange(false);
    it.run();
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-0 overflow-hidden p-0 sm:max-w-md [&>button]:hidden">
        <DialogTitle className="sr-only">快速命令</DialogTitle>
        <DialogDescription className="sr-only">搜索页面和操作，上下键选择，回车执行</DialogDescription>
        <div className="flex items-center gap-2 border-b px-4">
          <FileSearch className="size-4 shrink-0 text-muted-foreground" />
          <input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "ArrowDown") {
                e.preventDefault();
                setSelected((s) => Math.min(s + 1, filtered.length - 1));
              } else if (e.key === "ArrowUp") {
                e.preventDefault();
                setSelected((s) => Math.max(s - 1, 0));
              } else if (e.key === "Enter") {
                e.preventDefault();
                const it = filtered[selected];
                if (it) runItem(it);
              }
            }}
            placeholder="搜索页面和操作…"
            autoFocus
            className="h-12 w-full bg-transparent text-sm outline-none placeholder:text-muted-foreground"
          />
          <kbd className="rounded border bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
            ESC
          </kbd>
        </div>
        <div className="max-h-80 overflow-y-auto p-1.5">
          {filtered.length === 0 ? (
            <p className="px-3 py-8 text-center text-sm text-muted-foreground">没有匹配的命令</p>
          ) : (
            filtered.map((it, i) => {
              const Icon = it.icon;
              const active = i === selected;
              return (
                <button
                  key={it.id}
                  onMouseEnter={() => setSelected(i)}
                  onClick={() => runItem(it)}
                  className={cn(
                    "flex w-full items-center gap-3 rounded-md px-3 py-2 text-left text-sm transition-colors",
                    active ? "bg-accent text-accent-foreground" : "text-foreground",
                  )}
                >
                  <Icon className="size-4 shrink-0 text-muted-foreground" />
                  <span className="flex-1">{it.label}</span>
                  {it.hint && <span className="text-xs text-muted-foreground">{it.hint}</span>}
                </button>
              );
            })
          )}
        </div>
        <div className="flex items-center gap-3 border-t px-4 py-2 text-[11px] text-muted-foreground">
          <span>↑↓ 选择</span>
          <span>↵ 执行</span>
          <span className="ml-auto">⌘K 聚焦搜索</span>
        </div>
      </DialogContent>
    </Dialog>
  );
}
