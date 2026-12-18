import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";

import { ErrorBoundary } from "@/components/error-boundary";
import { AppShell, type View } from "@/components/layout";
import { Login } from "@/components/Login";
import { clearToken, fetchQuota, logout, UnauthorizedError } from "@/lib/api";
import { ThemeProvider } from "@/lib/theme";
import { AuditPage } from "@/pages/Audit";
import { Dashboard } from "@/pages/Dashboard";
import { FilesPage } from "@/pages/Files";
import { SettingsPage } from "@/pages/Settings";
import { TrashPage } from "@/pages/Trash";

export default function App() {
  const [booted, setBooted] = useState(false);
  const [authed, setAuthed] = useState(false);
  const [view, setView] = useState<View>("dashboard");
  const [refreshTick, setRefreshTick] = useState(0);
  const [lastUpdated, setLastUpdated] = useState<Date | null>(null);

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
      lastUpdated={lastUpdated}
    >
      {view === "dashboard" && <Dashboard refreshTick={refreshTick} onLoaded={onLoaded} />}
      {view === "files" && <FilesPage refreshTick={refreshTick} onLoaded={onLoaded} />}
      {view === "trash" && <TrashPage refreshTick={refreshTick} onLoaded={onLoaded} />}
      {view === "audit" && <AuditPage refreshTick={refreshTick} onLoaded={onLoaded} />}
      {view === "settings" && <SettingsPage refreshTick={refreshTick} onLoaded={onLoaded} />}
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
