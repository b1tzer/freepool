// File-type icon + tint (v0.9.0 grid view, unified in v0.13.0).
// One mapping for every file surface: colours are semantic by type,
// not by backend — images violet, video rose, audio amber,
// documents blue, archives orange, code emerald, everything else
// zinc. Folders are always the amber folder badge.
import {
  Archive,
  File as FileIcon,
  FileCode2,
  FileText,
  Film,
  Folder as FolderIcon,
  Image as ImageIcon,
  Music,
} from "lucide-react";
import type { LucideIcon } from "lucide-react";

export function fileType(name: string, contentType: string): { icon: LucideIcon; cls: string } {
  const ext = name.split(".").pop()?.toLowerCase() || "";
  const ct = contentType || "";
  if (
    ["jpg", "jpeg", "png", "gif", "webp", "svg", "heic", "avif", "bmp"].includes(ext) ||
    ct.startsWith("image/")
  )
    return { icon: ImageIcon, cls: "bg-violet-500/10 text-violet-600 dark:text-violet-400" };
  if (["mp4", "mov", "mkv", "webm", "avi"].includes(ext) || ct.startsWith("video/"))
    return { icon: Film, cls: "bg-rose-500/10 text-rose-600 dark:text-rose-400" };
  if (["mp3", "wav", "flac", "aac", "ogg"].includes(ext) || ct.startsWith("audio/"))
    return { icon: Music, cls: "bg-amber-500/10 text-amber-600 dark:text-amber-400" };
  if (["pdf", "doc", "docx", "txt", "md", "xls", "xlsx", "ppt", "pptx"].includes(ext))
    return { icon: FileText, cls: "bg-blue-500/10 text-blue-600 dark:text-blue-400" };
  if (["zip", "rar", "7z", "tar", "gz", "xz"].includes(ext))
    return { icon: Archive, cls: "bg-orange-500/10 text-orange-600 dark:text-orange-400" };
  if (["js", "ts", "jsx", "tsx", "py", "go", "rs", "json", "html", "css", "sh", "java", "c", "cpp"].includes(ext))
    return { icon: FileCode2, cls: "bg-emerald-500/10 text-emerald-600 dark:text-emerald-400" };
  return { icon: FileIcon, cls: "bg-zinc-500/10 text-zinc-500 dark:text-zinc-400" };
}

export const FOLDER_BADGE_CLS = "bg-amber-500/10 text-amber-600 dark:text-amber-400";

// Tinted icon badge: the same badge in list rows, grid cards and
// upload task rows.
export function FileTypeIcon({
  name,
  contentType,
  size = "md",
}: {
  name: string;
  contentType?: string;
  size?: "sm" | "md" | "lg";
}) {
  const t = fileType(name, contentType || "");
  const Icon = t.icon;
  const box =
    size === "lg"
      ? "size-10 rounded-lg"
      : size === "sm"
        ? "size-7 rounded-md"
        : "size-8 rounded-lg";
  const icon = size === "lg" ? "size-5" : "size-4";
  return (
    <span className={`flex shrink-0 items-center justify-center ${box} ${t.cls}`}>
      <Icon className={icon} />
    </span>
  );
}

export function FolderBadge({ size = "md" }: { size?: "sm" | "md" | "lg" }) {
  const box =
    size === "lg"
      ? "size-10 rounded-lg"
      : size === "sm"
        ? "size-7 rounded-md"
        : "size-8 rounded-lg";
  const icon = size === "lg" ? "size-5" : "size-4";
  return (
    <span className={`flex shrink-0 items-center justify-center ${box} ${FOLDER_BADGE_CLS}`}>
      <FolderIcon className={icon} />
    </span>
  );
}
