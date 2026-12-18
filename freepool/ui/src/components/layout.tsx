import {
  Database,
  FolderOpen,
  HardDrive,
  LayoutDashboard,
  LogOut,
  Menu,
  Moon,
  RefreshCw,
  ScrollText,
  Settings,
  Sun,
  Trash2,
  type LucideIcon,
} from "lucide-react";
import { useState, type ReactNode } from "react";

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
      <p className="px-3 pt-4 pb-1 text-xs font-medium text-muted-foreground">{title}</p>
      <nav className="flex flex-col gap-0.5">
        {items.map((item) => {
          const Icon = item.icon;
          const active = view === item.view;
          return (
            <button
              key={item.view}
              onClick={() => onNavigate(item.view)}
              className={cn(
                "flex items-center gap-2.5 rounded-md px-3 py-2 text-sm transition-colors",
                active
                  ? "bg-accent font-medium text-accent-foreground"
                  : "text-muted-foreground hover:bg-accent/60 hover:text-foreground",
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
      <div className="flex items-center gap-2.5 px-4 pt-5 pb-3">
        <span className="flex size-9 items-center justify-center rounded-lg bg-primary text-primary-foreground">
          <Database className="size-5" />
        </span>
        <div className="leading-tight">
          <p className="text-[15px] font-semibold">FreePool</p>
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
  lastUpdated,
  readOnly,
  migrationLabel,
  children,
}: {
  view: View;
  onNavigate: (v: View) => void;
  onRefresh: () => void;
  onLogout: () => void;
  lastUpdated: Date | null;
  readOnly?: boolean;
  migrationLabel?: string;
  children: ReactNode;
}) {
  const { resolved, setTheme } = useTheme();
  const [sheetOpen, setSheetOpen] = useState(false);
  const meta = VIEW_META[view];

  const navigate = (v: View) => {
    onNavigate(v);
    setSheetOpen(false);
  };

  return (
    <div className="min-h-screen">
      {/* Desktop sidebar */}
      <aside className="fixed inset-y-0 left-0 z-40 hidden w-64 border-r bg-sidebar md:block">
        <SidebarContent view={view} onNavigate={navigate} />
      </aside>

      {/* Mobile sidebar */}
      <Sheet open={sheetOpen} onOpenChange={setSheetOpen}>
        <SheetContent side="left" className="w-64 p-0">
          <SheetHeader className="sr-only">
            <SheetTitle>导航</SheetTitle>
          </SheetHeader>
          <SidebarContent view={view} onNavigate={navigate} />
        </SheetContent>
      </Sheet>

      <div className="md:pl-64">
        <header className="sticky top-0 z-30 flex h-14 items-center gap-2 border-b bg-background/95 px-3 backdrop-blur supports-[backdrop-filter]:bg-background/60 sm:px-6">
          {/* Plain button: the Sheet is controlled via sheetOpen, so it
              must NOT be a SheetTrigger — a trigger outside <Sheet>
              throws "`DialogTrigger` must be used within `Dialog`" and
              unmounts the whole app (v0.7.0 blank-page bug). */}
          <Button variant="ghost" size="icon" className="md:hidden" onClick={() => setSheetOpen(true)}>
            <Menu className="size-5" />
            <span className="sr-only">打开导航</span>
          </Button>
          <div className="min-w-0 flex-1">
            <h1 className="truncate text-base font-semibold leading-tight">{meta.title}</h1>
            <p className="hidden truncate text-xs text-muted-foreground sm:block">{meta.subtitle}</p>
          </div>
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
          <Button variant="ghost" size="icon" onClick={onLogout} title="退出登录">
            <LogOut className="size-4" />
            <span className="sr-only">退出登录</span>
          </Button>
        </header>
        {/* v0.8.0: a migration is running — the whole UI is read-only
            until it finishes. Shown on every page. */}
        {readOnly && (
          <div className="border-b bg-amber-100 px-3 py-2 text-sm text-amber-900 dark:bg-amber-950 dark:text-amber-200 sm:px-6">
            迁移进行中{migrationLabel ? `（${migrationLabel}）` : ""}，当前为只读模式：上传、删除等写操作已暂停，迁移完成后自动恢复。
          </div>
        )}
        <main className="mx-auto w-full max-w-5xl px-3 py-6 sm:px-6">{children}</main>
      </div>
    </div>
  );
}
