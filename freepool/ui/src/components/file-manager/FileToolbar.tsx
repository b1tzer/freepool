// One toolbar for every file surface. Each surface renders the
// subset it needs, grouped left to right so Files, 最近使用,
// 已加星标, search results and Trash read as one product:
// left — actions (upload, new folder, extra); middle — search;
// right (pushed to the far right) — view settings: backend
// scope, help (?), and the view toggle last. Sections a surface
// doesn't need are simply not passed.
//
// Sorting is NOT a toolbar section: it lives in the list-view
// column headers (FileList), so the toolbar carries no sort
// control at all.
//
// Backend scope is a single dropdown (not flat pills): the button
// is 158px wide and shows the current scope, default 全部.
//
// Swap animation (Option B): this bar and FileSelectionBar both
// carry the same enter animation on their root div — fade in and
// slide down 4px over 200ms, ease-out, motion-safe — so the
// toolbar swap animates in both directions when the page swaps
// one bar for the other on mount. Same height/row layout, so the
// swap never shifts the list below it.
import {
  Check,
  ChevronDown,
  Cloud,
  FolderPlus,
  LayoutGrid,
  List,
  Search,
  Server,
  Upload,
} from "lucide-react";
import type { ReactNode } from "react";

import { RoButton } from "@/components/read-only";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";
import { fmtSize } from "@/lib/utils";
import { HelpButton } from "./HelpPopover";

export interface ScopeBackend {
  name: string;
  kind: "disk" | "s3";
  usedBytes: number;
  capacityBytes: number;
  writeAllowed: boolean;
}

export function FileToolbar({
  readOnly,
  uploadLabel,
  onUploadClick,
  onNewFolder,
  backends,
  scope,
  onScopeChange,
  search,
  onSearchChange,
  searchPlaceholder,
  viewMode,
  onViewModeChange,
  showHelp,
  hint,
  extra,
}: {
  readOnly?: boolean;
  uploadLabel?: string;
  onUploadClick?: () => void;
  onNewFolder?: () => void;
  backends?: ScopeBackend[];
  scope?: string;
  onScopeChange?: (scope: string) => void;
  search?: string;
  onSearchChange?: (v: string) => void;
  searchPlaceholder?: string;
  viewMode?: "list" | "grid";
  onViewModeChange?: (m: "list" | "grid") => void;
  showHelp?: boolean;
  hint?: string;
  extra?: ReactNode;
}) {
  const scopeLabel = scope ? (backends?.find((b) => b.name === scope)?.name ?? scope) : "全部";
  return (
    <div className="flex flex-wrap items-center gap-2 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-top-1 motion-safe:duration-200 motion-safe:ease-out">
      {onUploadClick && (
        <RoButton readOnly={readOnly}>
          <Button disabled={readOnly} onClick={onUploadClick}>
            <Upload className="size-4" />
            {uploadLabel || "上传文件"}
          </Button>
        </RoButton>
      )}
      {onNewFolder && (
        <RoButton readOnly={readOnly}>
          <Button variant="outline" disabled={readOnly} onClick={onNewFolder}>
            <FolderPlus className="size-4" />
            新建文件夹
          </Button>
        </RoButton>
      )}
      {extra}
      {onSearchChange !== undefined && (
        <div className="relative min-w-44 flex-1 sm:max-w-xs">
          <Search className="absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
          <input
            value={search ?? ""}
            onChange={(e) => onSearchChange(e.target.value)}
            placeholder={searchPlaceholder}
            className="border-input flex h-9 w-full rounded-md border bg-transparent pl-8 pr-3 text-sm shadow-xs outline-none placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-ring/50 focus-visible:ring-[3px]"
          />
        </div>
      )}
      {hint && <span className={cn("text-xs text-muted-foreground")}>{hint}</span>}
      <div className="ml-auto flex items-center gap-2">
        {backends && onScopeChange && (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="outline" className="w-[158px] justify-between" title="后端范围">
                <span className="truncate">{scopeLabel}</span>
                <ChevronDown className="size-4 shrink-0 text-muted-foreground" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start" className="w-72">
              <DropdownMenuItem onClick={() => onScopeChange("")}>
                <span className="flex flex-1 items-center gap-2">
                  全部
                </span>
                {!scope && <Check className="size-4 text-primary" />}
              </DropdownMenuItem>
              {backends.map((b) => {
                const Icon = b.kind === "disk" ? Server : Cloud;
                return (
                  <DropdownMenuItem key={b.name} onClick={() => onScopeChange(b.name)}>
                    <span className="flex min-w-0 flex-1 items-center gap-2">
                      <Icon className="size-4 shrink-0 text-muted-foreground" />
                      <span className="truncate font-medium">{b.name}</span>
                      <span className="ml-auto shrink-0 text-xs text-muted-foreground tabular-nums">
                        {fmtSize(b.usedBytes)}/{fmtSize(b.capacityBytes)}
                      </span>
                      {!b.writeAllowed && (
                        <span className="shrink-0 rounded border px-1 text-[11px] text-destructive">只读</span>
                      )}
                    </span>
                    {scope === b.name && <Check className="size-4 shrink-0 text-primary" />}
                  </DropdownMenuItem>
                );
              })}
            </DropdownMenuContent>
          </DropdownMenu>
        )}
        {showHelp && <HelpButton />}
        {viewMode && onViewModeChange && (
          <div className="flex rounded-lg border p-0.5">
            <Button
              variant={viewMode === "list" ? "secondary" : "ghost"}
              onClick={() => onViewModeChange("list")}
              className="h-7 px-2"
              title="列表视图"
            >
              <List className="size-4" />
              <span className="sr-only">列表视图</span>
            </Button>
            <Button
              variant={viewMode === "grid" ? "secondary" : "ghost"}
              onClick={() => onViewModeChange("grid")}
              className="h-7 px-2"
              title="网格视图"
            >
              <LayoutGrid className="size-4" />
              <span className="sr-only">网格视图</span>
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}
