// One breadcrumb for every file surface: Files and Trash.
//
// Folding: desktop shows root + last 2 levels, the middle levels
// collapse into a "…" dropdown (each level clickable); mobile
// shows root + current only. Long names truncate with a tooltip.
// Every level (including the "…" entries) is a drop target for
// drag-to-move — the active target highlights.
import { MoreHorizontal } from "lucide-react";

import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbPage,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";
import type { BreadcrumbItem as Crumb } from "@/lib/types";

export function FileBreadcrumbs({
  items,
  onNavigate,
  onDropFolder,
  dropTargetId,
}: {
  items: Crumb[];
  onNavigate: (id: string) => void;
  onDropFolder?: (id: string, e: React.DragEvent) => void;
  dropTargetId?: string | null;
}) {
  const last = items[items.length - 1];
  // Desktop folding: root + last 2 levels; everything between
  // collapses into the "…" dropdown. With ≤3 levels there is
  // nothing to collapse.
  const middle = items.length > 3 ? items.slice(1, -2) : [];
  const desktopTail = items.length > 3 ? items.slice(-2) : items.slice(1);

  const linkProps = (c: Crumb) => ({
    "data-drop-folder-id": c.id,
    title: c.name,
    onDragOver: (e: React.DragEvent) => {
      if (!onDropFolder) return;
      e.preventDefault();
    },
    onDrop: (e: React.DragEvent) => {
      if (!onDropFolder) return;
      e.preventDefault();
      onDropFolder(c.id, e);
    },
  });

  const crumbLink = (c: Crumb) => {
    const isTarget = dropTargetId === c.id;
    return (
      <span className="inline-flex items-center gap-1.5">
        <BreadcrumbItem>
          <BreadcrumbLink
            href="#"
            {...linkProps(c)}
            className={cn("max-w-40 truncate md:max-w-64", isTarget && "rounded bg-primary/10 px-1 outline-2 outline-primary/40")}
            onClick={(e) => {
              e.preventDefault();
              onNavigate(c.id);
            }}
          >
            {c.name}
          </BreadcrumbLink>
        </BreadcrumbItem>
        <BreadcrumbSeparator />
      </span>
    );
  };

  return (
    <Breadcrumb>
      <BreadcrumbList>
        {/* Root: always visible (as a link when there is more). */}
        {items.length > 1 && crumbLink(items[0])}
        {/* Collapsed middle levels ("…" dropdown): desktop only. */}
        {middle.length > 0 && (
          <span className="hidden items-center gap-1.5 md:inline-flex">
            <BreadcrumbItem>
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <button
                    type="button"
                    aria-label="中间层级"
                    className="flex size-6 items-center justify-center rounded-md text-muted-foreground hover:bg-accent hover:text-foreground"
                  >
                    <MoreHorizontal className="size-4" />
                  </button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="start">
                  {middle.map((c) => (
                    <DropdownMenuItem key={c.id} {...linkProps(c)} onClick={() => onNavigate(c.id)}>
                      <span className="max-w-64 truncate" title={c.name}>
                        {c.name}
                      </span>
                    </DropdownMenuItem>
                  ))}
                </DropdownMenuContent>
              </DropdownMenu>
            </BreadcrumbItem>
            <BreadcrumbSeparator />
          </span>
        )}
        {/* Middle levels that stay visible on desktop (second-to-
            last when folded, or every middle level when ≤3):
            hidden on mobile, where only root + current show. */}
        {desktopTail.slice(0, -1).map((c) => (
          <span key={c.id} className="hidden items-center gap-1.5 md:inline-flex">
            {crumbLink(c)}
          </span>
        ))}
        {/* Current level. */}
        {last && (
          <BreadcrumbItem key={last.id || "root"}>
            <BreadcrumbPage
              className="max-w-40 truncate md:max-w-64"
              title={last.name}
              data-drop-folder-id={last.id}
            >
              {last.name}
            </BreadcrumbPage>
          </BreadcrumbItem>
        )}
      </BreadcrumbList>
    </Breadcrumb>
  );
}
