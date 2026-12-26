// App shell (v0.14.0).
//
// Sidebar order: 文件, 最近使用, 已加星标, 回收站, 存储 — 文件
// is the landing page and Settings is NOT a menu item (it lives
// behind the gear button at the bottom of the sidebar, next to
// logout; the gear is highlighted on Settings and on the audit
// page). The storage bar above the user row links to 存储.
//
// Top bar: no page title. A large centered global search box
// (⌘K focuses it — it does NOT open the palette); the palette
// opens only from the terminal-icon button. Right side: palette,
// refresh, theme toggle.
//
// Mobile tabs: 文件 / 存储 / 更多. The More sheet keeps 最近使用,
// 已加星标, 回收站, 审计日志, 设置, theme toggle, logout, plus
// the storage bar.
import {
  AlertTriangle,
  Clock,
  Database,
  Ellipsis,
  FolderOpen,
  HardDrive,
  LogOut,
  Moon,
  RefreshCw,
  ScrollText,
  Settings,
  Star,
  Sun,
  Terminal,
  Trash2,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useRef, useState, type ReactNode } from "react";

import { CommandPalette } from "@/components/command-palette";
import { GlobalSearch } from "@/components/GlobalSearch";
import { CapacityBar } from "@/components/CapacityBar";
import { UploadTaskList } from "@/components/file-manager";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { fetchAuthMe, fetchQuota, getUsername } from "@/lib/api";
import { cn } from "@/lib/utils";
import { fmtSize } from "@/lib/utils";
import type { SearchResult } from "@/lib/types";
import { useTheme } from "@/lib/theme";

export type View = "files" | "recent" | "starred" | "trash" | "storage" | "search" | "audit" | "settings";

interface NavItem {
  view: View;
  label: string;
  icon: LucideIcon;
}

const SIDEBAR_NAV: NavItem[] = [
  { view: "files", label: "文件", icon: FolderOpen },
  { view: "recent", label: "最近使用", icon: Clock },
  { view: "starred", label: "已加星标", icon: Star },
  { view: "trash", label: "回收站", icon: Trash2 },
  { view: "storage", label: "存储", icon: HardDrive },
];

// Mobile bottom tab bar: 文件 / 存储 / 更多.
const TAB_NAV: NavItem[] = [
  { view: "files", label: "文件", icon: FolderOpen },
  { view: "storage", label: "存储", icon: HardDrive },
];

const MORE_NAV: NavItem[] = [
  { view: "recent", label: "最近使用", icon: Clock },
  { view: "starred", label: "已加星标", icon: Star },
  { view: "trash", label: "回收站", icon: Trash2 },
  { view: "audit", label: "审计日志", icon: ScrollText },
  { view: "settings", label: "设置", icon: Settings },
];

function StorageBar({ onNavigate }: { onNavigate: (v: View) => void }) {
  const [used, setUsed] = useState<number | null>(null);
  const [total, setTotal] = useState<number | null>(null);
  useEffect(() => {
    let cancelled = false;
    fetchQuota()
      .then((q) => {
        if (cancelled) return;
        setUsed((q.backends || []).reduce((s, b) => s + b.used_bytes, 0));
        setTotal((q.backends || []).reduce((s, b) => s + b.capacity_bytes, 0));
      })
      .catch(() => {
        // The bar stays empty on failure; the Storage page shows
        // the error.
      });
    return () => {
      cancelled = true;
    };
  }, []);
  const pct = total ? Math.min(100, ((used ?? 0) / total) * 100) : 0;
  return (
    <button
      type="button"
      onClick={() => onNavigate("storage")}
      className="flex w-full flex-col gap-1.5 rounded-lg px-3 py-2 text-left transition-colors hover:bg-accent"
      title="查看存储"
    >
      <span className="flex w-full items-baseline justify-between gap-2 text-xs">
        <span className="text-muted-foreground">
          已用 {used == null ? "—" : fmtSize(used)} / 总容量 {total == null ? "—" : fmtSize(total)}
        </span>
        <span className="font-medium tabular-nums">{total ? `${Math.round(pct)}%` : ""}</span>
      </span>
      <CapacityBar pct={pct} />
    </button>
  );
}

function SidebarContent({
  view,
  onNavigate,
  onLogout,
}: {
  view: View;
  onNavigate: (v: View) => void;
  onLogout: () => void;
}) {
  // v0.14.2: the sidebar shows who is signed in — the OAuth
  // identity for OAuth sessions, otherwise the account username.
  // /api/auth/me is the source; the last-login record in
  // localStorage is only the fallback when that call fails.
  const [username, setUsername] = useState(getUsername());
  useEffect(() => {
    let cancelled = false;
    fetchAuthMe()
      .then((me) => {
        if (cancelled) return;
        setUsername(me.method === "oauth" ? me.identity || me.username : me.username);
      })
      .catch(() => {
        // Keep the localStorage fallback.
      });
    return () => {
      cancelled = true;
    };
  }, []);
  const settingsActive = view === "settings" || view === "audit";
  return (
    <div className="flex h-full flex-col">
      <div className="flex items-center gap-2.5 px-4 pt-5 pb-2">
        <span className="flex size-9 items-center justify-center rounded-xl bg-primary text-primary-foreground shadow-sm">
          <Database className="size-5" />
        </span>
        <div className="leading-tight">
          <p className="text-[15px] font-semibold tracking-tight">FreePool</p>
          <p className="text-xs text-muted-foreground">存储池</p>
        </div>
      </div>
      <div className="flex-1 overflow-y-auto px-2 pt-3">
        <nav className="flex flex-col gap-0.5">
          {SIDEBAR_NAV.map((item) => {
            const Icon = item.icon;
            const active = view === item.view;
            return (
              <button
                key={item.view}
                onClick={() => onNavigate(item.view)}
                className={cn(
                  "flex items-center gap-2.5 rounded-lg px-3 py-2 text-sm transition-colors",
                  active
                    ? "bg-primary/10 font-medium text-primary"
                    : "text-muted-foreground hover:bg-accent hover:text-foreground",
                )}
              >
                <Icon className="size-4 shrink-0" />
                {item.label}
              </button>
            );
          })}
        </nav>
      </div>
      <div className="flex flex-col gap-1 border-t px-2 py-3">
        <StorageBar onNavigate={onNavigate} />
        <div className="flex items-center gap-2 px-1 pt-1">
          <span className="flex size-9 shrink-0 items-center justify-center rounded-full bg-primary/10 text-sm font-semibold text-primary">
            {username.slice(0, 1).toUpperCase()}
          </span>
          <span className="min-w-0 flex-1 truncate text-sm font-medium">{username}</span>
          <TooltipProvider>
            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon"
                  className={cn("size-9 shrink-0", settingsActive && "bg-primary/10 text-primary")}
                  onClick={() => onNavigate("settings")}
                  title="设置"
                  aria-label="设置"
                >
                  {/* lucide-react Settings is the GEAR icon. */}
                  <Settings className="size-4" />
                </Button>
              </TooltipTrigger>
              <TooltipContent>设置</TooltipContent>
            </Tooltip>
          </TooltipProvider>
          <Button
            variant="ghost"
            size="icon"
            className="size-9 shrink-0"
            onClick={onLogout}
            title="退出登录"
            aria-label="退出登录"
          >
            <LogOut className="size-4" />
          </Button>
        </div>
      </div>
    </div>
  );
}

export function AppShell({
  view,
  onNavigate,
  onRefresh,
  onLogout,
  onAddDevice,
  onUpload,
  onViewFiles,
  onSearchSubmit,
  onOpenSearchResult,
  readOnly,
  migrationLabel,
  children,
}: {
  view: View;
  onNavigate: (v: View) => void;
  onRefresh: () => void;
  onLogout: () => void;
  onAddDevice: () => void;
  onUpload: () => void;
  onViewFiles: (backend?: string) => void;
  onSearchSubmit: (q: string) => void;
  onOpenSearchResult: (r: SearchResult) => void;
  readOnly?: boolean;
  migrationLabel?: string;
  children: ReactNode;
}) {
  const { resolved, setTheme } = useTheme();
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [moreOpen, setMoreOpen] = useState(false);
  const searchRef = useRef<HTMLInputElement>(null);

  // ⌘K / Ctrl+K focuses the global search box (it does NOT open
  // the palette — that opens only from the terminal button).
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        searchRef.current?.focus();
        searchRef.current?.select();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const navigate = (v: View) => {
    onNavigate(v);
    setMoreOpen(false);
  };

  const inMore = MORE_NAV.some((i) => i.view === view);

  return (
    <div className="min-h-screen">
      {/* Desktop sidebar */}
      <aside className="fixed inset-y-0 left-0 z-40 hidden w-60 border-r bg-sidebar md:block">
        <SidebarContent view={view} onNavigate={navigate} onLogout={onLogout} />
      </aside>

      <div className="md:pl-60">
        <header className="sticky top-0 z-30 flex h-16 items-center gap-2 border-b bg-background/95 px-3 backdrop-blur supports-[backdrop-filter]:bg-background/60 sm:px-6">
          <GlobalSearch
            ref={searchRef}
            onSearchSubmit={onSearchSubmit}
            onOpenResult={onOpenSearchResult}
          />
          <div className="flex shrink-0 items-center gap-1">
            <Button variant="ghost" size="icon" onClick={() => setPaletteOpen(true)} title="命令面板">
              <Terminal className="size-4" />
              <span className="sr-only">命令面板</span>
            </Button>
            <Button variant="ghost" size="icon" onClick={onRefresh} title="刷新">
              <RefreshCw className="size-4" />
              <span className="sr-only">刷新</span>
            </Button>
            <Button
              variant="ghost"
              size="icon"
              onClick={() => setTheme(resolved === "dark" ? "light" : "dark")}
              title={resolved === "dark" ? "切换到浅色" : "切换到深色"}
            >
              {resolved === "dark" ? <Sun className="size-4" /> : <Moon className="size-4" />}
              <span className="sr-only">切换主题</span>
            </Button>
          </div>
        </header>
        {/* v0.8.0: a migration is running — the whole UI is read-only
            until it finishes. Shown on every page. */}
        {readOnly && (
          <div className="flex items-center gap-2 border-b bg-amber-500/10 px-3 py-2 text-sm text-amber-800 dark:text-amber-200 sm:px-6">
            <AlertTriangle className="size-4 shrink-0" />
            <span>
              迁移进行中{migrationLabel ? `（${migrationLabel}）` : ""}，当前为只读模式，写操作已暂停。
            </span>
          </div>
        )}
        {/* key={view} replays the mount animation on navigation. */}
        <main key={view} className="page-in mx-auto w-full max-w-6xl px-3 pt-6 pb-24 sm:px-6 md:pb-10">
          {children}
        </main>
      </div>

      {/* Mobile bottom tab bar */}
      <nav className="fixed inset-x-0 bottom-0 z-40 border-t bg-background/95 backdrop-blur supports-[backdrop-filter]:bg-background/80 md:hidden">
        <div className="grid grid-cols-3">
          {TAB_NAV.map((item) => {
            const Icon = item.icon;
            const active = view === item.view;
            return (
              <button
                key={item.view}
                onClick={() => navigate(item.view)}
                className={cn(
                  "flex flex-col items-center gap-0.5 py-2 text-[11px] transition-colors",
                  active ? "font-medium text-primary" : "text-muted-foreground hover:text-foreground",
                )}
              >
                <Icon className="size-5" />
                {item.label}
              </button>
            );
          })}
          <button
            onClick={() => setMoreOpen(true)}
            className={cn(
              "flex flex-col items-center gap-0.5 py-2 text-[11px] transition-colors",
              inMore ? "font-medium text-primary" : "text-muted-foreground hover:text-foreground",
            )}
          >
            <Ellipsis className="size-5" />
            更多
          </button>
        </div>
      </nav>

      {/* "More" sheet: the views that don't fit the tab bar */}
      <Sheet open={moreOpen} onOpenChange={setMoreOpen}>
        <SheetContent side="bottom" className="rounded-t-2xl px-2 pb-8">
          <SheetHeader className="sr-only">
            <SheetTitle>更多</SheetTitle>
          </SheetHeader>
          <div className="px-2 pt-2">
            <StorageBar onNavigate={navigate} />
          </div>
          <nav className="flex flex-col gap-0.5 pt-2">
            {MORE_NAV.map((item) => {
              const Icon = item.icon;
              const active = view === item.view;
              return (
                <button
                  key={item.view}
                  onClick={() => navigate(item.view)}
                  className={cn(
                    "flex items-center gap-3 rounded-lg px-3 py-3 text-sm transition-colors",
                    active
                      ? "bg-primary/10 font-medium text-primary"
                      : "text-foreground hover:bg-accent",
                  )}
                >
                  <Icon className="size-4 shrink-0 text-muted-foreground" />
                  {item.label}
                </button>
              );
            })}
            <button
              onClick={() => {
                setTheme(resolved === "dark" ? "light" : "dark");
                setMoreOpen(false);
              }}
              className="flex items-center gap-3 rounded-lg px-3 py-3 text-sm text-foreground transition-colors hover:bg-accent"
            >
              {resolved === "dark" ? (
                <Sun className="size-4 shrink-0 text-muted-foreground" />
              ) : (
                <Moon className="size-4 shrink-0 text-muted-foreground" />
              )}
              {resolved === "dark" ? "切换到浅色" : "切换到深色"}
            </button>
            <button
              onClick={onLogout}
              className="flex items-center gap-3 rounded-lg px-3 py-3 text-sm text-destructive transition-colors hover:bg-accent"
            >
              <LogOut className="size-4 shrink-0" />
              退出登录
            </button>
          </nav>
        </SheetContent>
      </Sheet>

      <CommandPalette
        open={paletteOpen}
        onOpenChange={setPaletteOpen}
        onNavigate={navigate}
        onAddDevice={onAddDevice}
        onUpload={onUpload}
        onRefresh={onRefresh}
        onViewFiles={onViewFiles}
      />

      <UploadTaskList readOnly={readOnly} />
    </div>
  );
}
