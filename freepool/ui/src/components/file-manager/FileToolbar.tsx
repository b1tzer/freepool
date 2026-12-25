// One toolbar for every file surface. Each surface renders the
// subset it needs — upload, new folder, backend scope, search,
// sort, view toggle, help — in the same order and spacing, so
// Files, 最近使用, 已加星标, search results and Trash read as one
// product. Sections a surface doesn't need are simply not passed.
//
// Backend scope is a single dropdown (not flat pills): the button
// is 158px wide and shows the current scope, default 全部后端.
import {
  ArrowDownWideNarrow,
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
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { cn } from "@/lib/utils";
import { fmtSize } from "@/lib/utils";
import { HelpButton } from "./HelpPopover";

export type FileSortKey = "name" | "size" | "time";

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
  sortKey,
  onSortKeyChange,
  sortDesc,
  onSortDescChange,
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
  sortKey?: FileSortKey;
  onSortKeyChange?: (v: FileSortKey) => void;
  sortDesc?: boolean;
  onSortDescChange?: (v: boolean) => void;
  viewMode?: "list" | "grid";
  onViewModeChange?: (m: "list" | "grid") => void;
  showHelp?: boolean;
  hint?: string;
  extra?: ReactNode;
}) {
  const scopeLabel = scope ? (backends?.find((b) => b.name === scope)?.name ?? scope) : "全部后端";
  return (
    <div className="flex flex-wrap items-center gap-2">
      {onUploadClick && (
        <RoButton readOnly={readOnly}>
          <Button disabled={readOnly} onClick={onUploadClick}>
            <Upload className="size-4" />
            {uploadLabel || "选择文件上传"}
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
                全部后端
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
      {onSearchChange !== undefined && (
        <div className="relative min-w-44 flex-1 sm:max-w-xs">
          <Search className="absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
          <input
            value={search ?? ""}
            onChange={(e) => onSearchChange(e.target.value)}
            placeholder={searchPlaceholder || "搜索当前目录的文件名…"}
            className="border-input flex h-9 w-full rounded-md border bg-transparent pl-8 pr-3 text-sm shadow-xs outline-none placeholder:text-muted-foreground focus-visible:border-ring focus-visible:ring-ring/50 focus-visible:ring-[3px]"
          />
        </div>
      )}
      {sortKey !== undefined && onSortKeyChange && (
        <Select value={sortKey} onValueChange={(v) => onSortKeyChange(v as FileSortKey)}>
          <SelectTrigger className="w-32">
            <ArrowDownWideNarrow className="size-4 text-muted-foreground" />
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="name">按名称</SelectItem>
            <SelectItem value="size">按大小</SelectItem>
            <SelectItem value="time">按时间</SelectItem>
          </SelectContent>
        </Select>
      )}
      {sortDesc !== undefined && onSortDescChange && (
        <Button variant="outline" size="sm" onClick={() => onSortDescChange(!sortDesc)}>
          {sortDesc ? "降序" : "升序"}
        </Button>
      )}
      {viewMode && onViewModeChange && (
        <div className="flex rounded-lg border p-0.5">
          <Button
            variant={viewMode === "list" ? "secondary" : "ghost"}
            size="sm"
            onClick={() => onViewModeChange("list")}
            className="h-7 px-2"
            title="列表视图"
          >
            <List className="size-4" />
            <span className="sr-only">列表视图</span>
          </Button>
          <Button
            variant={viewMode === "grid" ? "secondary" : "ghost"}
            size="sm"
            onClick={() => onViewModeChange("grid")}
            className="h-7 px-2"
            title="网格视图"
          >
            <LayoutGrid className="size-4" />
            <span className="sr-only">网格视图</span>
          </Button>
        </div>
      )}
      {showHelp && <HelpButton />}
      {hint && <span className={cn("text-xs text-muted-foreground")}>{hint}</span>}
    </div>
  );
}
