import { Check, Copy, Github } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { fetchQuota, fetchSettings, saveSettings } from "@/lib/api";
import type { SettingsResponse } from "@/lib/types";

const DEFAULT_MAX_MB = 5 * 1024;

function davMountURL() {
  return `${window.location.origin}/dav/`;
}

export function SettingsPage({ refreshTick, onLoaded }: { refreshTick: number; onLoaded: () => void }) {
  const [settings, setSettings] = useState<SettingsResponse | null>(null);
  const [backends, setBackends] = useState<string[]>([]);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [savedMsg, setSavedMsg] = useState("");

  // Form state (mirrors the server model; secrets stay blank = keep).
  const [ghEnabled, setGhEnabled] = useState(false);
  const [ghId, setGhId] = useState("");
  const [ghSecret, setGhSecret] = useState("");
  const [ggEnabled, setGgEnabled] = useState(false);
  const [ggId, setGgId] = useState("");
  const [ggSecret, setGgSecret] = useState("");
  const [allowGh, setAllowGh] = useState("");
  const [allowGg, setAllowGg] = useState("");
  const [verify, setVerify] = useState(true);
  const [fracPct, setFracPct] = useState("85");
  const [trashDays, setTrashDays] = useState("7");
  const [davEnabled, setDavEnabled] = useState(false);
  const [davUsername, setDavUsername] = useState("");
  const [davPassword, setDavPassword] = useState("");
  const [davBackend, setDavBackend] = useState("");
  const [davRelay, setDavRelay] = useState(true);
  const [davMaxMB, setDavMaxMB] = useState(String(DEFAULT_MAX_MB));
  const [davLockTimeout, setDavLockTimeout] = useState("3600");
  const [davMaxDepth, setDavMaxDepth] = useState("1");
  const [copied, setCopied] = useState(false);

  const applySettings = (d: SettingsResponse) => {
    setSettings(d);
    setGhEnabled(!!d.github.enabled);
    setGhId(d.github.client_id || "");
    setGhSecret("");
    setGgEnabled(!!d.google.enabled);
    setGgId(d.google.client_id || "");
    setGgSecret("");
    setAllowGh((d.allowlist.github || []).join(", "));
    setAllowGg((d.allowlist.google || []).join(", "));
    setVerify(!!d.verify_on_complete);
    setFracPct(String(Math.round(d.write_stop_fraction * 100)));
    setTrashDays(String(d.trash_retention_days));
    const dv = d.webdav || {};
    setDavEnabled(!!dv.enabled);
    setDavUsername(dv.username || "");
    setDavPassword("");
    setDavRelay(dv.relay_uploads !== false);
    setDavMaxMB(String(Math.round((dv.max_upload_bytes || 5 * 1024 * 1024 * 1024) / 1024 / 1024)));
    setDavLockTimeout(String(dv.lock_timeout_seconds || 3600));
    setDavMaxDepth(String(dv.max_depth == null ? 1 : dv.max_depth));
    setDavBackend(dv.backend || "");
    setSavedMsg("");
  };

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [d, q] = await Promise.all([fetchSettings(), fetchQuota()]);
      applySettings(d);
      setBackends((q.backends || []).map((b) => b.name));
      onLoaded();
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  const doSave = async () => {
    const frac = parseFloat(fracPct) / 100;
    if (!(frac >= 0.5 && frac <= 0.95)) {
      toast.error("停写线要在 50–95 之间。");
      return;
    }
    const days = parseInt(trashDays, 10);
    if (!(days >= 1 && days <= 90)) {
      toast.error("回收站保留天数要在 1–90 之间。");
      return;
    }
    const lockTimeout = parseInt(davLockTimeout, 10);
    if (!(lockTimeout >= 60 && lockTimeout <= 86400)) {
      toast.error("锁超时要在 60–86400 秒之间。");
      return;
    }
    setSaving(true);
    try {
      const body = {
        github: { enabled: ghEnabled, client_id: ghId.trim(), client_secret: ghSecret },
        google: { enabled: ggEnabled, client_id: ggId.trim(), client_secret: ggSecret },
        allowlist: { github: allowGh, google: allowGg },
        verify_on_complete: verify,
        write_stop_fraction: frac,
        trash_retention_days: days,
        webdav: {
          enabled: davEnabled,
          username: davUsername.trim(),
          password: davPassword,
          backend: davBackend,
          relay_uploads: davRelay,
          max_upload_bytes: Math.round(parseFloat(davMaxMB) * 1024 * 1024) || 5 * 1024 * 1024 * 1024,
          lock_timeout_seconds: lockTimeout,
          max_depth: parseInt(davMaxDepth, 10),
        },
      };
      const d = await saveSettings(body);
      applySettings(d);
      setSavedMsg("已保存");
      toast.success("设置已保存");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSaving(false);
    }
  };

  const davUsage = () => {
    const url = davMountURL();
    const user = davUsername.trim() || "dav";
    return (
      `挂载地址：${url}\n用户名：${user}（密码在上方设置）\n\n` +
      `rclone（推荐）：\n  rclone config create freepool webdav url ${url} user ${user} pass $(rclone obscure '密码')\n` +
      `  rclone ls freepool:\n\n` +
      `macOS Finder：访达 → 前往 → 连接服务器，输入 ${url}，用上面的用户名和密码登录。\n\n` +
      `curl：curl -u ${user}:密码 -X PROPFIND ${url}`
    );
  };

  const davRcloneConfig = () => {
    const url = davMountURL();
    const user = davUsername.trim() || "dav";
    return (
      `[freepool]\ntype = webdav\nurl = ${url}\nuser = ${user}\npass = \n` +
      `# 把 pass 留空，运行 rclone config 时填密码，或用 rclone obscure 生成。\n`
    );
  };

  const copyRclone = async () => {
    try {
      await navigator.clipboard.writeText(davRcloneConfig());
      setCopied(true);
      setTimeout(() => setCopied(false), 3000);
    } catch (e) {
      toast.error(`复制失败：${(e as Error).message}`);
    }
  };

  if (loading || !settings) {
    return (
      <div className="flex flex-col gap-4">
        <Skeleton className="h-48 w-full" />
        <Skeleton className="h-40 w-full" />
        <Skeleton className="h-72 w-full" />
      </div>
    );
  }

  const gh = settings.github;
  const gg = settings.google;
  const dv = settings.webdav || {};

  return (
    <div className="flex flex-col gap-6">
      {/* 登录 */}
      <Card>
        <CardHeader>
          <CardTitle>登录</CardTitle>
          <CardDescription>OAuth 只验证“你是谁”，能不能进由本站的白名单判断。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-6">
          <div className="flex flex-col gap-3">
            <div className="flex items-center justify-between gap-2">
              <Label className="flex items-center gap-2">
                <Github className="size-4" />
                GitHub 登录
              </Label>
              <Switch checked={ghEnabled} onCheckedChange={setGhEnabled} />
            </div>
            <p className="text-xs text-muted-foreground">
              {gh.has_secret ? `Client Secret 已设置（… ${gh.secret_last4}）` : "Client Secret 未设置"}
              {" · "}
              <a className="text-primary underline-offset-4 hover:underline" href="/auth/github">
                测试登录
              </a>
            </p>
            <Input value={ghId} onChange={(e) => setGhId(e.target.value)} placeholder="Client ID" autoComplete="off" />
            <Input
              type="password"
              value={ghSecret}
              onChange={(e) => setGhSecret(e.target.value)}
              placeholder="Client Secret（已设置时留空不改）"
              autoComplete="off"
            />
          </div>
          <div className="flex flex-col gap-3">
            <div className="flex items-center justify-between gap-2">
              <Label className="flex items-center gap-2">
                <span className="flex size-4 items-center justify-center rounded-full border text-[11px] font-bold">G</span>
                Google 登录
              </Label>
              <Switch checked={ggEnabled} onCheckedChange={setGgEnabled} />
            </div>
            <p className="text-xs text-muted-foreground">
              {gg.has_secret ? `Client Secret 已设置（… ${gg.secret_last4}）` : "Client Secret 未设置"}
              {" · "}
              <a className="text-primary underline-offset-4 hover:underline" href="/auth/google">
                测试登录
              </a>
            </p>
            <Input value={ggId} onChange={(e) => setGgId(e.target.value)} placeholder="Client ID" autoComplete="off" />
            <Input
              type="password"
              value={ggSecret}
              onChange={(e) => setGgSecret(e.target.value)}
              placeholder="Client Secret（已设置时留空不改）"
              autoComplete="off"
            />
          </div>
          <div className="flex flex-col gap-3">
            <Label>登录白名单</Label>
            <Input
              value={allowGh}
              onChange={(e) => setAllowGh(e.target.value)}
              placeholder="GitHub 用户名，逗号分隔"
              autoComplete="off"
            />
            <Input
              value={allowGg}
              onChange={(e) => setAllowGg(e.target.value)}
              placeholder="Google 邮箱，逗号分隔"
              autoComplete="off"
            />
            <p className="text-xs text-muted-foreground">只有白名单里的账号能登录。</p>
          </div>
        </CardContent>
      </Card>

      {/* 存储策略 */}
      <Card>
        <CardHeader>
          <CardTitle>存储策略</CardTitle>
          <CardDescription>写满到停写线就只读不写，不会自动扩容扣费。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="flex flex-wrap items-center gap-2">
            <Label htmlFor="frac" className="w-24 shrink-0">
              停写线
            </Label>
            <Input id="frac" className="w-24" value={fracPct} onChange={(e) => setFracPct(e.target.value)} inputMode="decimal" />
            <span className="text-sm text-muted-foreground">%（50–95，默认 85；用到这里就只读不写）</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Label htmlFor="trash-days" className="w-24 shrink-0">
              回收站保留
            </Label>
            <Input id="trash-days" className="w-24" value={trashDays} onChange={(e) => setTrashDays(e.target.value)} inputMode="numeric" />
            <span className="text-sm text-muted-foreground">天（1–90，默认 7）</span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <Label htmlFor="verify">上传完成时 HEAD 核对远端文件大小</Label>
            <Switch id="verify" checked={verify} onCheckedChange={setVerify} />
          </div>
        </CardContent>
      </Card>

      {/* WebDAV */}
      <Card>
        <CardHeader>
          <CardTitle>WebDAV</CardTitle>
          <CardDescription>用 rclone、Finder 或 Windows 资源管理器像本地磁盘一样访问文件。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="flex items-center justify-between gap-2">
            <Label htmlFor="dav-enabled">启用 WebDAV</Label>
            <Switch id="dav-enabled" checked={davEnabled} onCheckedChange={setDavEnabled} />
          </div>
          <p className="text-sm">
            挂载地址 <span className="text-muted-foreground">固定为 /dav（{davMountURL()}）</span>
          </p>
          <div className="flex flex-col gap-3">
            <Input value={davUsername} onChange={(e) => setDavUsername(e.target.value)} placeholder="用户名" autoComplete="off" />
            <Input
              type="password"
              value={davPassword}
              onChange={(e) => setDavPassword(e.target.value)}
              placeholder="密码（已设置时留空不改）"
              autoComplete="off"
            />
            <p className="text-xs text-muted-foreground">
              {dv.has_password ? `密码已设置（… ${dv.password_last4}）` : "未设置密码"}
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Label className="w-24 shrink-0">存储来源</Label>
            <Select value={davBackend} onValueChange={setDavBackend}>
              <SelectTrigger className="w-64">
                <SelectValue placeholder="自动（最佳适配）" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="">自动（最佳适配）</SelectItem>
                {backends.map((b) => (
                  <SelectItem key={b} value={b}>
                    {b}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <span className="text-sm text-muted-foreground">（自动 = 与网页上传一样的最佳适配；指定后端则 WebDAV 上传只进该后端）</span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <Label htmlFor="dav-relay" className="leading-snug">
              服务器中转上传（默认开；关掉后 PUT 返回 307 跳到预签名地址，Finder 等客户端不跟随 307 重发正文，基本不可用）
            </Label>
            <Switch id="dav-relay" checked={davRelay} onCheckedChange={setDavRelay} />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Label htmlFor="dav-max" className="w-24 shrink-0">
              单次上传上限
            </Label>
            <Input id="dav-max" className="w-24" value={davMaxMB} onChange={(e) => setDavMaxMB(e.target.value)} inputMode="numeric" />
            <span className="text-sm text-muted-foreground">MB（默认 5120，即 5 GiB；超过走分片上传的网页端）</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Label htmlFor="dav-lock" className="w-24 shrink-0">
              锁超时
            </Label>
            <Input id="dav-lock" className="w-24" value={davLockTimeout} onChange={(e) => setDavLockTimeout(e.target.value)} inputMode="numeric" />
            <span className="text-sm text-muted-foreground">秒（60–86400，默认 3600）</span>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Label className="w-24 shrink-0">PROPFIND 最大深度</Label>
            <Select value={davMaxDepth} onValueChange={setDavMaxDepth}>
              <SelectTrigger className="w-64">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="0">0（仅自身）</SelectItem>
                <SelectItem value="1">1（自身 + 直接子项）</SelectItem>
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-col gap-2">
            <p className="text-sm text-muted-foreground">用法（启用后）：</p>
            <pre className="whitespace-pre-wrap break-all rounded-md bg-muted p-3 text-xs">{davUsage()}</pre>
            <div>
              <Button variant="outline" onClick={() => void copyRclone()}>
                {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
                {copied ? "已复制" : "复制 rclone 配置"}
              </Button>
              {copied && <span className="ml-2 text-xs text-muted-foreground">已复制（pass 需自行填入，见注释）</span>}
            </div>
          </div>
        </CardContent>
      </Card>

      <div className="flex items-center gap-3">
        <Button onClick={() => void doSave()} disabled={saving}>
          {saving ? "保存中…" : "保存设置"}
        </Button>
        {savedMsg && <span className="text-sm text-muted-foreground">{savedMsg}</span>}
      </div>
      <p className="text-sm text-muted-foreground">
        元数据存储后端（SQLite / MySQL / Postgres / Redis）的切换需要重启服务，不在这里改：改环境变量 FREEPOOL_STORE
        后重启。
      </p>
    </div>
  );
}
