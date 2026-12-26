// Settings page (v0.14.0). Only these cards: 登录 (OAuth +
// allowlist), 存储策略, WebDAV, 系统 （审计日志入口）, 账号安全.
// No 外部存储配置 / Telegram Bot / API 令牌 / 设备配额.
// Layout: left column WebDAV, 账号安全, 登录方式; right column
// 存储策略, 系统.
import { Check, ChevronRight, Copy, Github, ScrollText } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { toast } from "sonner";

import type { View } from "@/components/layout";

import { Badge } from "@/components/ui/badge";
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
import {
  changePassword,
  changeUsername,
  fetchAudit,
  fetchAuthMe,
  fetchQuota,
  fetchSettings,
  fetchVersion,
  getUsername,
  saveSettings,
  setUsername,
} from "@/lib/api";
import type { AuditEntry, SettingsResponse } from "@/lib/types";
import { fmtTime } from "@/lib/utils";

const DEFAULT_MAX_MB = 5 * 1024;

function davMountURL() {
  return `${window.location.origin}/dav/`;
}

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

export function SettingsPage({
  refreshTick,
  onLoaded,
  onNavigate,
}: {
  refreshTick: number;
  onLoaded: () => void;
  onNavigate?: (v: View) => void;
}) {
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
  const [davMaxMB, setDavMaxMB] = useState(String(DEFAULT_MAX_MB));
  const [davLockTimeout, setDavLockTimeout] = useState("3600");
  const [davMaxDepth, setDavMaxDepth] = useState("1");
  const [copied, setCopied] = useState(false);
  const [copiedMount, setCopiedMount] = useState(false);
  const davPasswordRef = useRef<HTMLInputElement>(null);
  const ghAllowRef = useRef<HTMLInputElement>(null);

  // Audit preview for the 系统 card.
  const [auditTotal, setAuditTotal] = useState<number | null>(null);
  const [auditPreview, setAuditPreview] = useState<AuditEntry[]>([]);

  // v0.14.2: build version (null + !versionKnown = still loading;
  // null + versionKnown = the call failed, hide the row).
  const [version, setVersion] = useState<string | null>(null);
  const [versionKnown, setVersionKnown] = useState(false);

  // 账号安全 card.
  const [currentUsername, setCurrentUsername] = useState(getUsername());
  const [newUsername, setNewUsername] = useState("");
  const [usernameBusy, setUsernameBusy] = useState(false);
  const [usernameMsg, setUsernameMsg] = useState("");
  const [curPassword, setCurPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [passwordBusy, setPasswordBusy] = useState(false);
  const [passwordMsg, setPasswordMsg] = useState("");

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
    setDavMaxMB(String(Math.round((dv.max_upload_bytes || 5 * 1024 * 1024 * 1024) / 1024 / 1024)));
    setDavLockTimeout(String(dv.lock_timeout_seconds || 3600));
    setDavMaxDepth(String(dv.max_depth == null ? 1 : dv.max_depth));
    setDavBackend(dv.backend || "");
    setSavedMsg("");
  };

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [d, q, me, ver] = await Promise.all([
        fetchSettings(),
        fetchQuota(),
        fetchAuthMe().catch(() => null),
        fetchVersion().catch(() => null),
      ]);
      applySettings(d);
      setBackends((q.backends || []).map((b) => b.name));
      setCurrentUsername(me?.username || getUsername());
      setVersion(ver?.version || null);
      setVersionKnown(true);
      onLoaded();
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
    try {
      const a = await fetchAudit({ limit: 100 });
      setAuditPreview((a.entries || []).slice(0, 4));
      setAuditTotal(a.total ?? (a.entries || []).length);
    } catch {
      setAuditPreview([]);
      setAuditTotal(null);
    }
  }, [onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  const doSave = async () => {
    const frac = parseFloat(fracPct) / 100;
    if (!(frac >= 0.5 && frac <= 0.98)) {
      toast.error("停写线要在 50–98 之间。");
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

  const passwordValid =
    curPassword.length > 0 && newPassword.length >= 8 && newPassword === confirmPassword;
  const passwordError =
    newPassword.length > 0 && newPassword.length < 8
      ? "新密码至少 8 个字符。"
      : confirmPassword.length > 0 && newPassword !== confirmPassword
        ? "两次输入的新密码不一致。"
        : "";

  const doChangeUsername = async () => {
    const u = newUsername.trim();
    if (!u) return;
    if (!curPassword) {
      toast.error("请输入当前密码。");
      return;
    }
    setUsernameBusy(true);
    setUsernameMsg("");
    try {
      await changeUsername(u, curPassword);
      setUsername(u);
      // Refresh the displayed current username from the server.
      try {
        const me = await fetchAuthMe();
        setCurrentUsername(me.username || u);
      } catch {
        setCurrentUsername(u);
      }
      setNewUsername("");
      setUsernameMsg("用户名已修改。");
      toast.success("用户名已修改");
    } catch (e) {
      toast.error(`修改失败：${(e as Error).message}`);
    } finally {
      setUsernameBusy(false);
    }
  };

  const doChangePassword = async () => {
    if (!passwordValid) return;
    setPasswordBusy(true);
    setPasswordMsg("");
    try {
      await changePassword(curPassword, newPassword);
      setCurPassword("");
      setNewPassword("");
      setConfirmPassword("");
      setPasswordMsg("密码已修改。");
      toast.success("密码已修改");
    } catch (e) {
      toast.error(`修改失败：${(e as Error).message}`);
    } finally {
      setPasswordBusy(false);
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

  const copyMountURL = async () => {
    try {
      await navigator.clipboard.writeText(davMountURL());
      setCopiedMount(true);
      setTimeout(() => setCopiedMount(false), 3000);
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

  const loginCard = (
    <Card>
      <CardHeader>
        <CardTitle>登录</CardTitle>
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
          <p className="text-xs text-muted-foreground">
            白名单：
            {(settings.allowlist.github || []).length > 0
              ? settings.allowlist.github.join(", ")
              : "未设置"}
          </p>
        </div>
        <div className="flex flex-col gap-3">
          <div className="flex items-center justify-between gap-2">
            <Label className="flex items-center gap-2">
              <GoogleG className="size-4" />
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
          <p className="text-xs text-muted-foreground">
            白名单：
            {(settings.allowlist.google || []).length > 0
              ? settings.allowlist.google.join(", ")
              : "未设置"}
          </p>
        </div>
        <div className="flex flex-col gap-3">
          <div className="flex items-center justify-between gap-2">
            <Label>登录白名单</Label>
            <Button variant="outline" size="sm" onClick={() => ghAllowRef.current?.focus()}>
              编辑
            </Button>
          </div>
          <Input
            ref={ghAllowRef}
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
        </div>
      </CardContent>
    </Card>
  );

  const webdavCard = (
    <Card>
      <CardHeader>
        <CardTitle>WebDAV</CardTitle>
        <CardDescription>通过 WebDAV 挂载访问文件。</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="flex items-center justify-between gap-2">
          <Label htmlFor="dav-enabled">启用 WebDAV</Label>
          <Switch id="dav-enabled" checked={davEnabled} onCheckedChange={setDavEnabled} />
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <p className="text-sm">
            挂载地址 <span className="text-muted-foreground">固定为 /dav（{davMountURL()}）</span>
          </p>
          <Button variant="outline" size="sm" onClick={() => void copyMountURL()}>
            {copiedMount ? <Check className="size-4" /> : <Copy className="size-4" />}
            {copiedMount ? "已复制" : "复制挂载地址"}
          </Button>
        </div>
        <div className="flex flex-col gap-3">
          <Input value={davUsername} onChange={(e) => setDavUsername(e.target.value)} placeholder="用户名" autoComplete="off" />
          <Input
            ref={davPasswordRef}
            type="password"
            value={davPassword}
            onChange={(e) => setDavPassword(e.target.value)}
            placeholder="密码（已设置时留空不改）"
            autoComplete="off"
          />
          <div className="flex flex-wrap items-center gap-2">
            <p className="text-xs text-muted-foreground">
              {dv.has_password ? `密码已设置（… ${dv.password_last4}）` : "未设置密码"}
            </p>
            <Button variant="outline" size="sm" onClick={() => davPasswordRef.current?.focus()}>
              修改密码
            </Button>
          </div>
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
          <span className="text-sm text-muted-foreground">自动选择后端。</span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Label htmlFor="dav-max" className="w-24 shrink-0">
            单次上传上限
          </Label>
          <Input id="dav-max" className="w-24" value={davMaxMB} onChange={(e) => setDavMaxMB(e.target.value)} inputMode="numeric" />
          <span className="text-sm text-muted-foreground">MB（默认 5120，即 5 GiB）</span>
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
  );

  const accountCard = (
    <Card>
      <CardHeader>
        <CardTitle>账号安全</CardTitle>
        <CardDescription>网页登录账号与 WebDAV 用户名、密码是独立的。</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-6">
        <div className="flex flex-col gap-3">
          <p className="text-sm">
            当前用户名 <span className="font-medium">{currentUsername}</span>
          </p>
          <Label htmlFor="acct-new-username">新用户名</Label>
          <Input
            id="acct-new-username"
            value={newUsername}
            onChange={(e) => setNewUsername(e.target.value)}
            placeholder="输入新用户名"
            autoComplete="off"
          />
          <div>
            <Button
              variant="outline"
              disabled={usernameBusy || !newUsername.trim()}
              onClick={() => void doChangeUsername()}
            >
              {usernameBusy ? "保存中…" : "保存用户名"}
            </Button>
            {usernameMsg && <span className="ml-2 text-sm text-muted-foreground">{usernameMsg}</span>}
          </div>
        </div>
        <div className="flex flex-col gap-3">
          <Label htmlFor="acct-cur-password">当前密码</Label>
          <Input
            id="acct-cur-password"
            type="password"
            value={curPassword}
            onChange={(e) => setCurPassword(e.target.value)}
            autoComplete="current-password"
          />
          <Label htmlFor="acct-new-password">新密码</Label>
          <Input
            id="acct-new-password"
            type="password"
            value={newPassword}
            onChange={(e) => setNewPassword(e.target.value)}
            autoComplete="new-password"
          />
          <Label htmlFor="acct-confirm-password">确认新密码</Label>
          <Input
            id="acct-confirm-password"
            type="password"
            value={confirmPassword}
            onChange={(e) => setConfirmPassword(e.target.value)}
            autoComplete="new-password"
          />
          {passwordError && <p className="text-sm text-destructive">{passwordError}</p>}
          <div>
            <Button
              variant="outline"
              disabled={!passwordValid || passwordBusy}
              onClick={() => void doChangePassword()}
            >
              {passwordBusy ? "保存中…" : "修改密码"}
            </Button>
            {passwordMsg && <span className="ml-2 text-sm text-muted-foreground">{passwordMsg}</span>}
          </div>
        </div>
      </CardContent>
    </Card>
  );

  const policyCard = (
    <Card>
      <CardHeader>
        <CardTitle>存储策略</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="flex flex-wrap items-center gap-2">
          <Label htmlFor="frac" className="w-24 shrink-0">
            停写线
          </Label>
          <input
            id="frac"
            type="range"
            min={50}
            max={98}
            value={fracPct}
            onChange={(e) => setFracPct(e.target.value)}
            className="w-48 accent-primary"
          />
          <span className="text-sm font-medium tabular-nums">{fracPct}%</span>
          <span className="text-sm text-muted-foreground">（50–98，默认 85）</span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <Label className="w-24 shrink-0">放置策略</Label>
          <Badge>最佳适配</Badge>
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
        <div>
          <Button onClick={() => void doSave()} disabled={saving}>
            {saving ? "保存中…" : "保存策略"}
          </Button>
        </div>
      </CardContent>
    </Card>
  );

  const systemCard = (
    <Card>
      <CardHeader>
        <CardTitle>系统</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <button
          onClick={() => onNavigate?.("audit")}
          className="flex w-full items-center gap-3 rounded-lg px-2 py-2 text-left text-sm transition-colors hover:bg-accent"
        >
          <ScrollText className="size-4 shrink-0 text-muted-foreground" />
          <span className="flex-1">
            <span className="block font-medium">审计日志</span>
            <span className="block text-xs text-muted-foreground">
              {auditTotal == null ? "查看操作记录" : `共 ${auditTotal} 条记录`}
            </span>
          </span>
          <ChevronRight className="size-4 shrink-0 text-muted-foreground" />
        </button>
        {auditPreview.length > 0 && (
          <div className="flex flex-col gap-1 border-t pt-2">
            {auditPreview.map((e) => (
              <div key={e.id} className="flex items-center gap-2 px-2 py-1 text-xs">
                <span className="shrink-0 text-muted-foreground tabular-nums">{fmtTime(e.ts)}</span>
                <code className="shrink-0 rounded bg-muted px-1 py-0.5">{e.action}</code>
                <span className="min-w-0 flex-1 truncate">{e.name || e.file_id || ""}</span>
                {e.result === "ok" ? (
                  <Badge className="shrink-0">成功</Badge>
                ) : (
                  <Badge variant="destructive" className="shrink-0">失败</Badge>
                )}
              </div>
            ))}
          </div>
        )}
        <div>
          <Button variant="outline" size="sm" onClick={() => onNavigate?.("audit")}>
            查看全部
          </Button>
        </div>
        {(!versionKnown || version) && (
          <p className="border-t px-2 pt-2 text-sm text-muted-foreground">
            版本 FreePool {versionKnown ? version : "…"}
          </p>
        )}
      </CardContent>
    </Card>
  );

  return (
    <div className="flex flex-col gap-6">
      <div>
        <h1 className="text-2xl font-semibold tracking-tight">设置</h1>
        <p className="mt-1 text-sm text-muted-foreground">账号安全、接入方式与存储策略</p>
      </div>
      <div className="grid gap-6 lg:grid-cols-2">
        <div className="flex flex-col gap-6">
          {webdavCard}
          {accountCard}
          {loginCard}
        </div>
        <div className="flex flex-col gap-6">
          {policyCard}
          {systemCard}
        </div>
      </div>

      <div className="flex items-center gap-3">
        <Button onClick={() => void doSave()} disabled={saving}>
          {saving ? "保存中…" : "保存设置"}
        </Button>
        {savedMsg && <span className="text-sm text-muted-foreground">{savedMsg}</span>}
      </div>
    </div>
  );
}
