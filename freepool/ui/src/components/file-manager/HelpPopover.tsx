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
  "⌘K／全局搜索",
  "双击文件／重命名",
  "星标／在「已加星标」中集中查看",
  "拖拽文件或文件夹／移动",
  "触屏长按后拖拽／移动",
  "空白处拖动／框选文件和文件夹",
  "Ctrl/⌘ + 拖动／追加选中",
  "Shift + 拖动／范围追加选中",
  "F2／重命名",
  "超过 100 MiB／自动分片，支持断点续传",
  "同时上传 3 个／其余排队",
  "写入上限／总容量 × 保留空间",
  "回收站保留／7 天",
  "放置策略／最佳适配",
  "文件存放／整份存放于单个后端",
];

export function HelpButton() {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" title="操作说明" aria-label="操作说明">
          <CircleHelp className="size-4" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-96 p-3">
        <p className="mb-2 text-sm font-medium">操作说明</p>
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
