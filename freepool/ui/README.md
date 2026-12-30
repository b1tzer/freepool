# FreePool UI (v0.7.0)

The management interface: a single-page Chinese app, built with the
stack below and embedded in the freepool binary — no separate static
hosting, no runtime external requests (no webfonts, no CDN).

## Stack (pinned in `package-lock.json`)

| Piece | Version |
| --- | --- |
| React + React DOM | 19.3.1 |
| Vite | 8.4.4 |
| TypeScript | 5.9.3 |
| Tailwind CSS (+ `@tailwindcss/vite`) | 4.3.5 |
| shadcn/ui (hand-written canonical components on Radix primitives) | new-york style, neutral, CSS variables |
| lucide-react (icons) | 0.556.0 |
| sonner (toasts) | 2.0.8 |

Design tokens live in `src/index.css` (shadcn CSS variables, light +
dark). Font: Inter when installed, otherwise the system stack — the
UI never fetches a font at runtime.

## Develop / build

```sh
npm ci            # install from the committed lockfile
npm run dev       # vite dev server (proxies /api to a local freepool)
npm run build     # tsc + vite build -> ui/dist (gitignored)
```

**`npm run build` is required before `go build`**: `freepool/ui.go`
embeds `ui/dist` with `//go:embed`, and the Go build fails loudly
if `dist` is missing. The Dockerfile builds the UI in a node stage
before the Go stage, so `docker build` needs no local step.

## Information architecture

Left sidebar, two sections — **存储** (概览 / 文件 / 回收站) and
**系统** (审计日志 / 设置). Top bar: section title, refresh, theme
toggle (light / dark / system, persisted in localStorage), logout.
Mobile: the sidebar becomes a slide-over sheet.

| Page | Contents |
| --- | --- |
| 概览 Dashboard | Stat cards (backends, total capacity, used, effective free) + per-backend usage bars with the write-stop line + nodes table |
| 文件 Files | Breadcrumb, search (current folder), sort by name/size/time, upload with progress, folder create/rename/move/delete, file download/move/delete (→ trash) |
| 回收站 Trash | Folder navigation, restore, per-file purge, purge-all, retention-days note |
| 审计日志 Audit | Action filter + table |
| 设置 Settings | Grouped cards: 登录 (GitHub/Google OAuth + allowlists), 存储策略 (write-stop %, trash days, verify toggle), WebDAV (all keys, fixed `/dav` mount text + usage block) |

## Behaviour notes (kept from the old single-file UI)

- Auth: Bearer token (localStorage `freepool_token`) or OAuth
  session cookie. Boot probes `/api/quota`; 401 routes silently to
  the login screen (a stale stored token must not leave an error on
  the login page). Token login tests the token against `/api/quota`
  before storing it.
- Settings saves: cookie sessions fetch `GET /api/csrf` first and
  send `X-CSRF-Token`; Bearer callers are exempt. Blank secrets
  keep the stored value (server-side rule, same as before).
- Upload: up to 3 files at a time, ≤ 5 GiB each. Up to 100 MiB:
  intent → PUT direct to the backend (XHR for progress) →
  `/api/complete`, or `/api/upload-relay` when a backend is selected.
  Above 100 MiB: 32 MiB parts relayed through FreePool, one after
  another; progress is kept in localStorage, so re-selecting the same
  file resumes the upload within the 2-hour lease.
- File move uses a dialog with the folder tree (`/api/folders?tree=1`);
  moving a folder excludes itself and its descendants.
- Destructive actions (delete folder, purge, purge-all) use confirm
  dialogs; success/error feedback is via toasts (Sonner).
- The free-text "upload to path" input from the old UI is gone:
  upload goes to the currently open folder; create folders with the
  dialog. Folder paths are metadata entities (v0.5.0), never filename
  prefixes.

## Files

- `src/lib/api.ts` — typed API client (all endpoints the UI calls)
- `src/lib/types.ts` — API shapes (mirror the Go JSON tags)
- `src/lib/theme.tsx` — light/dark/system theme provider
- `src/components/ui/*` — shadcn/ui primitives (Button, Input,
  Card, Table, Dialog, AlertDialog, Switch, Select, Badge, Progress,
  Skeleton, Tooltip, Separator, DropdownMenu, Breadcrumb, ScrollArea,
  Sheet)
- `src/components/layout.tsx` — AppShell (sidebar + top bar)
- `src/components/Login.tsx` — login screen
- `src/pages/*` — Dashboard, Files, Trash, Audit, Settings
- `src/App.tsx` — auth boot + view routing
