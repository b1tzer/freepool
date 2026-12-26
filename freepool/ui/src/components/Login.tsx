// Login (v0.14.0): username + password only — no token tab, no
// token input. POST /api/auth/login returns a session token,
// stored under the existing freepool_token key, so the rest of
// the auth flow is unchanged. Below the form, GitHub and Google
// buttons sit side by side: the GitHub mark (lucide Github) and
// the official multicolor Google G as an inline SVG.
import { Database, Github } from "lucide-react";
import { useEffect, useState } from "react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Separator } from "@/components/ui/separator";
import { fetchAuthConfig, getUsername, login } from "@/lib/api";

function GoogleG({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 24 24" className={className} aria-hidden>
      <path
        fill="#4285F4"
        d="M23.49 12.27c0-.79-.07-1.54-.19-2.27H12v4.51h6.47c-.29 1.48-1.14 2.73-2.4 3.58v3h3.86c2.26-2.09 3.56-5.17 3.56-8.82z"
      />
      <path
        fill="#34A853"
        d="M12 24c3.24 0 5.95-1.08 7.93-2.91l-3.86-3c-1.08.72-2.45 1.16-4.07 1.16-3.13 0-5.78-2.11-6.73-4.96H1.29v3.09C3.26 21.3 7.31 24 12 24z"
      />
      <path
        fill="#FBBC05"
        d="M5.27 14.29c-.25-.72-.38-1.49-.38-2.29s.14-1.57.38-2.29V6.62H1.29C.47 8.24 0 10.06 0 12s.47 3.76 1.29 5.38l3.98-3.09z"
      />
      <path
        fill="#EA4335"
        d="M12 4.75c1.77 0 3.35.61 4.6 1.8l3.42-3.42C17.95 1.19 15.24 0 12 0 7.31 0 3.26 2.7 1.29 6.62l3.98 3.09C6.22 6.86 8.87 4.75 12 4.75z"
      />
    </svg>
  );
}

export function Login({ onAuthed }: { onAuthed: () => void }) {
  const [ghEnabled, setGhEnabled] = useState(false);
  const [ggEnabled, setGgEnabled] = useState(false);
  const [username, setUsernameInput] = useState(getUsername());
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    fetchAuthConfig()
      .then((d) => {
        setGhEnabled(d.github_enabled);
        setGgEnabled(d.google_enabled);
      })
      .catch(() => {
        setGhEnabled(false);
        setGgEnabled(false);
      });
  }, []);

  const submit = async () => {
    const u = username.trim();
    if (!u) {
      setError("请输入用户名。");
      return;
    }
    if (!password) {
      setError("请输入密码。");
      return;
    }
    setBusy(true);
    setError("");
    try {
      await login(u, password);
      setPassword("");
      onAuthed();
    } catch {
      setError("用户名或密码不对，请检查后重试。");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="relative flex min-h-screen items-center justify-center overflow-hidden px-4 py-10">
      <div
        aria-hidden
        className="pointer-events-none absolute -top-32 left-1/2 h-96 w-96 -translate-x-1/2 rounded-full bg-primary/10 blur-3xl"
      />
      <Card className="relative w-full max-w-md shadow-lg">
        <CardHeader className="items-center text-center">
          <span className="mb-1 flex size-12 items-center justify-center rounded-xl bg-primary text-primary-foreground">
            <Database className="size-6" />
          </span>
          <CardTitle className="text-xl">FreePool 存储池</CardTitle>
          <CardDescription>文件整份存放，不切分</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="flex flex-col gap-2">
            <Label htmlFor="login-username">用户名</Label>
            <Input
              id="login-username"
              value={username}
              autoComplete="username"
              onChange={(e) => setUsernameInput(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void submit();
              }}
            />
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor="login-password">密码</Label>
            <Input
              id="login-password"
              type="password"
              value={password}
              autoComplete="current-password"
              onChange={(e) => setPassword(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void submit();
              }}
            />
          </div>
          <Button
            className="w-full"
            onClick={() => void submit()}
            disabled={busy}
          >
            {busy ? "登录中…" : "登录"}
          </Button>
          {error && <p className="text-sm text-destructive">{error}</p>}
          {(ghEnabled || ggEnabled) && (
            <>
              <div className="flex items-center gap-3 text-xs text-muted-foreground">
                <Separator className="flex-1" />
                <span>或者</span>
                <Separator className="flex-1" />
              </div>
              <div className="flex gap-2">
                {ghEnabled && (
                  <Button
                    variant="outline"
                    className="flex-1"
                    onClick={() => {
                      window.location.href = "/auth/github";
                    }}
                  >
                    <Github className="size-4" />
                    GitHub
                  </Button>
                )}
                {ggEnabled && (
                  <Button
                    variant="outline"
                    className="flex-1"
                    onClick={() => {
                      window.location.href = "/auth/google";
                    }}
                  >
                    <GoogleG className="size-4" />
                    Google
                  </Button>
                )}
              </div>
            </>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
