import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";

import { ErrorBoundary } from "@/components/error-boundary";
import { AppShell, type View } from "@/components/layout";
import { Login } from "@/components/Login";
import { clearToken, fetchMigrations, fetchQuota, logout, UnauthorizedError } from "@/lib/api";
import type { MigrationJob } from "@/lib/types";
import { ThemeProvider } from "@/lib/theme";
import { AuditPage } from "@/pages/Audit";
import { Dashboard } from "@/pages/Dashboard";
import { DevicesPage } from "@/pages/Devices";
import { FilesPage } from "@/pages/Files";
import { SettingsPage } from "@/pages/Settings";
import { TrashPage } from "@/pages/Trash";

export default function App() {
  const [booted, setBooted] = useState(false);
  const [authed, setAuthed] = useState(false);
  const [view, setView] = useState<View>("dashboard");
  const [refreshTick, setRefreshTick] = useState(0);
  const [lastUpdated, setLastUpdated] = useState<Date | null>(null);
  const [runningMigration, setRunningMigration] = useState<MigrationJob | null>(null);
  const [migrationTick, setMigrationTick] = useState(0);
  // v0.8.1: Dashboard's 添加设备 button sets this, then navigates to
  // the Devices page, which opens its add dialog once and consumes it.
  const [devicesAddOpen, setDevicesAddOpen] = useState(false);
  // v0.9.0: same one-shot pattern for the palette's 上传文件 action —
  // navigate to Files, which opens the file picker once and consumes it.
  const [filesUploadOpen, setFilesUploadOpen] = useState(false);

  const requestAddDevice = useCallback(() => {
    setDevicesAddOpen(true);
    setView("devices");
  }, []);

  const onAddOpenConsumed = useCallback(() => setDevicesAddOpen(false), []);

  const requestUpload = useCallback(() => {
    setFilesUploadOpen(true);
    setView("files");
  }, []);

  const onUploadOpenConsumed = useCallback(() => setFilesUploadOpen(false), []);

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

  const onLoaded = useCallback(() => {
    setLastUpdated(new Date());
  }, []);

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
    setLastUpdated(null);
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
          setView("dashboard");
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
      lastUpdated={lastUpdated}
      readOnly={!!runningMigration}
      migrationLabel={
        runningMigration
          ? `${runningMigration.source} → ${runningMigration.destination || runningMigration.destinations.join("、") || "自动选择"}`
          : undefined
      }
    >
      {view === "dashboard" && (
        <Dashboard
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          onAddDevice={requestAddDevice}
          onUpload={requestUpload}
        />
      )}
      {view === "devices" && (
        <DevicesPage
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          onMigrationUpdate={onMigrationUpdate}
          addOpenRequest={devicesAddOpen}
          onAddOpenConsumed={onAddOpenConsumed}
        />
      )}
      {view === "files" && (
        <FilesPage
          refreshTick={refreshTick}
          onLoaded={onLoaded}
          readOnly={!!runningMigration}
          uploadOpenRequest={filesUploadOpen}
          onUploadOpenConsumed={onUploadOpenConsumed}
        />
      )}
      {view === "trash" && <TrashPage refreshTick={refreshTick} onLoaded={onLoaded} readOnly={!!runningMigration} />}
      {view === "audit" && <AuditPage refreshTick={refreshTick} onLoaded={onLoaded} />}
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
