import {
  AlertTriangle,
  Database,
  Ellipsis,
  FolderOpen,
  HardDrive,
  LayoutDashboard,
  LogOut,
  Moon,
  RefreshCw,
  ScrollText,
  Search,
  Settings,
  Sun,
  Trash2,
  type LucideIcon,
} from "lucide-react";
import { useEffect, useState, type ReactNode } from "react";

import { CommandPalette } from "@/components/command-palette";
import { Button } from "@/components/ui/button";
import { Separator } from "@/components/ui/separator";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { cn } from "@/lib/utils";
import { useTheme } from "@/lib/theme";

export type View = "dashboard" | "devices" | "files" | "trash" | "audit" | "settings";

export const VIEW_META: Record<View, { title: string; subtitle: string }> = {
  dashboard: { title: "概览", subtitle: "存储容量与接入设备状态" },
  devices: { title: "设备", subtitle: "后端节点与 S3 存储的管理、迁移" },
  files: { title: "文件", subtitle: "浏览、上传与管理文件" },
  trash: { title: "回收站", subtitle: "删除的文件在这里保留一段时间" },
  audit: { title: "审计日志", subtitle: "上传、删除、恢复与对账记录" },
  settings: { title: "设置", subtitle: "登录、存储策略与 WebDAV" },
};

interface NavItem {
  view: View;
  label: string;
  icon: LucideIcon;
}

const STORAGE_NAV: NavItem[] = [
  { view: "dashboard", label: "概览", icon: LayoutDashboard },
  { view: "devices", label: "设备", icon: HardDrive },
  { view: "files", label: "文件", icon: FolderOpen },
  { view: "trash", label: "回收站", icon: Trash2 },
];

const SYSTEM_NAV: NavItem[] = [
  { view: "audit", label: "审计日志", icon: ScrollText },
  { view: "settings", label: "设置", icon: Settings },
];

// Mobile bottom tab bar: the three main sections plus a "More" tab
// that opens a sheet with the rest. One tap away — the drawer this
// replaces hid Devices behind a hamburger and caused the v0.8.1
// discoverability problem.
const TAB_NAV: NavItem[] = [
  { view: "dashboard", label: "概览", icon: LayoutDashboard },
  { view: "files", label: "文件", icon: FolderOpen },
  { view: "devices", label: "设备", icon: HardDrive },
];

const MORE_NAV: NavItem[] = [
  { view: "trash", label: "回收站", icon: Trash2 },
  { view: "audit", label: "审计日志", icon: ScrollText },
  { view: "settings", label: "设置", icon: Settings },
];

function NavSection({
  title,
  items,
  view,
  onNavigate,
}: {
  title: string;
  items: NavItem[];
  view: View;
  onNavigate: (v: View) => void;
}) {
  return (
    <div>
      <p className="px-3 pt-5 pb-1.5 text-[11px] font-semibold tracking-wider text-muted-foreground uppercase">
        {title}
      </p>
      <nav className="flex flex-col gap-0.5">
        {items.map((item) => {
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
  );
}

function SidebarContent({ view, onNavigate }: { view: View; onNavigate: (v: View) => void }) {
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
      <div className="flex-1 overflow-y-auto px-2">
        <NavSection title="存储" items={STORAGE_NAV} view={view} onNavigate={onNavigate} />
        <NavSection title="系统" items={SYSTEM_NAV} view={view} onNavigate={onNavigate} />
      </div>
      <div className="px-4 py-3">
        <Separator className="mb-3" />
        <p className="text-xs leading-relaxed text-muted-foreground">
          文件直传到存储后端，不经过本站服务器 · 小文件先装 U3，大文件进本地盘
        </p>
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
  lastUpdated,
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
  lastUpdated: Date | null;
  readOnly?: boolean;
  migrationLabel?: string;
  children: ReactNode;
}) {
  const { resolved, setTheme } = useTheme();
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [moreOpen, setMoreOpen] = useState(false);
  const meta = VIEW_META[view];

  // ⌘K / Ctrl+K opens the command palette from anywhere.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setPaletteOpen((o) => !o);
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
        <SidebarContent view={view} onNavigate={navigate} />
      </aside>

      <div className="md:pl-60">
        <header className="sticky top-0 z-30 flex h-14 items-center gap-2 border-b bg-background/95 px-3 backdrop-blur supports-[backdrop-filter]:bg-background/60 sm:px-6">
          <div className="min-w-0 flex-1">
            <h1 className="truncate text-base font-semibold leading-tight">{meta.title}</h1>
            <p className="hidden truncate text-xs text-muted-foreground sm:block">{meta.subtitle}</p>
          </div>
          {/* Command palette trigger */}
          <button
            onClick={() => setPaletteOpen(true)}
            className="flex h-9 items-center gap-2 rounded-lg border bg-muted/50 px-3 text-sm text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
          >
            <Search className="size-4" />
            <span className="hidden sm:inline">搜索或执行命令…</span>
            <kbd className="hidden rounded border bg-background px-1.5 py-0.5 text-[10px] font-medium md:inline">
              ⌘K
            </kbd>
          </button>
          {lastUpdated && (
            <span className="hidden text-xs text-muted-foreground lg:inline">
              已更新 {lastUpdated.toLocaleTimeString()}
            </span>
          )}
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
          <Button variant="ghost" size="icon" onClick={onLogout} title="退出登录" className="hidden md:inline-flex">
            <LogOut className="size-4" />
            <span className="sr-only">退出登录</span>
          </Button>
        </header>
        {/* v0.8.0: a migration is running — the whole UI is read-only
            until it finishes. Shown on every page. */}
        {readOnly && (
          <div className="flex items-center gap-2 border-b bg-amber-500/10 px-3 py-2 text-sm text-amber-800 dark:text-amber-200 sm:px-6">
            <AlertTriangle className="size-4 shrink-0" />
            <span>
              迁移进行中{migrationLabel ? `（${migrationLabel}）` : ""}，当前为只读模式：上传、删除等写操作已暂停，迁移完成后自动恢复。
            </span>
          </div>
        )}
        {/* key={view} replays the mount animation on navigation. */}
        <main key={view} className="page-in mx-auto w-full max-w-6xl px-3 pt-6 pb-24 sm:px-6 md:pb-10">
          {children}
        </main>
      </div>

      {/* Mobile bottom tab bar (replaces the drawer nav) */}
      <nav className="fixed inset-x-0 bottom-0 z-40 border-t bg-background/95 backdrop-blur supports-[backdrop-filter]:bg-background/80 md:hidden">
        <div className="grid grid-cols-4">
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
          {/* Plain button: the Sheet below is controlled via moreOpen,
              so it must NOT be a SheetTrigger — a trigger outside its
              provider throws and unmounts the whole app (v0.7.0). */}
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
      />
    </div>
  );
}
