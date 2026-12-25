// One toolbar for every file surface. Each surface renders the
// subset it needs — upload, new folder, search, sort, view toggle —
// in the same order and spacing, so Files, device files and Trash
// read as one product. Sections a surface doesn't need are simply
// not passed.
import { ArrowDownWideNarrow, FolderPlus, LayoutGrid, List, Search, Upload } from "lucide-react";
import type { ReactNode } from "react";

import { RoButton } from "@/components/read-only";
import { Button } from "@/components/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";

export type FileSortKey = "name" | "size" | "time";

export function FileToolbar({
  readOnly,
  uploadLabel,
  onUploadClick,
  onNewFolder,
  search,
  onSearchChange,
  searchPlaceholder,
  sortKey,
  onSortKeyChange,
  sortDesc,
  onSortDescChange,
  viewMode,
  onViewModeChange,
  hint,
  extra,
}: {
  readOnly?: boolean;
  uploadLabel?: string;
  onUploadClick?: () => void;
  onNewFolder?: () => void;
  search?: string;
  onSearchChange?: (v: string) => void;
  searchPlaceholder?: string;
  sortKey?: FileSortKey;
  onSortKeyChange?: (v: FileSortKey) => void;
  sortDesc?: boolean;
  onSortDescChange?: (v: boolean) => void;
  viewMode?: "list" | "grid";
  onViewModeChange?: (m: "list" | "grid") => void;
  hint?: string;
  extra?: ReactNode;
}) {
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
      {hint && <span className="text-xs text-muted-foreground">{hint}</span>}
    </div>
  );
}
