// The toolbar "?" popover (v0.14.0): every interaction
// instruction lives here, one line each, instead of in subtitles,
// banners and empty states. Same set on Files, 最近使用,
// 已加星标 and the search results page.
import { CircleHelp } from "lucide-react";

import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";

export const HELP_ITEMS: string[] = [
  "双击文件：重命名（名称已选中）",
  "双击文件夹：打开",
  "F2：重命名选中的项目",
  "单击：选中",
  "拖动文件或文件夹到文件夹或面包屑：移动",
  "触屏长按拖动：移动",
  "空白处拖动：框选",
  "Ctrl/⌘ + 框选：追加选择；Shift + 框选：范围追加；Esc：取消框选",
  "多选后一起拖动：批量移动",
  "大于 100 MiB 的文件分片上传（32 MiB 一片），可续传",
  "同时上传 3 个，其余等待",
  "单文件最大 5 GiB；更大文件请用 rclone 或 API 分片上传",
  "写入上限 85%：达到后后端只读",
  "回收站保留 7 天，到期后自动彻底删除",
  "文件整份存放，不切分；上传时按最佳适配选择后端",
];

export function HelpButton() {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" title="使用说明" aria-label="使用说明">
          <CircleHelp className="size-4" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-96 p-3">
        <p className="mb-2 text-sm font-medium">使用说明</p>
        <ul className="flex flex-col gap-1.5">
          {HELP_ITEMS.map((line) => (
            <li key={line} className="text-xs leading-relaxed text-muted-foreground">
              · {line}
            </li>
          ))}
        </ul>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
