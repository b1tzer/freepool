// One menu for file items, two ways to open it: the row overflow
// button and a right-click. Both render the same items from
// fileMenuItems, so the two can never drift apart.
//
// The right-click menu is a controlled DropdownMenu anchored to a
// 1px span at the cursor position (no extra dependency — the app
// has no @radix-ui/react-context-menu). With a controlled `open`
// state the trigger is a plain span, never a Radix Trigger outside
// its provider (see the v0.7.0 blank-page lesson).
import { MoreHorizontal } from "lucide-react";

import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import type { FileMenuAction, FileMenuItem } from "./types";

export function FileMenuButton({
  items,
  onAction,
}: {
  items: FileMenuItem[];
  onAction: (id: FileMenuAction) => void;
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" className="size-8" onClick={(e) => e.stopPropagation()}>
          <MoreHorizontal className="size-4" />
          <span className="sr-only">操作</span>
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {items.map((it) => {
          const Icon = it.icon;
          return (
            <DropdownMenuItem
              key={it.id}
              variant={it.destructive ? "destructive" : "default"}
              disabled={it.disabled}
              onClick={() => onAction(it.id)}
            >
              <Icon className="size-4" />
              {it.label}
            </DropdownMenuItem>
          );
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

export interface ContextMenuState {
  x: number;
  y: number;
}

// Floating menu opened by right-click. Rendered once per list, at
// the list level, anchored to the cursor.
export function FileContextMenu({
  state,
  items,
  onAction,
  onClose,
}: {
  state: ContextMenuState | null;
  items: FileMenuItem[];
  onAction: (id: FileMenuAction) => void;
  onClose: () => void;
}) {
  return (
    <DropdownMenu
      open={state !== null}
      onOpenChange={(o) => {
        if (!o) onClose();
      }}
    >
      <DropdownMenuTrigger asChild>
        <span
          aria-hidden
          className="pointer-events-none fixed z-50 h-px w-px"
          style={{ left: state?.x ?? 0, top: state?.y ?? 0 }}
        />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" side="bottom" sideOffset={4}>
        {items.map((it) => {
          const Icon = it.icon;
          return (
            <DropdownMenuItem
              key={it.id}
              variant={it.destructive ? "destructive" : "default"}
              disabled={it.disabled}
              onClick={() => onAction(it.id)}
            >
              <Icon className="size-4" />
              {it.label}
            </DropdownMenuItem>
          );
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
