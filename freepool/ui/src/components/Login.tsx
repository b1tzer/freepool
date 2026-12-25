import { Database, Github } from "lucide-react";
import { useEffect, useState } from "react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Separator } from "@/components/ui/separator";
import { fetchAuthConfig, fetchQuota, setToken, UnauthorizedError } from "@/lib/api";

export function Login({ onAuthed }: { onAuthed: () => void }) {
  const [ghEnabled, setGhEnabled] = useState(false);
  const [ggEnabled, setGgEnabled] = useState(false);
  const [tokenInput, setTokenInput] = useState("");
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

  const submitToken = async () => {
    const t = tokenInput.trim();
    if (!t) {
      setError("请输入 token。");
      return;
    }
    setBusy(true);
    setToken(t);
    try {
      await fetchQuota();
      setTokenInput("");
      setError("");
      onAuthed();
    } catch (e) {
      if (e instanceof UnauthorizedError) {
        setError("Token 不对，请检查后重试。");
        setToken("");
      } else {
        toast.error(`登录失败：${(e as Error).message}`);
        setToken("");
      }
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
          <CardDescription>文件直传到存储后端，不经过本站服务器</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {(ghEnabled || ggEnabled) && (
            <>
              <div className="flex flex-col gap-2">
                {ghEnabled && (
                  <Button
                    className="w-full"
                    onClick={() => {
                      window.location.href = "/auth/github";
                    }}
                  >
                    <Github className="size-4" />
                    用 GitHub 登录
                  </Button>
                )}
                {ggEnabled && (
                  <Button
                    className="w-full"
                    onClick={() => {
                      window.location.href = "/auth/google";
                    }}
                  >
                    <span className="flex size-4 items-center justify-center rounded-full border text-[11px] font-bold">
                      G
                    </span>
                    用 Google 登录
                  </Button>
                )}
              </div>
              <div className="flex items-center gap-3 text-xs text-muted-foreground">
                <Separator className="flex-1" />
                <span>或者</span>
                <Separator className="flex-1" />
              </div>
            </>
          )}
          <p className="text-sm text-muted-foreground">
            输入 FreePool 的 API token（只存在本浏览器里，不会发给除本站以外的任何地方）。
          </p>
          <Input
            type="password"
            placeholder="API token"
            autoComplete="off"
            value={tokenInput}
            onChange={(e) => setTokenInput(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") void submitToken();
            }}
          />
          <Button className="w-full" onClick={() => void submitToken()} disabled={busy}>
            {busy ? "验证中…" : "进入"}
          </Button>
          {error && <p className="text-sm text-destructive">{error}</p>}
        </CardContent>
      </Card>
    </div>
  );
}
