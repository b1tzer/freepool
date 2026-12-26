import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";

import { ErrorBoundary } from "@/components/error-boundary";
import { AppShell, type View } from "@/components/layout";
import { Login } from "@/components/Login";
import { clearToken, fetchMigrations, fetchQuota, logout, UnauthorizedError } from "@/lib/api";
import type { MigrationJob } from "@/lib/types";
import type { SearchResult } from "@/lib/types";
import { ThemeProvider } from "@/lib/theme";
import { AuditPage } from "@/pages/Audit";
import { FilesPage } from "@/pages/Files";
import { RecentPage } from "@/pages/Recent";
import { SearchResultsPage } from "@/pages/SearchResults";
import { SettingsPage } from "@/pages/Settings";
import { StarredPage } from "@/pages/Starred";
import { StoragePage } from "@/pages/Storage";
import { TrashPage } from "@/pages/Trash";

export default function App() {
  const [booted, setBooted] = useState(false);
  const [authed, setAuthed] = useState(false);
  // v0.14.0: Files is the landing page.
  const [view, setView] = useState<View>("files");
  const [refreshTick, setRefreshTick] = useState(0);
  const [runningMigration, setRunningMigration] = useState<MigrationJob | null>(null);
  const [migrationTick, setMigrationTick] = useState(0);
  // v0.8.1: the palette's 添加设备 action sets this, then navigates
  // to the Storage page, which opens its add dialog once and
  // consumes it.
  const [storageAddOpen, setStorageAddOpen] = useState(false);
  // v0.9.0: same one-shot pattern for the palette's 上传文件 action —
  // navigate to Files, which opens the file picker once and consumes it.
  const [filesUploadOpen, setFilesUploadOpen] = useState(false);
  // Backend scope on Files (toolbar dropdown; Storage 查看文件 and
  // the palette's per-backend entries set it).
  const [backendScope, setBackendScope] = useState("");
  // Folder navigation requests (search results, Recent, Starred,
  // Storage): Files navigates to the folder, optionally with an
  // item selected.
  const [filesNav, setFilesNav] = useState<{ folderId: string; selectId?: string; nonce: number } | undefined>(undefined);
  // Global search query for the search results page.
  const [searchQuery, setSearchQuery] = useState("");

  const requestAddDevice = useCallback(() => {
    setStorageAddOpen(true);
    setView("storage");
  }, []);

  const onAddOpenConsumed = useCallback(() => setStorageAddOpen(false), []);

  const requestUpload = useCallback(() => {
    setFilesUploadOpen(true);
    setView("files");
  }, []);

  const onUploadOpenConsumed = useCallback(() => setFilesUploadOpen(false), []);

  const viewFiles = useCallback((backend?: string) => {
    if (backend !== undefined) setBackendScope(backend);
    setFilesNav((prev) => ({ folderId: "", nonce: (prev?.nonce ?? 0) + 1 }));
    setView("files");
  }, []);

  const openFolder = useCallback((folderId: string, selectId?: string) => {
    setFilesNav((prev) => ({ folderId, selectId, nonce: (prev?.nonce ?? 0) + 1 }));
    setView("files");
  }, []);

  const openSearchResult = useCallback(
    (r: SearchResult) => {
      if (r.type === "folder") openFolder(r.id);
      else openFolder(r.folder_id || "", r.id);
    },
    [openFolder],
  );

  const submitSearch = useCallback((q: string) => {
    setSearchQuery(q);
    setView("search");
  }, []);

  // Boot: probe the stored login (localStorage token or OAuth
  // session cookie). 401 is expected with a stale token — show the
  // login screen silently; any other error surfaces once.
  useEffect(() => {
    let cancelled = false;
    fetchQuota()
      .then(() => {
        if (!cancelled) setAuthed(true);
      })
      .catch((e) => {
        if (cancelled) return;
        if (e instanceof UnauthorizedError) {
          clearToken();
          setAuthed(false);
        } else {
          toast.error(`加载失败：${(e as Error).message}`);
          setAuthed(false);
        }
      })
      .finally(() => {
        if (!cancelled) setBooted(true);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const onLoaded = useCallback(() => {}, []);

  // v0.8.0: while any migration runs, all writes return 503 and the
  // UI goes read-only. Poll the migration list (cheap) so the banner
  // and the disabled write buttons track it on every page.
  const pollMigrations = useCallback(async () => {
    try {
      const d = await fetchMigrations();
      const running = (d.jobs || []).find((j) => j.state === "running" || j.state === "cancelling");
      setRunningMigration(running || null);
    } catch {
      // A failed poll must not flip the banner; keep last state.
    }
  }, []);

  useEffect(() => {
    if (!authed) return;
    void pollMigrations();
    const t = setInterval(() => void pollMigrations(), 5000);
    return () => clearInterval(t);
  }, [authed, migrationTick, pollMigrations]);

  const onMigrationUpdate = useCallback(() => {
    setMigrationTick((t) => t + 1);
  }, []);

  const onLogout = useCallback(async () => {
    try {
      await logout();
    } catch {
      // Not logged in (or session already gone) — leave anyway.
    }
    clearToken();
    setAuthed(false);
  }, []);

  if (!booted) {
    return (
      <div className="flex min-h-screen items-center justify-center">
        <p className="text-sm text-muted-foreground">加载中…</p>
      </div>
    );
  }

  if (!authed) {
    return (
      <Login
        onAuthed={() => {
          setAuthed(true);
          setView("files");
          setRefreshTick((t) => t + 1);
        }}
      />
    );
  }

  return (
    <AppShell
      view={view}
      onNavigate={setView}
      onRefresh={() => setRefreshTick((t) => t + 1)}
      onLogout={() => void onLogout()}
      onAddDevice={requestAddDevice}
      onUpload={requestUpload}
      onViewFiles={viewFiles}
      onSearchSubmit={submitSearch}
      onOpenSearchResult={openSearchResult}
      readOnly={!!runningMigration}
      migrationLabel={
        runningMigration
          ? `${runningMigration.source} → ${runningMigration.destination || runningMigration.destinations.join("、") || "自动选择"}`
          : undefined
      }
    >
      {view === "storage" && (
        <StoragePage
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          onMigrationUpdate={onMigrationUpdate}
          addOpenRequest={storageAddOpen}
          onAddOpenConsumed={onAddOpenConsumed}
          onViewFiles={viewFiles}
          onUpload={requestUpload}
        />
      )}
      {view === "files" && (
        <FilesPage
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          uploadOpenRequest={filesUploadOpen}
          onUploadOpenConsumed={onUploadOpenConsumed}
          backendScope={backendScope}
          onBackendScopeChange={setBackendScope}
          navigateTo={filesNav}
        />
      )}
      {view === "recent" && (
        <RecentPage
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          onOpenFolder={openFolder}
        />
      )}
      {view === "starred" && (
        <StarredPage
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          onOpenFolder={openFolder}
        />
      )}
      {view === "search" && (
        <SearchResultsPage
          query={searchQuery}
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          onOpenFolder={openFolder}
        />
      )}
      {view === "trash" && <TrashPage refreshTick={refreshTick} onLoaded={onLoaded} readOnly={!!runningMigration} />}
      {view === "audit" && (
        <AuditPage refreshTick={refreshTick} onLoaded={onLoaded} onBackToSettings={() => setView("settings")} />
      )}
      {view === "settings" && <SettingsPage refreshTick={refreshTick} onLoaded={onLoaded} onNavigate={setView} />}
    </AppShell>
  );
}

export function AppRoot() {
  return (
    <ThemeProvider>
      <ErrorBoundary>
        <App />
      </ErrorBoundary>
    </ThemeProvider>
  );
}
