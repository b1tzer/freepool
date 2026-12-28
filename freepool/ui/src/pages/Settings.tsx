// Settings page (redesigned).
//
// Layout: left sticky sidebar nav (5 sections) + single-column
// content, max-width 768px; on narrow screens (<=860px) the nav
// becomes a sticky horizontal bar and the content stacks.
// Section order: 账号安全 → 登录方式 → WebDAV → 存储策略 → 系统.
// Save model: one save per section (Account has two independent
// saves); there is no global save button. The backend merges
// settings on POST /api/settings, so each section save sends only
// its own fields, and the other sections' unsaved edits are kept
// (their state is not re-applied from the response).
import {
  Check,
  ChevronDown,
  Copy,
  Database,
  ExternalLink,
  Github,
  Globe,
  LogIn,
  ScrollText,
  ShieldCheck,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";
import { toast } from "sonner";

import type { View } from "@/components/layout";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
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
import { cn, fmtTime } from "@/lib/utils";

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

type SaveSection = "login" | "webdav" | "storage";
type UsageTab = "rclone" | "finder" | "curl";

const SECTIONS = [
  { id: "account", label: "账号安全", icon: ShieldCheck },
  { id: "login", label: "登录方式", icon: LogIn },
  { id: "webdav", label: "WebDAV", icon: Globe },
  { id: "storage", label: "存储策略", icon: Database },
  { id: "system", label: "系统", icon: ScrollText },
] as const;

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
  const [savingSection, setSavingSection] = useState<SaveSection | null>(null);
  const [savedSection, setSavedSection] = useState<SaveSection | null>(null);
  const savedTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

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
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  // WebDAV 用法 (collapsible tabs).
  const [usageOpen, setUsageOpen] = useState(false);
  const [usageTab, setUsageTab] = useState<UsageTab>("rclone");

  // Sidebar scroll-spy.
  const [activeSection, setActiveSection] = useState<string>("account");

  // Audit preview for the 系统 section.
  const [auditTotal, setAuditTotal] = useState<number | null>(null);
  const [auditPreview, setAuditPreview] = useState<AuditEntry[]>([]);

  // v0.14.2: build version (null + !versionKnown = still loading;
  // null + versionKnown = the call failed, hide the row).
  const [version, setVersion] = useState<string | null>(null);
  const [versionKnown, setVersionKnown] = useState(false);

  // 账号安全 section. The username card and the password card each
  // have their own current-password field (they are independent
  // credential operations).
  const [currentUsername, setCurrentUsername] = useState(getUsername());
  const [newUsername, setNewUsername] = useState("");
  const [usernameCurPassword, setUsernameCurPassword] = useState("");
  const [usernameBusy, setUsernameBusy] = useState(false);
  const [usernameMsg, setUsernameMsg] = useState("");
  const [passwordCurPassword, setPasswordCurPassword] = useState("");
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
  };

  // Per-section apply: after a section save, only that section's
  // state is refreshed from the response, so unsaved edits in the
  // other sections are kept.
  const applyLoginSettings = (d: SettingsResponse) => {
    setSettings(d);
    setGhEnabled(!!d.github.enabled);
    setGhId(d.github.client_id || "");
    setGhSecret("");
    setGgEnabled(!!d.google.enabled);
    setGgId(d.google.client_id || "");
    setGgSecret("");
    setAllowGh((d.allowlist.github || []).join(", "));
    setAllowGg((d.allowlist.google || []).join(", "));
  };

  const applyWebdavSettings = (d: SettingsResponse) => {
    setSettings(d);
    const dv = d.webdav || {};
    setDavEnabled(!!dv.enabled);
    setDavUsername(dv.username || "");
    setDavPassword("");
    setDavMaxMB(String(Math.round((dv.max_upload_bytes || 5 * 1024 * 1024 * 1024) / 1024 / 1024)));
    setDavLockTimeout(String(dv.lock_timeout_seconds || 3600));
    setDavMaxDepth(String(dv.max_depth == null ? 1 : dv.max_depth));
    setDavBackend(dv.backend || "");
  };

  const applyStorageSettings = (d: SettingsResponse) => {
    setSettings(d);
    setVerify(!!d.verify_on_complete);
    setFracPct(String(Math.round(d.write_stop_fraction * 100)));
    setTrashDays(String(d.trash_retention_days));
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

  // Clear the saved-flash timer on unmount.
  useEffect(() => {
    return () => {
      if (savedTimerRef.current) clearTimeout(savedTimerRef.current);
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    };
  }, []);

  // Scroll-spy: highlight the nav item for the section in view.
  // Runs once the sections exist (after loading finishes).
  useEffect(() => {
    if (loading) return;
    const els = SECTIONS.map((s) => document.getElementById(s.id)).filter(
      (el): el is HTMLElement => !!el,
    );
    if (els.length === 0) return;
    const obs = new IntersectionObserver(
      (entries) => {
        for (const e of entries) {
          if (e.isIntersecting) setActiveSection(e.target.id);
        }
      },
      { rootMargin: "-20% 0px -65% 0px" },
    );
    els.forEach((el) => obs.observe(el));
    return () => obs.disconnect();
  }, [loading]);

  const scrollToSection = (id: string) => {
    setActiveSection(id);
    document.getElementById(id)?.scrollIntoView({ behavior: "smooth" });
  };

  const flashSaved = (section: SaveSection) => {
    setSavedSection(section);
    if (savedTimerRef.current) clearTimeout(savedTimerRef.current);
    savedTimerRef.current = setTimeout(() => setSavedSection(null), 3000);
  };

  // Per-section saves. The backend merges on POST /api/settings,
  // so each sends only its own fields.
  const doSaveLogin = async () => {
    setSavingSection("login");
    try {
      const d = await saveSettings({
        github: { enabled: ghEnabled, client_id: ghId.trim(), client_secret: ghSecret },
        google: { enabled: ggEnabled, client_id: ggId.trim(), client_secret: ggSecret },
        allowlist: { github: allowGh, google: allowGg },
      });
      applyLoginSettings(d);
      flashSaved("login");
      toast.success("已保存");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSavingSection(null);
    }
  };

  const doSaveWebdav = async () => {
    const lockTimeout = parseInt(davLockTimeout, 10);
    if (!(lockTimeout >= 60 && lockTimeout <= 86400)) {
      toast.error("锁超时要在 60–86400 秒之间。");
      return;
    }
    setSavingSection("webdav");
    try {
      const d = await saveSettings({
        webdav: {
          enabled: davEnabled,
          username: davUsername.trim(),
          password: davPassword,
          backend: davBackend,
          max_upload_bytes: Math.round(parseFloat(davMaxMB) * 1024 * 1024) || 5 * 1024 * 1024 * 1024,
          lock_timeout_seconds: lockTimeout,
          max_depth: parseInt(davMaxDepth, 10),
        },
      });
      applyWebdavSettings(d);
      flashSaved("webdav");
      toast.success("已保存");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSavingSection(null);
    }
  };

  const doSaveStorage = async () => {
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
    setSavingSection("storage");
    try {
      const d = await saveSettings({
        verify_on_complete: verify,
        write_stop_fraction: frac,
        trash_retention_days: days,
      });
      applyStorageSettings(d);
      flashSaved("storage");
      toast.success("已保存");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSavingSection(null);
    }
  };

  const passwordValid =
    passwordCurPassword.length > 0 && newPassword.length >= 8 && newPassword === confirmPassword;
  const passwordHint =
    newPassword.length > 0 && newPassword.length < 8
      ? { text: "新密码至少 8 个字符。", tone: "red" as const }
      : confirmPassword.length > 0 && newPassword !== confirmPassword
        ? { text: "两次输入的新密码不一致。", tone: "red" as const }
        : newPassword.length >= 8 && confirmPassword.length > 0 && newPassword === confirmPassword
          ? { text: "两次输入的新密码一致。", tone: "green" as const }
          : null;

  const doChangeUsername = async () => {
    const u = newUsername.trim();
    if (!u) return;
    if (!usernameCurPassword) {
      toast.error("请输入当前密码。");
      return;
    }
    setUsernameBusy(true);
    setUsernameMsg("");
    try {
      await changeUsername(u, usernameCurPassword);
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
      await changePassword(passwordCurPassword, newPassword);
      setPasswordCurPassword("");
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

  // ---- copy helpers ----
  const copyText = async (text: string, key: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
      copyTimerRef.current = setTimeout(() => setCopiedKey(null), 3000);
    } catch (e) {
      toast.error(`复制失败：${(e as Error).message}`);
    }
  };

  const copyMountURL = () => void copyText(davMountURL(), "mount");

  // ---- WebDAV 用法 tab content ----
  const davUser = davUsername.trim() || "dav";
  const rcloneTabText = () =>
    `rclone config create freepool webdav url ${davMountURL()} user ${davUser} pass $(rclone obscure '密码')\n` +
    `rclone ls freepool:`;
  const curlTabText = () =>
    `curl -u ${davUser}:密码 -X PROPFIND ${davMountURL()}\n` +
    `curl -u ${davUser}:密码 -T 本地文件 ${davMountURL()}目标路径`;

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

  const saveButton = (section: SaveSection, onSave: () => void) => (
    <Button onClick={onSave} disabled={savingSection === section}>
      {savingSection === section ? (
        "保存中…"
      ) : savedSection === section ? (
        <>
          <Check className="size-4" />
          已保存
        </>
      ) : (
        "保存更改"
      )}
    </Button>
  );

  // ---- 账号安全 ----
  const usernameCard = (
    <Card className="gap-0 py-0">
      <CardContent className="flex flex-col gap-4 p-4">
        <div className="flex items-start justify-between gap-2">
          <div>
            <p className="text-sm font-medium">用户名</p>
            <p className="mt-0.5 text-xs text-muted-foreground">
              当前用户名为 {currentUsername}，用于密码登录。
            </p>
          </div>
          <Badge variant="secondary" className="shrink-0">
            当前账号
          </Badge>
        </div>
        <div className="h-px bg-border" />
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="acct-new-username">新用户名</Label>
            <Input
              id="acct-new-username"
              value={newUsername}
              onChange={(e) => setNewUsername(e.target.value)}
              placeholder="输入新用户名"
              autoComplete="off"
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="acct-username-cur-password">当前密码</Label>
            <Input
              id="acct-username-cur-password"
              type="password"
              value={usernameCurPassword}
              onChange={(e) => setUsernameCurPassword(e.target.value)}
              autoComplete="current-password"
            />
          </div>
        </div>
      </CardContent>
      <div className="flex items-center justify-between gap-2 rounded-b-xl border-t bg-muted/45 px-4 py-3">
        <span className="text-xs text-muted-foreground">
          {usernameMsg || "修改用户名后，登录时请使用新用户名。"}
        </span>
        <Button
          onClick={() => void doChangeUsername()}
          disabled={usernameBusy || !newUsername.trim() || !usernameCurPassword}
        >
          {usernameBusy ? "保存中…" : "保存用户名"}
        </Button>
      </div>
    </Card>
  );

  const passwordCard = (
    <Card className="gap-0 py-0">
      <CardContent className="flex flex-col gap-4 p-4">
        <div>
          <p className="text-sm font-medium">密码</p>
          <p className="mt-0.5 text-xs text-muted-foreground">修改后，其他设备的登录会话将失效。</p>
        </div>
        <div className="h-px bg-border" />
        <div className="flex flex-col gap-1.5">
          <Label htmlFor="acct-cur-password">当前密码</Label>
          <Input
            id="acct-cur-password"
            type="password"
            value={passwordCurPassword}
            onChange={(e) => setPasswordCurPassword(e.target.value)}
            autoComplete="current-password"
          />
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="acct-new-password">新密码</Label>
            <Input
              id="acct-new-password"
              type="password"
              value={newPassword}
              onChange={(e) => setNewPassword(e.target.value)}
              autoComplete="new-password"
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="acct-confirm-password">确认新密码</Label>
            <Input
              id="acct-confirm-password"
              type="password"
              value={confirmPassword}
              onChange={(e) => setConfirmPassword(e.target.value)}
              autoComplete="new-password"
            />
          </div>
        </div>
        {passwordHint && (
          <p
            className={cn(
              "text-xs",
              passwordHint.tone === "red" ? "text-destructive" : "text-green-600 dark:text-green-400",
            )}
          >
            {passwordHint.text}
          </p>
        )}
      </CardContent>
      <div className="flex items-center justify-between gap-2 rounded-b-xl border-t bg-muted/45 px-4 py-3">
        <span className="text-xs text-muted-foreground">
          {passwordMsg || "建议使用与其他服务不同的密码。"}
        </span>
        <Button
          onClick={() => void doChangePassword()}
          disabled={!passwordValid || passwordBusy}
        >
          {passwordBusy ? "保存中…" : "修改密码"}
        </Button>
      </div>
    </Card>
  );

  // ---- 登录方式 ----
  const providerCard = (
    kind: "github" | "google",
    enabled: boolean,
    setEnabled: (v: boolean) => void,
    clientId: string,
    setClientId: (v: string) => void,
    secret: string,
    setSecret: (v: string) => void,
    hasSecret: boolean,
    secretLast4: string | undefined,
    name: string,
    desc: string,
    icon: ReactNode,
    testHref: string,
  ) => (
    <Card className="gap-0 py-0">
      <CardContent className="flex flex-col gap-4 p-4">
        <div className="flex items-start justify-between gap-2">
          <div className="flex min-w-0 items-center gap-3">
            <span className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-muted">
              {icon}
            </span>
            <div className="min-w-0">
              <p className="flex flex-wrap items-center gap-2 text-sm font-medium">
                {name}
                {hasSecret && (
                  <Badge className="border-green-600/20 bg-green-600/10 text-green-700 dark:border-green-400/20 dark:bg-green-400/10 dark:text-green-400">
                    已设置
                  </Badge>
                )}
              </p>
              <p className="mt-0.5 text-xs text-muted-foreground">{desc}</p>
            </div>
          </div>
          <Switch
            checked={enabled}
            onCheckedChange={setEnabled}
            aria-label={`启用 ${name} 登录`}
          />
        </div>
        <div className={cn("flex flex-col gap-3", !enabled && "pointer-events-none opacity-45")}>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${kind}-client-id`}>Client ID</Label>
            <Input
              id={`${kind}-client-id`}
              value={clientId}
              onChange={(e) => setClientId(e.target.value)}
              placeholder="Client ID"
              autoComplete="off"
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${kind}-client-secret`}>Client Secret</Label>
            <Input
              id={`${kind}-client-secret`}
              type="password"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
              placeholder="Client Secret（已设置时留空不改）"
              autoComplete="off"
            />
            <p className="text-xs text-muted-foreground">
              {hasSecret
                ? `已设置（… ${secretLast4}），输入新值可覆盖现有密钥。`
                : "未设置"}
            </p>
          </div>
          <div>
            <a
              className="inline-flex items-center gap-1 text-sm text-primary underline-offset-4 hover:underline"
              href={testHref}
            >
              测试登录
              <ExternalLink className="size-3.5" />
            </a>
          </div>
        </div>
      </CardContent>
    </Card>
  );

  const allowlistCard = (
    <Card className="gap-0 py-0">
      <CardContent className="flex flex-col gap-4 p-4">
        <div>
          <p className="text-sm font-medium">登录白名单</p>
          <p className="mt-0.5 text-xs text-muted-foreground">
            仅白名单内的账号可通过第三方登录访问，多个值以英文逗号分隔。
          </p>
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="allow-gh">GitHub 用户名</Label>
            <Input
              id="allow-gh"
              value={allowGh}
              onChange={(e) => setAllowGh(e.target.value)}
              placeholder="GitHub 用户名，逗号分隔"
              autoComplete="off"
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="allow-gg">Google 邮箱</Label>
            <Input
              id="allow-gg"
              value={allowGg}
              onChange={(e) => setAllowGg(e.target.value)}
              placeholder="Google 邮箱，逗号分隔"
              autoComplete="off"
            />
          </div>
        </div>
      </CardContent>
    </Card>
  );

  // ---- WebDAV ----
  const webdavCard = (
    <Card className="gap-0 py-0">
      <CardContent className="flex flex-col gap-4 p-4">
        <div className="flex items-start justify-between gap-2">
          <div>
            <p className="text-sm font-medium">启用 WebDAV</p>
            <p className="mt-0.5 text-xs text-muted-foreground">允许通过 WebDAV 客户端访问文件。</p>
          </div>
          <Switch
            id="dav-enabled"
            checked={davEnabled}
            onCheckedChange={setDavEnabled}
            aria-label="启用 WebDAV"
          />
        </div>
        <div className={cn("flex flex-col gap-4", !davEnabled && "pointer-events-none opacity-45")}>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="dav-mount">挂载地址</Label>
            <div className="flex gap-2">
              <Input id="dav-mount" value={davMountURL()} readOnly className="min-w-0 flex-1" />
              <Button variant="outline" onClick={copyMountURL} className="shrink-0">
                {copiedKey === "mount" ? <Check className="size-4" /> : <Copy className="size-4" />}
                {copiedKey === "mount" ? "已复制" : "复制"}
              </Button>
            </div>
            <p className="text-xs text-muted-foreground">挂载地址固定为 /dav。</p>
          </div>
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="dav-username">用户名</Label>
              <Input
                id="dav-username"
                value={davUsername}
                onChange={(e) => setDavUsername(e.target.value)}
                placeholder="用户名"
                autoComplete="off"
              />
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="dav-password">密码</Label>
              <Input
                id="dav-password"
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
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="dav-backend">写入后端</Label>
            <Select value={davBackend} onValueChange={setDavBackend}>
              <SelectTrigger id="dav-backend" className="w-full sm:w-64">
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
            <p className="text-xs text-muted-foreground">通过 WebDAV 上传的文件写入所选后端。</p>
          </div>
          <div className="grid gap-3 sm:grid-cols-3">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="dav-max">单次上传上限</Label>
              <div className="flex items-center gap-2">
                <Input
                  id="dav-max"
                  className="w-24"
                  value={davMaxMB}
                  onChange={(e) => setDavMaxMB(e.target.value)}
                  inputMode="numeric"
                />
                <span className="text-sm text-muted-foreground">MB</span>
              </div>
              <p className="text-xs text-muted-foreground">默认 5120，即 5 GiB。</p>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="dav-lock">锁超时</Label>
              <div className="flex items-center gap-2">
                <Input
                  id="dav-lock"
                  className="w-24"
                  value={davLockTimeout}
                  onChange={(e) => setDavLockTimeout(e.target.value)}
                  inputMode="numeric"
                />
                <span className="text-sm text-muted-foreground">秒</span>
              </div>
              <p className="text-xs text-muted-foreground">60–86400，默认 3600。</p>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="dav-depth">PROPFIND 最大深度</Label>
              <Select value={davMaxDepth} onValueChange={setDavMaxDepth}>
                <SelectTrigger id="dav-depth" className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="0">0（仅自身）</SelectItem>
                  <SelectItem value="1">1（自身 + 直接子项）</SelectItem>
                </SelectContent>
              </Select>
            </div>
          </div>
        </div>
        {/* 用法：可折叠，不参与保存 */}
        <div className="rounded-lg border">
          <button
            type="button"
            onClick={() => setUsageOpen((v) => !v)}
            aria-expanded={usageOpen}
            className="flex w-full items-center justify-between gap-2 px-4 py-3 text-sm font-medium"
          >
            用法
            <ChevronDown
              className={cn("size-4 shrink-0 transition-transform", usageOpen && "rotate-180")}
            />
          </button>
          {usageOpen && (
            <div className="border-t px-4 py-3">
              <div className="flex gap-1 rounded-lg bg-muted p-1" role="tablist" aria-label="用法">
                {(["rclone", "finder", "curl"] as const).map((t) => (
                  <button
                    key={t}
                    type="button"
                    role="tab"
                    aria-selected={usageTab === t}
                    onClick={() => setUsageTab(t)}
                    className={cn(
                      "flex-1 rounded-md px-3 py-1.5 text-sm transition-colors",
                      usageTab === t
                        ? "bg-background font-medium shadow-sm"
                        : "text-muted-foreground hover:text-foreground",
                    )}
                  >
                    {t === "rclone" ? "rclone" : t === "finder" ? "Finder" : "curl"}
                  </button>
                ))}
              </div>
              <div className="mt-3">
                {usageTab === "rclone" && (
                  <div>
                    <pre className="overflow-x-auto rounded-md bg-zinc-950 p-3 text-xs whitespace-pre text-zinc-100 dark:bg-zinc-900">
                      {rcloneTabText()}
                    </pre>
                    <Button
                      variant="outline"
                     
                      className="mt-2"
                      onClick={() => void copyText(rcloneTabText(), "rclone")}
                    >
                      {copiedKey === "rclone" ? (
                        <Check className="size-4" />
                      ) : (
                        <Copy className="size-4" />
                      )}
                      {copiedKey === "rclone" ? "已复制" : "复制"}
                    </Button>
                  </div>
                )}
                {usageTab === "finder" && (
                  <div>
                    <ol className="flex list-decimal flex-col gap-1.5 pl-5 text-sm">
                      <li>在访达中按 ⌘K，或前往 → 连接服务器。</li>
                      <li>输入挂载地址。</li>
                      <li>使用上面的 WebDAV 用户名和密码登录。</li>
                    </ol>
                    <pre className="mt-3 overflow-x-auto rounded-md bg-zinc-950 p-3 text-xs whitespace-pre text-zinc-100 dark:bg-zinc-900">
                      {davMountURL()}
                    </pre>
                    <Button
                      variant="outline"
                     
                      className="mt-2"
                      onClick={() => void copyText(davMountURL(), "finder")}
                    >
                      {copiedKey === "finder" ? (
                        <Check className="size-4" />
                      ) : (
                        <Copy className="size-4" />
                      )}
                      {copiedKey === "finder" ? "已复制" : "复制"}
                    </Button>
                  </div>
                )}
                {usageTab === "curl" && (
                  <div>
                    <pre className="overflow-x-auto rounded-md bg-zinc-950 p-3 text-xs whitespace-pre text-zinc-100 dark:bg-zinc-900">
                      {curlTabText()}
                    </pre>
                    <Button
                      variant="outline"
                     
                      className="mt-2"
                      onClick={() => void copyText(curlTabText(), "curl")}
                    >
                      {copiedKey === "curl" ? (
                        <Check className="size-4" />
                      ) : (
                        <Copy className="size-4" />
                      )}
                      {copiedKey === "curl" ? "已复制" : "复制"}
                    </Button>
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </CardContent>
      <div className="flex items-center justify-between gap-2 rounded-b-xl border-t bg-muted/45 px-4 py-3">
        <span className="text-xs text-muted-foreground">本区的更改在保存后生效。</span>
        {saveButton("webdav", () => void doSaveWebdav())}
      </div>
    </Card>
  );

  // ---- 存储策略 ----
  const policyCard = (
    <Card className="gap-0 py-0">
      <CardContent className="flex flex-col gap-4 p-4">
        <div className="flex flex-col gap-2">
          <div className="flex items-start justify-between gap-2">
            <div>
              <p className="text-sm font-medium">写入停止阈值</p>
              <p className="mt-0.5 text-xs text-muted-foreground">
                后端已用容量达到该比例后，停止向该后端写入。
              </p>
            </div>
            <span className="shrink-0 rounded-md bg-muted px-2 py-1 text-sm font-medium tabular-nums">
              {fracPct}%
            </span>
          </div>
          <input
            id="frac"
            type="range"
            min={50}
            max={98}
            step={1}
            value={fracPct}
            onChange={(e) => setFracPct(e.target.value)}
            className="w-full accent-primary"
            aria-label="写入停止阈值"
          />
          <div className="flex justify-between text-xs text-muted-foreground">
            <span>50%</span>
            <span>98%</span>
          </div>
        </div>
        <div className="h-px bg-border" />
        <div className="flex items-center justify-between gap-2">
          <div>
            <p className="text-sm font-medium">放置策略</p>
            <p className="mt-0.5 text-xs text-muted-foreground">
              根据各后端可用容量自动选择写入目标。
            </p>
          </div>
          <Badge className="shrink-0">最佳适配</Badge>
        </div>
        <div className="h-px bg-border" />
        <div className="flex items-center justify-between gap-2">
          <div>
            <p className="text-sm font-medium">回收站保留天数</p>
            <p className="mt-0.5 text-xs text-muted-foreground">超过保留天数的文件将被永久删除。</p>
          </div>
          <div className="flex shrink-0 items-center gap-2">
            <Input
              id="trash-days"
              className="w-24"
              value={trashDays}
              onChange={(e) => setTrashDays(e.target.value)}
              inputMode="numeric"
              min={1}
              max={90}
            />
            <span className="text-sm text-muted-foreground">天</span>
          </div>
        </div>
        <div className="h-px bg-border" />
        <div className="flex items-center justify-between gap-2">
          <div>
            <p className="text-sm font-medium">上传完成后校验</p>
            <p className="mt-0.5 text-xs text-muted-foreground">
              写入完成后校验文件完整性，校验失败时标记为异常。
            </p>
          </div>
          <Switch
            id="verify"
            checked={verify}
            onCheckedChange={setVerify}
            aria-label="上传完成后校验"
          />
        </div>
      </CardContent>
      <div className="flex items-center justify-between gap-2 rounded-b-xl border-t bg-muted/45 px-4 py-3">
        <span className="text-xs text-muted-foreground">本区的更改在保存后生效。</span>
        {saveButton("storage", () => void doSaveStorage())}
      </div>
    </Card>
  );

  // ---- 系统 ----
  const auditCard = (
    <Card className="gap-0 py-0">
      <CardContent className="flex flex-col gap-3 p-4">
        <div className="flex items-start justify-between gap-2">
          <div>
            <p className="text-sm font-medium">审计日志</p>
            <p className="mt-0.5 text-xs text-muted-foreground">
              {auditTotal == null
                ? "查看操作记录"
                : `共 ${auditTotal} 条记录，以下为最近 ${auditPreview.length} 条。`}
            </p>
          </div>
          <Button variant="outline" onClick={() => onNavigate?.("audit")}>
            查看全部
          </Button>
        </div>
        {auditPreview.length > 0 && (
          <div className="flex flex-col">
            <div className="hidden grid-cols-[132px_96px_minmax(0,1fr)_64px] gap-2 border-b px-2 pb-1.5 text-xs text-muted-foreground md:grid">
              <span>时间</span>
              <span>操作</span>
              <span>名称</span>
              <span className="text-right">结果</span>
            </div>
            {auditPreview.map((e) => (
              <div
                key={e.id}
                className="grid grid-cols-[minmax(0,1fr)_auto] gap-x-3 gap-y-0.5 border-b px-2 py-2 text-xs last:border-b-0 md:grid-cols-[132px_96px_minmax(0,1fr)_64px] md:items-center md:gap-2 md:py-1.5"
              >
                <span className="col-start-1 row-start-3 text-muted-foreground tabular-nums md:col-start-1 md:row-start-1">
                  {fmtTime(e.ts)}
                </span>
                <code className="col-start-1 row-start-1 w-fit shrink-0 rounded bg-muted px-1 py-0.5 md:col-start-2 md:row-start-1">
                  {e.action}
                </code>
                <span
                  className="col-start-1 row-start-2 min-w-0 truncate md:col-start-3 md:row-start-1"
                  title={e.name || e.file_id || ""}
                >
                  {e.name || e.file_id || ""}
                </span>
                <span className="col-start-2 row-start-1 justify-self-end md:col-start-4 md:row-start-1">
                  {e.result === "ok" ? (
                    <Badge className="shrink-0">成功</Badge>
                  ) : (
                    <Badge variant="destructive" className="shrink-0">
                      失败
                    </Badge>
                  )}
                </span>
              </div>
            ))}
          </div>
        )}
      </CardContent>
    </Card>
  );

  const versionCard = (
    <Card className="gap-0 py-0">
      <CardContent className="flex items-center justify-between gap-2 p-4">
        <div>
          <p className="text-sm font-medium">版本</p>
          <p className="mt-0.5 text-xs text-muted-foreground">当前运行版本。</p>
        </div>
        {(!versionKnown || version) && (
          <Badge variant="secondary" className="shrink-0">
            FreePool {versionKnown ? version : "…"}
          </Badge>
        )}
      </CardContent>
    </Card>
  );

  return (
    <div className="flex flex-col gap-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">设置</h1>
        <p className="mt-1 text-sm text-muted-foreground">账号安全、接入方式与存储策略</p>
      </div>

      <div className="grid gap-6 min-[861px]:grid-cols-[208px_minmax(0,768px)] min-[861px]:gap-12">
        {/* Sidebar nav */}
        <nav
          aria-label="设置分类"
          className="min-[861px]:sticky min-[861px]:top-24 min-[861px]:self-start max-[860px]:sticky max-[860px]:top-16 max-[860px]:z-20 max-[860px]:-mx-3 max-[860px]:bg-background/95 max-[860px]:px-3 max-[860px]:py-2 max-[860px]:backdrop-blur"
        >
          <ul className="flex flex-col gap-0.5 max-[860px]:flex-row max-[860px]:gap-1 max-[860px]:overflow-x-auto">
            {SECTIONS.map((s) => {
              const Icon = s.icon;
              const active = activeSection === s.id;
              return (
                <li key={s.id} className="shrink-0">
                  <button
                    type="button"
                    onClick={() => scrollToSection(s.id)}
                    aria-current={active ? true : undefined}
                    className={cn(
                      "flex min-h-9 w-full items-center gap-2.5 rounded-lg px-3 py-2 text-sm whitespace-nowrap transition-colors max-[860px]:w-auto",
                      active
                        ? "bg-muted font-medium"
                        : "text-muted-foreground hover:bg-accent hover:text-foreground",
                    )}
                  >
                    <Icon className="size-4 shrink-0 max-[860px]:hidden" />
                    {s.label}
                  </button>
                </li>
              );
            })}
          </ul>
        </nav>

        {/* Content */}
        <div className="flex min-w-0 flex-col">
          <section
            id="account"
            className="scroll-mt-24 border-t py-9 first:border-t-0 first:pt-0 max-[860px]:scroll-mt-32"
          >
            <h2 className="text-base font-semibold tracking-tight">账号安全</h2>
            <p className="mt-1 text-sm text-muted-foreground">管理用户名与登录密码。</p>
            <div className="mt-4 flex flex-col gap-4">
              {usernameCard}
              {passwordCard}
            </div>
          </section>

          <section
            id="login"
            className="scroll-mt-24 border-t py-9 max-[860px]:scroll-mt-32"
          >
            <h2 className="text-base font-semibold tracking-tight">登录方式</h2>
            <p className="mt-1 text-sm text-muted-foreground">配置第三方登录与访问白名单。</p>
            <div className="mt-4 flex flex-col gap-4">
              {providerCard(
                "github",
                ghEnabled,
                setGhEnabled,
                ghId,
                setGhId,
                ghSecret,
                setGhSecret,
                !!gh.has_secret,
                gh.secret_last4,
                "GitHub",
                "使用 GitHub 账号登录。",
                <Github className="size-4" />,
                "/auth/github",
              )}
              {providerCard(
                "google",
                ggEnabled,
                setGgEnabled,
                ggId,
                setGgId,
                ggSecret,
                setGgSecret,
                !!gg.has_secret,
                gg.secret_last4,
                "Google",
                "使用 Google 账号登录。",
                <GoogleG className="size-4" />,
                "/auth/google",
              )}
              {allowlistCard}
            </div>
            <div className="mt-4 flex items-center justify-between gap-2 rounded-xl border bg-muted/45 px-4 py-3">
              <span className="text-xs text-muted-foreground">本区的更改在保存后生效。</span>
              {saveButton("login", () => void doSaveLogin())}
            </div>
          </section>

          <section
            id="webdav"
            className="scroll-mt-24 border-t py-9 max-[860px]:scroll-mt-32"
          >
            <h2 className="text-base font-semibold tracking-tight">WebDAV</h2>
            <p className="mt-1 text-sm text-muted-foreground">通过 WebDAV 协议挂载与访问文件。</p>
            <div className="mt-4 flex flex-col gap-4">{webdavCard}</div>
          </section>

          <section
            id="storage"
            className="scroll-mt-24 border-t py-9 max-[860px]:scroll-mt-32"
          >
            <h2 className="text-base font-semibold tracking-tight">存储策略</h2>
            <p className="mt-1 text-sm text-muted-foreground">配置写入阈值、放置策略与回收规则。</p>
            <div className="mt-4 flex flex-col gap-4">{policyCard}</div>
          </section>

          <section
            id="system"
            className="scroll-mt-24 border-t py-9 max-[860px]:scroll-mt-32"
          >
            <h2 className="text-base font-semibold tracking-tight">系统</h2>
            <p className="mt-1 text-sm text-muted-foreground">查看审计日志与版本信息。</p>
            <div className="mt-4 flex flex-col gap-4">
              {auditCard}
              {versionCard}
            </div>
          </section>
        </div>
      </div>
    </div>
  );
}
