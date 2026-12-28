// Storage page (v0.14.0, layout redone v0.14.5 per the design
// draft; v0.14.8: header has only 添加设备 — no 上传文件 button
// (upload stays on the Files page); gaps header→overview 24px,
// overview→设备 heading 14px, heading→device grid 24px; device
// cards show name + online dot, type + status, one
// available-capacity figure, 已用% badge and bar — no 已用容量 /
// 总容量 row, no pool-agent version (version lives in the
// drawer's collapsed 连接信息）): a single overview panel
// (v0.14.7: no title row, node-status badge in the bar's bottom
// row, each capacity figure written once); then a 设备 card grid
// (44px type icon, name + online dot + 只读 badge, available
// figure + 已用% badge, bar); a card click opens the detail
// drawer (capacity, collapsible connection info, vertical
// actions). The drawer holds the actions: 查看文件 / 检查连接 /
// Docker 命令 (disk) / 删除后端.
//
// Add-device is a 3-step dialog (type → details → done; S3
// inline test-connection prefills capacity by provider; the disk
// done-step shows the Docker command). The server step takes a
// fixed http:// prefix + IP / 主机 + 端口（默认 3900), with 总容量
// (optional) inside a collapsed 高级选项； the S3 step is one
// generic form (no provider preset selector). Delete keeps the
// three modes' exact semantics. The migration section is one line
// when empty. API calls are the same as the old Devices page.
//
// All numbers come from the quota/backends APIs (effective_free
// = write-stop capacity − used; the write-stop fraction is the
// global 保留空间 setting, default 100%). No demo numbers anywhere.
import {
  ArrowRightLeft,
  Check,
  ChevronDown,
  Cloud,
  Copy,
  FolderOpen,
  HardDrive,
  MoreHorizontal,
  Plus,
  RefreshCw,
  Server,
  Terminal,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { toast } from "sonner";

import { CapacityBar } from "@/components/CapacityBar";
import { RoButton } from "@/components/read-only";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Progress } from "@/components/ui/progress";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import { Skeleton } from "@/components/ui/skeleton";
import {
  cancelMigration,
  checkBackend,
  createBackend,
  deleteBackend,
  fetchBackends,
  fetchDockerCommand,
  fetchMigration,
  fetchMigrations,
  fetchQuota,
  fetchSettings,
  saveSettings,
  testBackend,
} from "@/lib/api";
import type {
  BackendInfo,
  BackendTestResult,
  CreateBackendResponse,
  DeleteBackendResponse,
  MigrationJob,
  MigrationState,
} from "@/lib/types";
import { cn } from "@/lib/utils";
import { fmtGiB, fmtSize, fmtTime } from "@/lib/utils";

const PRESET_LABELS: Record<string, string> = { r2: "R2", u3: "U3", oracle: "Oracle" };

const NAME_RE = /^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$/;
const GiB = 1024 * 1024 * 1024;

const STATE_META: Record<MigrationState, { label: string; variant: "default" | "secondary" | "destructive" | "outline" }> = {
  running: { label: "进行中", variant: "default" },
  cancelling: { label: "取消中", variant: "secondary" },
  done: { label: "已完成", variant: "secondary" },
  failed: { label: "失败", variant: "destructive" },
  cancelled: { label: "已取消", variant: "outline" },
  interrupted: { label: "中断", variant: "destructive" },
};

function isActiveJob(j: MigrationJob): boolean {
  return j.state === "running" || j.state === "cancelling";
}

async function copyText(text: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(text);
    toast.success("已复制");
    return;
  } catch {
    // Clipboard API unavailable (or denied) — textarea fallback.
  }
  try {
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand("copy");
    document.body.removeChild(ta);
    toast.success("已复制");
  } catch {
    toast.error("复制失败，请手动选中复制");
  }
}

// S3 check result (v0.10.0): the check also recomputes used space
// from a bucket listing — show it next to the reachability result.
function usedSuffix(r: { used_bytes?: number; object_count?: number; truncated?: boolean }): string {
  if (r.used_bytes == null || r.object_count == null) return "";
  return ` · 已用 ${fmtSize(r.used_bytes)} · ${r.object_count} 个对象${
    r.truncated ? "（对象过多，仅统计前 10 万个）" : ""
  }`;
}

export function StoragePage({
  refreshTick,
  onLoaded,
  readOnly,
  onMigrationUpdate,
  addOpenRequest,
  onAddOpenConsumed,
  onViewFiles,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
  onMigrationUpdate?: () => void;
  addOpenRequest?: boolean;
  onAddOpenConsumed?: () => void;
  onViewFiles: (backend: string) => void;
}) {
  const [backends, setBackends] = useState<BackendInfo[]>([]);
  const [jobs, setJobs] = useState<MigrationJob[]>([]);
  const [stopPct, setStopPct] = useState(100);
  const [totalUsed, setTotalUsed] = useState(0);
  const [totalCap, setTotalCap] = useState(0);
  const [totalFree, setTotalFree] = useState(0);
  const [loading, setLoading] = useState(true);

  // Detail drawer
  const [detail, setDetail] = useState<BackendInfo | null>(null);
  const [connOpen, setConnOpen] = useState(false);

  // Add dialog (3 steps)
  const [addOpen, setAddOpen] = useState(false);
  const [addStep, setAddStep] = useState<1 | 2 | 3>(1);
  const [addKind, setAddKind] = useState<"disk" | "s3">("disk");
  const [addName, setAddName] = useState("");
  const [addEndpoint, setAddEndpoint] = useState("");
  // v0.14.8: the server step splits the address into a fixed
  // http:// prefix + IP / 主机 + 端口（默认 3900); addEndpoint is
  // S3-only now.
  const [addHost, setAddHost] = useState("");
  const [addPort, setAddPort] = useState("3900");
  const [addAdvOpen, setAddAdvOpen] = useState(false);
  const [addCapacityGiB, setAddCapacityGiB] = useState("");
  // 保留空间 (the global write-stop fraction, surfaced at setup
  // time). addFracBase is the value loaded from Settings when the
  // dialog opens ("" = not loaded yet); doAdd saves only when the
  // slider moved away from it. The setting stays global — there is
  // no per-device reserve.
  const [addFracPct, setAddFracPct] = useState("100");
  const [addFracBase, setAddFracBase] = useState("");
  const [addBucket, setAddBucket] = useState("freepool");
  const [addRegion, setAddRegion] = useState("auto");
  const [addAccessKey, setAddAccessKey] = useState("");
  const [addSecret, setAddSecret] = useState("");
  const [addSaving, setAddSaving] = useState(false);
  const [addError, setAddError] = useState("");
  const [addResult, setAddResult] = useState<CreateBackendResponse | null>(null);
  const [addCheckResult, setAddCheckResult] = useState<string>("");
  const [testBusy, setTestBusy] = useState(false);
  const [testResult, setTestResult] = useState<BackendTestResult | null>(null);
  const [testNote, setTestNote] = useState("");

  // Docker command dialog (secret-bearing: fetched on demand, never stored)
  const [dockerTarget, setDockerTarget] = useState<string | null>(null);
  const [dockerCommand, setDockerCommand] = useState("");
  const [dockerLoading, setDockerLoading] = useState(false);

  // Check connection
  const [checkBusy, setCheckBusy] = useState<string | null>(null);

  // Delete dialog
  const [deleteTarget, setDeleteTarget] = useState<BackendInfo | null>(null);
  const [deleteMode, setDeleteMode] = useState<"plain" | "migrate" | "force">("plain");
  const [migrateMode, setMigrateMode] = useState<"auto" | "fixed">("auto");
  const [migrateDest, setMigrateDest] = useState("");
  const [forceName, setForceName] = useState("");
  const [deleting, setDeleting] = useState(false);
  const [deleteResult, setDeleteResult] = useState<DeleteBackendResponse | null>(null);

  // Migrations
  const [activeJobId, setActiveJobId] = useState<string | null>(null);
  const [activeJob, setActiveJob] = useState<MigrationJob | null>(null);
  const activeJobRef = useRef<MigrationJob | null>(null);
  activeJobRef.current = activeJob;

  const loadBackends = useCallback(async () => {
    const d = await fetchBackends();
    setBackends(d.backends || []);
  }, []);

  const loadJobs = useCallback(async () => {
    const d = await fetchMigrations();
    setJobs(d.jobs || []);
  }, []);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [q] = await Promise.all([fetchQuota(), loadBackends(), loadJobs()]);
      setStopPct(Math.round((q.write_stop_fraction ?? 1.0) * 100));
      setTotalCap((q.backends || []).reduce((s, b) => s + b.capacity_bytes, 0));
      setTotalUsed((q.backends || []).reduce((s, b) => s + b.used_bytes, 0));
      setTotalFree((q.backends || []).reduce((s, b) => s + b.effective_free_bytes, 0));
      onLoaded();
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [loadBackends, loadJobs, onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  // Auto-select the newest running job (or the newest job) when the
  // list first arrives; the user can click another job afterwards.
  useEffect(() => {
    if (jobs.length && !activeJobId) {
      const pick = jobs.find(isActiveJob) || jobs[0];
      setActiveJobId(pick.id);
      setActiveJob(pick);
    }
  }, [jobs, activeJobId]);

  // Poll the selected job every 2s while it is active.
  useEffect(() => {
    if (!activeJobId) return;
    const tick = async () => {
      const cur = activeJobRef.current;
      if (cur && !isActiveJob(cur)) return;
      try {
        const { job } = await fetchMigration(activeJobId);
        setActiveJob(job);
        setJobs((js) => {
          const rest = js.filter((j) => j.id !== job.id);
          return [job, ...rest].sort((a, b) => b.started_at - a.started_at);
        });
        if (!isActiveJob(job)) {
          void loadBackends();
          onMigrationUpdate?.();
        }
      } catch {
        // Keep the last known state; the next tick retries.
      }
    };
    void tick();
    const t = setInterval(() => void tick(), 2000);
    return () => clearInterval(t);
  }, [activeJobId, loadBackends, onMigrationUpdate]);

  const selectJob = (id: string) => {
    setActiveJobId(id);
    const known = jobs.find((j) => j.id === id);
    if (known) setActiveJob(known);
    void fetchMigration(id)
      .then(({ job }) => setActiveJob(job))
      .catch(() => {});
  };

  const resetAddForm = () => {
    setAddStep(1);
    setAddKind("disk");
    setAddName("");
    setAddEndpoint("");
    setAddHost("");
    setAddPort("3900");
    setAddAdvOpen(false);
    setAddCapacityGiB("");
    setAddBucket("freepool");
    setAddRegion("auto");
    setAddAccessKey("");
    setAddSecret("");
    setAddError("");
    setAddResult(null);
    setAddCheckResult("");
    setTestResult(null);
    setTestNote("");
    setTestBusy(false);
    setAddFracPct("100");
    setAddFracBase("");
  };

  // The ⌘K palette's 添加设备 action navigates here with a request
  // to open the add dialog. Open it once, then consume.
  useEffect(() => {
    if (!addOpenRequest) return;
    resetAddForm();
    setAddOpen(true);
    onAddOpenConsumed?.();
  }, [addOpenRequest, onAddOpenConsumed]);

  // Pre-fill the 保留空间 slider with the current global
  // write-stop fraction whenever the add dialog opens. If the load
  // fails the slider stays at the 100% default and doAdd skips
  // saving the fraction (addFracBase stays "").
  useEffect(() => {
    if (!addOpen) return;
    let cancelled = false;
    void fetchSettings()
      .then((d) => {
        if (cancelled) return;
        const pct = String(Math.round(d.write_stop_fraction * 100));
        setAddFracPct(pct);
        setAddFracBase(pct);
      })
      .catch(() => {
        // Keep the 100% default; the Settings page is the fallback.
      });
    return () => {
      cancelled = true;
    };
  }, [addOpen]);

  const nameError = (): string => {
    const n = addName.trim();
    if (!n) return "";
    if (!NAME_RE.test(n)) return "名称不合法：仅限小写字母、数字与连字符，长度 1–64。";
    if (addKind === "disk" && !n.endsWith("-disk")) return "服务器后端名称必须以 -disk 结尾。";
    if (addKind === "s3" && n.endsWith("-disk")) return "S3 后端名称不能以 -disk 结尾。";
    if (backends.some((b) => b.name === n)) return "已存在同名后端。";
    return "";
  };

  // v0.10.0: S3 connectivity pre-check with the current form
  // values. A pre-check only — saving still probes as before.
  const doTest = async () => {
    if (!addEndpoint.trim() || !addBucket.trim() || !addAccessKey.trim() || !addSecret) {
      setTestResult(null);
      setTestNote("");
      setAddError("测试连接前请先填写地址、桶名、Access Key 和 Secret。");
      return;
    }
    setTestBusy(true);
    setTestResult(null);
    setTestNote("");
    setAddError("");
    try {
      const r = await testBackend({
        endpoint: addEndpoint.trim(),
        bucket: addBucket.trim(),
        region: addRegion.trim() || "auto",
        access_key: addAccessKey.trim(),
        secret: addSecret,
      });
      setTestResult(r);
      if (r.reachable && r.capacity_preset && r.capacity_preset_bytes) {
        const gib = Math.round(r.capacity_preset_bytes / GiB);
        const label = PRESET_LABELS[r.capacity_preset] || r.capacity_preset;
        if (addCapacityGiB.trim() === "") {
          setAddCapacityGiB(String(gib));
          setTestNote(`已按 ${label} 免费额度预填 ${gib} GiB，可修改。`);
        } else {
          setTestNote(`检测到 ${label} 免费额度 ${gib} GiB（容量已填，未覆盖）。`);
        }
      }
    } catch (e) {
      setTestResult({ reachable: false, error: (e as Error).message });
    } finally {
      setTestBusy(false);
    }
  };

  const doAdd = async () => {
    const err = nameError();
    if (err) {
      setAddError(err);
      return;
    }
    const name = addName.trim();
    // v0.14.8: disk composes the endpoint from host + port. Strip
    // a pasted scheme and trailing slashes; an embedded :port in
    // the host wins, otherwise use the port field (3900 when
    // empty). The backend's normalizeEndpoint applies the same
    // defaults, so this only mirrors what the server would do.
    let endpoint = addEndpoint.trim();
    if (addKind === "disk") {
      let host = addHost.trim().replace(/^https?:\/\//i, "").replace(/\/+$/, "");
      let port = addPort.trim();
      const m = host.match(/^(.*):(\d+)$/);
      if (m) {
        host = m[1];
        port = m[2];
      }
      if (!host) {
        setAddError("请填写地址。");
        return;
      }
      if (port === "") port = "3900";
      if (!/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535) {
        setAddError("端口必须是 1–65535 的整数。");
        return;
      }
      endpoint = `http://${host}:${port}`;
    }
    if (!endpoint) {
      setAddError("请填写地址。");
      return;
    }
    if (addKind === "s3") {
      if (!addBucket.trim()) {
        setAddError("请填写桶名。");
        return;
      }
      if (!addAccessKey.trim() || !addSecret) {
        setAddError("S3 需要填写 Access Key 和 Secret。");
        return;
      }
    }
    const capText = addCapacityGiB.trim();
    const capGiB = capText === "" ? 0 : Number(capText);
    if (Number.isNaN(capGiB) || capGiB < 0) {
      setAddError("容量必须是大于等于 0 的数字（GiB）。");
      return;
    }
    if (addKind === "disk" && capText !== "" && capGiB <= 0) {
      setAddError("容量必须是大于 0 的数字（GiB）。");
      return;
    }
    if (addKind === "s3" && capGiB <= 0) {
      setAddError("S3 后端必须填写总容量。");
      return;
    }
    // The 保留空间 slider is a global setting surfaced here; only
    // validate when it moved away from the loaded value.
    if (addFracBase !== "" && addFracPct !== addFracBase) {
      const frac = parseFloat(addFracPct) / 100;
      if (!(frac >= 0.5 && frac <= 1.0)) {
        setAddError("保留空间要在 50–100 之间。");
        return;
      }
    }
    setAddSaving(true);
    setAddError("");
    try {
      // Save a changed global 保留空间 first; the setting stays
      // global, the dialog only surfaces it at setup time.
      if (addFracBase !== "" && addFracPct !== addFracBase) {
        await saveSettings({ write_stop_fraction: parseFloat(addFracPct) / 100 });
        setAddFracBase(addFracPct);
      }
      const r = await createBackend({
        kind: addKind,
        name,
        endpoint,
        capacity_bytes: Math.round(capGiB * GiB),
        ...(addKind === "s3"
          ? {
              bucket: addBucket.trim(),
              region: addRegion.trim() || "auto",
              access_key: addAccessKey.trim(),
              secret: addSecret,
            }
          : {}),
      });
      setAddResult(r);
      setAddStep(3);
      void loadBackends();
    } catch (e) {
      // 409 duplicate name, 502 S3 probe failure, 400 validation —
      // the server message already says what went wrong.
      setAddError((e as Error).message);
    } finally {
      setAddSaving(false);
    }
  };

  const doCheckAdded = async () => {
    if (!addResult) return;
    const name = addResult.backend.name;
    setAddCheckResult("正在检查…");
    try {
      const r = await checkBackend(name);
      if (r.reachable) {
        setAddCheckResult(
          `连接正常${r.hostname ? `（${r.hostname}）` : ""}${r.version ? ` · ${r.version}` : ""}${
            r.capacity_synced ? " · 容量已按节点磁盘同步" : ""
          }${usedSuffix(r)}`,
        );
      } else {
        setAddCheckResult(`连接失败：${r.error || "无响应"}`);
      }
      void loadBackends();
    } catch (e) {
      setAddCheckResult(`检查失败：${(e as Error).message}`);
    }
  };

  const openDockerCommand = async (name: string) => {
    setDockerTarget(name);
    setDockerCommand("");
    setDockerLoading(true);
    try {
      const d = await fetchDockerCommand(name);
      setDockerCommand(d.docker_command);
    } catch (e) {
      toast.error(`获取 Docker 命令失败：${(e as Error).message}`);
      setDockerTarget(null);
    } finally {
      setDockerLoading(false);
    }
  };

  const doCheck = async (b: BackendInfo) => {
    setCheckBusy(b.name);
    try {
      const r = await checkBackend(b.name);
      if (r.reachable) {
        toast.success(
          `连接正常${r.hostname ? `（${r.hostname}）` : ""}${r.version ? ` · ${r.version}` : ""}${
            r.capacity_synced ? " · 容量已按节点磁盘同步" : ""
          }${usedSuffix(r)}`,
        );
      } else {
        toast.error(`连接失败：${r.error || "无响应"}`);
      }
      void loadBackends();
    } catch (e) {
      toast.error(`检查失败：${(e as Error).message}`);
    } finally {
      setCheckBusy(null);
    }
  };

  const openDelete = (b: BackendInfo) => {
    setDeleteTarget(b);
    setDeleteMode(b.live_files + b.trash_files + b.intents === 0 ? "plain" : "migrate");
    setMigrateMode("auto");
    setMigrateDest("");
    setForceName("");
    setDeleteResult(null);
  };

  const doDelete = async () => {
    if (!deleteTarget) return;
    setDeleting(true);
    try {
      if (deleteMode === "plain") {
        await deleteBackend(deleteTarget.name);
        toast.success(`已删除后端 ${deleteTarget.name}`);
        setDeleteTarget(null);
        setDetail(null);
        void loadBackends();
      } else if (deleteMode === "migrate") {
        const r = await deleteBackend(deleteTarget.name, {
          migrate: {
            mode: migrateMode,
            ...(migrateMode === "fixed" && migrateDest ? { destination: migrateDest } : {}),
          },
        });
        toast.success("迁移已开始；文件迁完并对账通过后，该后端会自动删除");
        setDeleteTarget(null);
        setDetail(null);
        if (r.job_id) {
          setActiveJobId(r.job_id);
          setActiveJob(null);
        }
        onMigrationUpdate?.();
        void loadJobs();
      } else {
        const r = await deleteBackend(deleteTarget.name, { force: true });
        setDeleteResult(r);
        void loadBackends();
      }
    } catch (e) {
      toast.error(`删除失败：${(e as Error).message}`);
    } finally {
      setDeleting(false);
    }
  };

  const doCancelJob = async (job: MigrationJob) => {
    try {
      await cancelMigration(job.id);
      toast.success("已请求取消迁移");
    } catch (e) {
      toast.error(`取消失败：${(e as Error).message}`);
    }
  };

  const deleteCounts = deleteTarget
    ? {
        live: deleteTarget.live_files,
        trash: deleteTarget.trash_files,
        intents: deleteTarget.intents,
        total: deleteTarget.live_files + deleteTarget.trash_files + deleteTarget.intents,
      }
    : { live: 0, trash: 0, intents: 0, total: 0 };
  const otherBackends = backends.filter((b) => b.name !== deleteTarget?.name);
  const confirmDisabled =
    deleting ||
    (deleteMode === "plain" && deleteCounts.total > 0) ||
    (deleteMode === "migrate" && migrateMode === "fixed" && !migrateDest) ||
    (deleteMode === "force" && forceName.trim() !== deleteTarget?.name);

  const onlineCount = backends.filter((b) => b.is_up).length;
  const allOnline = backends.length > 0 && onlineCount === backends.length;
  const totalPct = totalCap ? (totalUsed / totalCap) * 100 : 0;
  const backendPct = (b: BackendInfo) =>
    b.capacity_bytes ? Math.min(100, (b.used_bytes / b.capacity_bytes) * 100) : 0;
  // Read-only = the API says no writes, or usage hit the write-stop
  // fraction (same rule the old rows used for the 只读 badge).
  const isReadOnlyBackend = (b: BackendInfo) => !b.write_allowed || backendPct(b) >= stopPct;
  const readOnlyCount = backends.filter(isReadOnlyBackend).length;
  // Live nodes report version as "pool-agent 1.1.0" already; don't
  // double the prefix when the API ever returns a bare number.
  const versionLabel = (b: BackendInfo) =>
    b.version ? (b.version.startsWith("pool-agent") ? b.version : `pool-agent ${b.version}`) : "";

  const openDetail = (b: BackendInfo) => {
    setDetail(b);
    setConnOpen(false);
  };

  return (
    <div className="flex flex-col gap-3">
      {/* Page header */}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">存储</h1>
          <p className="mt-1 text-sm text-muted-foreground">容量、后端与节点状态</p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <RoButton readOnly={readOnly}>
            <Button
              disabled={readOnly}
              onClick={() => {
                resetAddForm();
                setAddOpen(true);
              }}
            >
              <Plus className="size-4" />
              添加设备
            </Button>
          </RoButton>
        </div>
      </div>

      {/* Total overview (v0.14.7: no title row; node-status badge
          lives in the bar's bottom row; each capacity figure
          written once). Card's own py-6 is zeroed so the rendered
          padding is exactly the design's 16px 24px at every width
          (v0.14.9: card padding no longer changes at the
          breakpoint). */}
      <Card aria-label="存储概览" className="mt-2 py-0">
        <CardContent className="px-6 py-4">
          {loading ? (
            <div className="flex flex-col gap-3">
              <Skeleton className="h-12 w-48" />
              <Skeleton className="h-3 w-full" />
              <div className="flex flex-wrap items-center justify-between gap-2">
                <Skeleton className="h-5 w-24" />
                <Skeleton className="h-6 w-32" />
              </div>
            </div>
          ) : (
            <div className="grid grid-cols-[minmax(0,230px)_minmax(0,1fr)] items-center gap-6 max-[860px]:grid-cols-1 max-[860px]:gap-3">
              <div className="flex min-w-0 flex-col gap-1">
                <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
                  <HardDrive className="size-4" />
                  可用容量
                </span>
                <span className="text-capacity-xl leading-none font-semibold text-primary tabular-nums">
                  {fmtGiB(totalFree)}
                </span>
                <span className="text-sm text-muted-foreground">{backends.length} 个后端</span>
              </div>
              <div className="flex min-w-0 flex-col gap-[7px] max-[860px]:border-t max-[860px]:pt-3">
                <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
                  <span className="text-capacity-md font-medium tabular-nums">
                    {(totalUsed / GiB).toFixed(1)} / {Math.round(totalCap / GiB)} GiB
                  </span>
                </div>
                <CapacityBar
                  pct={totalPct}
                  ariaLabel={`已用容量占比 ${totalPct.toFixed(1)}%`}
                />
                <div className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 text-sm">
                  <span>
                    已用 <span className="font-semibold tabular-nums">{totalPct.toFixed(1)}%</span>
                  </span>
                  <span
                    className={cn(
                      "inline-flex items-center rounded-full border px-2.5 py-0.5 text-xs font-semibold whitespace-nowrap",
                      allOnline
                        ? "border-green-500/30 bg-green-500/10 text-green-700 dark:text-green-400"
                        : "border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-400",
                    )}
                  >
                    节点状态 {onlineCount} / {backends.length} 在线
                    {readOnlyCount > 0 && ` · ${readOnlyCount} 个只读`}
                  </span>
                </div>
              </div>
            </div>
          )}
        </CardContent>
      </Card>

      {/* Devices */}
      <h3 className="text-base font-semibold tracking-tight">设备</h3>
      {loading ? (
        <div className="mt-1 grid grid-cols-[repeat(auto-fill,minmax(320px,1fr))] gap-4 max-[860px]:grid-cols-1">
          <Skeleton className="h-44 w-full" />
          <Skeleton className="h-44 w-full" />
        </div>
      ) : backends.length === 0 ? (
        <div className="mt-1 flex flex-col items-center gap-2 rounded-xl border bg-card py-12 text-center">
          <span className="flex size-14 items-center justify-center rounded-2xl bg-primary/10">
            <HardDrive className="size-7 text-primary" />
          </span>
          <p className="font-medium tracking-tight">还没有添加设备</p>
          <p className="text-sm text-muted-foreground">加一台服务器或一个 S3 桶，文件才有地方放。</p>
          <RoButton readOnly={readOnly}>
            <Button
              disabled={readOnly}
              className="mt-2"
              onClick={() => {
                resetAddForm();
                setAddOpen(true);
              }}
            >
              <Plus className="size-4" />
              添加设备
            </Button>
          </RoButton>
        </div>
      ) : (
        <div
          className="mt-1 grid grid-cols-[repeat(auto-fill,minmax(320px,1fr))] gap-4 max-[860px]:grid-cols-1"
          aria-label="设备列表"
        >
          {backends.map((b) => {
            const pct = backendPct(b);
            const overLimit = isReadOnlyBackend(b);
            const KindIcon = b.kind === "disk" ? Server : Cloud;
            return (
              <div
                key={b.name}
                role="button"
                tabIndex={0}
                title={`查看 ${b.name} 详情`}
                onClick={() => openDetail(b)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") openDetail(b);
                }}
                className="flex cursor-pointer flex-col gap-2 rounded-xl border bg-card p-3 shadow-sm transition-colors hover:bg-accent/40"
              >
                <div className="flex items-start justify-between gap-3">
                  <span className="flex min-w-0 flex-1 items-start gap-3">
                    <span
                      className={cn(
                        "flex size-9 shrink-0 items-center justify-center rounded-lg",
                        b.kind === "disk"
                          ? "bg-primary/10 text-primary"
                          : "bg-teal-500/10 text-teal-600 dark:text-teal-400",
                      )}
                    >
                      <KindIcon className="size-4" />
                    </span>
                    <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="flex items-center gap-2">
                        <span className="truncate text-[15px] font-semibold tracking-tight">{b.name}</span>
                        <span
                          className={cn(
                            "size-2 shrink-0 rounded-full",
                            b.is_up ? "bg-green-500" : "bg-red-500",
                          )}
                        />
                        {overLimit && <Badge variant="destructive">只读</Badge>}
                      </span>
                      <span
                        className={cn(
                          "truncate text-xs",
                          b.is_up ? "text-muted-foreground" : "font-semibold text-destructive",
                        )}
                      >
                        {b.kind === "disk" ? "服务器" : "S3 对象存储"} · {b.is_up ? "在线" : "离线"}
                      </span>
                    </span>
                  </span>
                  <span className="flex shrink-0 items-start gap-1">
                    <span className="flex flex-col items-end gap-0.5 text-right">
                      <span className="flex items-baseline gap-2">
                        <span className="truncate text-capacity-md leading-tight font-semibold tabular-nums">
                          {b.capacity_bytes ? fmtGiB(b.effective_free_bytes) : "—"}
                        </span>
                        <Badge variant="secondary" className="shrink-0 tabular-nums">
                          已用 {pct.toFixed(1)}%
                        </Badge>
                      </span>
                      <span className="shrink-0 truncate text-sm text-muted-foreground tabular-nums">
                        {b.capacity_bytes
                          ? `${(b.used_bytes / GiB).toFixed(1)} / ${Math.round(b.capacity_bytes / GiB)} GiB`
                          : "—"}
                      </span>
                    </span>
                    <span onClick={(e) => e.stopPropagation()}>
                      <DropdownMenu>
                        <DropdownMenuTrigger asChild>
                          <Button variant="ghost" size="icon" aria-label={`${b.name} 的操作`}>
                            <MoreHorizontal className="size-4" />
                          </Button>
                        </DropdownMenuTrigger>
                        <DropdownMenuContent align="end">
                          <DropdownMenuItem onClick={() => onViewFiles(b.name)}>
                            <FolderOpen className="size-4" />
                            查看文件
                          </DropdownMenuItem>
                          <DropdownMenuItem onClick={() => void doCheck(b)} disabled={checkBusy === b.name}>
                            <RefreshCw className="size-4" />
                            {checkBusy === b.name ? "检查中…" : "检查连接"}
                          </DropdownMenuItem>
                          {b.kind === "disk" && (
                            <DropdownMenuItem onClick={() => void openDockerCommand(b.name)}>
                              <Terminal className="size-4" />
                              Docker 命令
                            </DropdownMenuItem>
                          )}
                          <DropdownMenuSeparator />
                          <DropdownMenuItem
                            variant="destructive"
                            onClick={() => openDelete(b)}
                            disabled={readOnly}
                          >
                            <Trash2 className="size-4" />
                            删除
                          </DropdownMenuItem>
                        </DropdownMenuContent>
                      </DropdownMenu>
                    </span>
                  </span>
                </div>
                <CapacityBar pct={pct} />
              </div>
            );
          })}
        </div>
      )}

      {/* Migrations: one line when empty. */}
      {jobs.length === 0 ? (
        <p className="text-sm text-muted-foreground">还没有迁移任务。</p>
      ) : (
        <Card>
          <CardHeader>
            <CardTitle>迁移任务</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {activeJob ? (
              <div className="flex flex-col gap-3 rounded-lg border p-4">
                <div className="flex flex-wrap items-center gap-2">
                  <ArrowRightLeft className="size-4 text-muted-foreground" />
                  <span className="font-medium">
                    {activeJob.source} → {activeJob.destination || activeJob.destinations.join("、") || "自动选择"}
                  </span>
                  <Badge variant={STATE_META[activeJob.state].variant}>{STATE_META[activeJob.state].label}</Badge>
                  <span className="text-xs text-muted-foreground">
                    {activeJob.mode === "auto" ? "自动选择目标" : "固定目标"}
                    {activeJob.delete_after ? " · 完成后删除源后端" : ""}
                  </span>
                  <span className="ml-auto text-xs text-muted-foreground">{fmtTime(activeJob.started_at)}</span>
                </div>
                <Progress
                  value={activeJob.total_bytes ? (activeJob.done_bytes / activeJob.total_bytes) * 100 : 0}
                />
                <div className="flex flex-wrap justify-between gap-2 text-sm">
                  <span>
                    {activeJob.done_files} / {activeJob.total_files} 个文件 ·{" "}
                    {fmtSize(activeJob.done_bytes)} / {fmtSize(activeJob.total_bytes)}
                  </span>
                  {activeJob.current_file && (
                    <span className="text-muted-foreground">
                      正在迁移 {activeJob.current_file}（{fmtSize(activeJob.current_bytes)} /{" "}
                      {fmtSize(activeJob.current_total)}）
                    </span>
                  )}
                </div>
                {activeJob.note && <p className="text-sm text-muted-foreground">{activeJob.note}</p>}
                {(activeJob.errors?.length || 0) > 0 && (
                  <div className="flex flex-col gap-1">
                    <p className="text-sm font-medium text-destructive">错误（{activeJob.errors!.length}）</p>
                    {activeJob.errors!.map((e, i) => (
                      <p key={i} className="text-xs text-muted-foreground">
                        {e}
                      </p>
                    ))}
                  </div>
                )}
                {(activeJob.orphans?.length || 0) > 0 && (
                  <p className="text-sm text-muted-foreground">
                    孤儿文件 {activeJob.orphans!.length} 个：源端已删、目标端未到的记录，已保留在审计里。
                  </p>
                )}
                {(activeJob.unplaceable?.length || 0) > 0 && (
                  <p className="text-sm text-muted-foreground">
                    无法安置 {activeJob.unplaceable!.length} 个：没有后端放得下，仍留在源后端。
                  </p>
                )}
                {isActiveJob(activeJob) && (
                  <div>
                    <Button variant="outline" onClick={() => void doCancelJob(activeJob)}>
                      取消迁移
                    </Button>
                  </div>
                )}
              </div>
            ) : (
              <p className="text-sm text-muted-foreground">还没有迁移任务。</p>
            )}
            {jobs.length > 1 && (
              <div className="flex flex-col gap-1">
                <p className="text-xs font-medium text-muted-foreground">最近任务</p>
                {jobs.map((j) => (
                  <button
                    key={j.id}
                    onClick={() => selectJob(j.id)}
                    className={cn(
                      "flex flex-wrap items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm hover:bg-accent",
                      j.id === activeJobId ? "bg-accent" : "",
                    )}
                  >
                    <Badge variant={STATE_META[j.state].variant}>{STATE_META[j.state].label}</Badge>
                    <span className="font-medium">{j.source}</span>
                    <span className="text-muted-foreground">→</span>
                    <span>{j.destination || j.destinations.join("、") || "自动"}</span>
                    <span className="text-muted-foreground">
                      {j.done_files}/{j.total_files} 个文件
                    </span>
                    <span className="ml-auto text-xs text-muted-foreground">{fmtTime(j.started_at)}</span>
                  </button>
                ))}
              </div>
            )}
          </CardContent>
        </Card>
      )}

      {/* Detail drawer */}
      <Sheet
        open={detail !== null}
        onOpenChange={(o) => {
          if (!o) setDetail(null);
        }}
      >
        <SheetContent side="right" className="w-[min(430px,94vw)] overflow-y-auto sm:max-w-[430px]">
          {detail && (
            <>
              <SheetHeader>
                <SheetTitle className="flex flex-wrap items-center gap-2 pr-8">
                  {detail.kind === "disk" ? <Server className="size-5 text-primary" /> : <Cloud className="size-5 text-teal-600 dark:text-teal-400" />}
                  <span className="truncate">{detail.name}</span>
                  <Badge
                    variant={detail.is_up ? "secondary" : "destructive"}
                    className={
                      detail.is_up
                        ? "border-green-500/30 bg-green-500/10 text-green-700 dark:text-green-400"
                        : ""
                    }
                  >
                    {detail.is_up ? "在线" : "离线"}
                  </Badge>
                  {isReadOnlyBackend(detail) && <Badge variant="destructive">只读</Badge>}
                </SheetTitle>
                <SheetDescription>
                  {detail.kind === "disk" ? "服务器后端" : "S3 对象存储后端"}
                </SheetDescription>
              </SheetHeader>
              <div className="flex flex-col gap-5 px-4 pb-6">
                {/* Capacity */}
                <div className="flex flex-col gap-2">
                  <p className="text-sm font-medium">容量</p>
                  <span className="text-xs text-muted-foreground">可用容量</span>
                  <p className="-mt-1 text-capacity-md leading-tight font-semibold tabular-nums">
                    {detail.capacity_bytes ? fmtGiB(detail.effective_free_bytes) : "—"}
                  </p>
                  <CapacityBar pct={backendPct(detail)} />
                  <dl className="flex flex-col gap-1.5 text-sm">
                    <div className="flex justify-between gap-2">
                      <dt className="text-muted-foreground">已用容量</dt>
                      <dd className="tabular-nums">
                        {fmtGiB(detail.used_bytes)} ({backendPct(detail).toFixed(1)}%)
                      </dd>
                    </div>
                    <div className="flex justify-between gap-2">
                      <dt className="text-muted-foreground">总容量</dt>
                      <dd className="tabular-nums">{fmtGiB(detail.capacity_bytes)}</dd>
                    </div>
                    <div className="flex justify-between gap-2">
                      <dt className="text-muted-foreground">写入上限</dt>
                      <dd className="tabular-nums">{fmtGiB(detail.effective_capacity_bytes)} ({stopPct}%)</dd>
                    </div>
                    <div className="flex justify-between gap-2">
                      <dt className="text-muted-foreground">写入状态</dt>
                      <dd>{detail.write_allowed ? "可写入" : "只读：已达到写入上限"}</dd>
                    </div>
                  </dl>
                </div>
                {/* Connection info (collapsed by default) */}
                <div className="flex flex-col gap-2">
                  <button
                    type="button"
                    onClick={() => setConnOpen((o) => !o)}
                    className="flex items-center justify-between text-sm font-medium"
                    aria-expanded={connOpen}
                  >
                    连接信息
                    <ChevronDown className={cn("size-4 transition-transform", connOpen && "rotate-180")} />
                  </button>
                  {connOpen && (
                    <dl className="flex flex-col gap-1.5 rounded-lg border p-3 text-sm">
                      <div className="flex justify-between gap-2">
                        <dt className="text-muted-foreground">地址</dt>
                        <dd className="min-w-0 truncate font-mono text-xs">{detail.endpoint}</dd>
                      </div>
                      <div className="flex justify-between gap-2">
                        <dt className="text-muted-foreground">{detail.kind === "disk" ? "存储池" : "存储桶"}</dt>
                        <dd className="font-mono text-xs">{detail.bucket || "—"}</dd>
                      </div>
                      {detail.region && (
                        <div className="flex justify-between gap-2">
                          <dt className="text-muted-foreground">区域</dt>
                          <dd className="font-mono text-xs">{detail.region}</dd>
                        </div>
                      )}
                      {detail.kind === "disk" && (
                        <div className="flex justify-between gap-2">
                          <dt className="text-muted-foreground">版本</dt>
                          <dd>{versionLabel(detail) || "—"}</dd>
                        </div>
                      )}
                    </dl>
                  )}
                </div>
                {/* Actions */}
                <div className="flex flex-col gap-2">
                  <Button
                    onClick={() => {
                      setDetail(null);
                      onViewFiles(detail.name);
                    }}
                  >
                    <FolderOpen className="size-4" />
                    查看文件
                  </Button>
                  <Button
                    variant="outline"
                    disabled={checkBusy === detail.name}
                    onClick={() => void doCheck(detail)}
                  >
                    {checkBusy === detail.name ? "检查中…" : "检查连接"}
                  </Button>
                  {detail.kind === "disk" && (
                    <Button variant="outline" onClick={() => void openDockerCommand(detail.name)}>
                      <Terminal className="size-4" />
                      Docker 命令
                    </Button>
                  )}
                  <RoButton readOnly={readOnly}>
                    <Button
                      variant="ghost"
                      className="text-destructive hover:bg-destructive/10 hover:text-destructive"
                      disabled={readOnly}
                      onClick={() => openDelete(detail)}
                    >
                      <Trash2 className="size-4" />
                      删除后端
                    </Button>
                  </RoButton>
                </div>
              </div>
            </>
          )}
        </SheetContent>
      </Sheet>

      {/* Add backend dialog (3 steps) */}
      <Dialog
        open={addOpen}
        onOpenChange={(o) => {
          setAddOpen(o);
          if (!o) resetAddForm();
        }}
      >
        <DialogContent className="max-h-[90vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle>添加设备</DialogTitle>
          </DialogHeader>
          <ol className="flex flex-wrap items-center gap-2 text-sm">
            {(
              [
                { n: 1, label: "选择类型" },
                { n: 2, label: "填写信息" },
                { n: 3, label: "完成" },
              ] as const
            ).map((s, i) => (
              <li key={s.n} className="flex items-center gap-2">
                {i > 0 && <span className="text-muted-foreground">→</span>}
                <span
                  className={cn(
                    "flex size-5 items-center justify-center rounded-full border text-xs",
                    addStep === s.n
                      ? "border-primary bg-primary text-primary-foreground"
                      : s.n < addStep
                        ? "border-primary/50 text-primary"
                        : "text-muted-foreground",
                  )}
                >
                  {s.n < addStep ? <Check className="size-3.5" /> : s.n}
                </span>
                <span className={addStep === s.n ? "font-medium text-foreground" : "text-muted-foreground"}>
                  {s.label}
                </span>
              </li>
            ))}
          </ol>
          {addStep === 1 && (
            <div className="grid gap-3 sm:grid-cols-2">
              <button
                type="button"
                onClick={() => setAddKind("disk")}
                className={cn(
                  "flex flex-col items-start gap-2 rounded-xl border p-4 text-left transition-colors hover:border-primary/50 hover:bg-accent/50",
                  addKind === "disk" && "border-primary/50",
                )}
              >
                <Server className="size-6 text-primary" />
                <span className="font-medium">服务器</span>
                <span className="text-sm text-muted-foreground">运行 pool-agent 的本地磁盘</span>
              </button>
              <button
                type="button"
                onClick={() => setAddKind("s3")}
                className={cn(
                  "flex flex-col items-start gap-2 rounded-xl border p-4 text-left transition-colors hover:border-primary/50 hover:bg-accent/50",
                  addKind === "s3" && "border-primary/50",
                )}
              >
                <Cloud className="size-6 text-teal-600 dark:text-teal-400" />
                <span className="font-medium">S3 对象存储</span>
                <span className="text-sm text-muted-foreground">兼容 S3 的对象存储</span>
              </button>
            </div>
          )}
          {addStep === 2 && (
            <div className="flex flex-col gap-4">
              <div className="flex flex-col gap-2">
                <Label htmlFor="add-name">后端名称</Label>
                <Input
                  id="add-name"
                  value={addName}
                  onChange={(e) => setAddName(e.target.value)}
                  placeholder={addKind === "disk" ? "例如：home-disk" : "例如：backup-s3"}
                />
                <p className="text-xs text-muted-foreground">
                  1–64 个字符，仅限小写字母、数字与连字符，
                  {addKind === "disk" ? "且必须以 -disk 结尾。" : "且不能以 -disk 结尾。"}
                </p>
              </div>
              {addKind === "disk" ? (
                <div className="flex flex-col gap-2">
                  <Label>pool-agent 地址</Label>
                  <div className="flex items-end gap-2">
                    <span className="flex h-9 shrink-0 items-center rounded-md border bg-muted px-3 text-sm text-muted-foreground">
                      http://
                    </span>
                    <span className="flex min-w-0 flex-1 flex-col gap-1">
                      <Label htmlFor="add-host" className="text-xs font-normal text-muted-foreground">
                        IP / 主机
                      </Label>
                      <Input
                        id="add-host"
                        value={addHost}
                        onChange={(e) => setAddHost(e.target.value)}
                        placeholder="100.112.17.123"
                      />
                    </span>
                    <span className="flex w-24 shrink-0 flex-col gap-1">
                      <Label htmlFor="add-port" className="text-xs font-normal text-muted-foreground">
                        端口
                      </Label>
                      <Input
                        id="add-port"
                        type="number"
                        min={1}
                        max={65535}
                        value={addPort}
                        onChange={(e) => setAddPort(e.target.value)}
                        placeholder="3900"
                      />
                    </span>
                  </div>
                  <p className="text-xs text-muted-foreground">建议填 Tailscale IP；端口默认 3900。</p>
                </div>
              ) : (
                <div className="flex flex-col gap-2">
                  <Label htmlFor="add-endpoint">服务地址（Endpoint）</Label>
                  <Input
                    id="add-endpoint"
                    value={addEndpoint}
                    onChange={(e) => setAddEndpoint(e.target.value)}
                    placeholder="https://…"
                  />
                  <p className="text-xs text-muted-foreground">
                    填 S3 兼容服务的地址，例如 https://s3.us-east-1.amazonaws.com。
                  </p>
                </div>
              )}
              {addKind === "s3" && (
                <>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-bucket">存储桶</Label>
                    <Input
                      id="add-bucket"
                      value={addBucket}
                      onChange={(e) => setAddBucket(e.target.value)}
                    />
                  </div>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-region">区域</Label>
                    <Input
                      id="add-region"
                      value={addRegion}
                      onChange={(e) => setAddRegion(e.target.value)}
                    />
                  </div>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-access-key">Access Key ID</Label>
                    <Input
                      id="add-access-key"
                      value={addAccessKey}
                      onChange={(e) => setAddAccessKey(e.target.value)}
                      autoComplete="off"
                    />
                  </div>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-secret">Secret Access Key</Label>
                    <Input
                      id="add-secret"
                      type="password"
                      value={addSecret}
                      onChange={(e) => setAddSecret(e.target.value)}
                      autoComplete="new-password"
                    />
                  </div>
                </>
              )}
              {addKind === "disk" ? (
                <div className="flex flex-col gap-2">
                  <button
                    type="button"
                    onClick={() => setAddAdvOpen((o) => !o)}
                    className="flex items-center justify-between text-sm font-medium"
                    aria-expanded={addAdvOpen}
                  >
                    高级选项
                    <ChevronDown className={cn("size-4 transition-transform", addAdvOpen && "rotate-180")} />
                  </button>
                  {addAdvOpen && (
                    <div className="flex flex-col gap-2">
                      <Label htmlFor="add-capacity">总容量（GiB）（可选）</Label>
                      <Input
                        id="add-capacity"
                        type="number"
                        min={1}
                        value={addCapacityGiB}
                        onChange={(e) => setAddCapacityGiB(e.target.value)}
                        placeholder="例如：10"
                      />
                      <p className="text-xs text-muted-foreground">留空表示使用整块磁盘</p>
                    </div>
                  )}
                </div>
              ) : (
                <div className="flex flex-col gap-2">
                  <Label htmlFor="add-capacity">总容量（GiB）</Label>
                  <Input
                    id="add-capacity"
                    type="number"
                    min={1}
                    value={addCapacityGiB}
                    onChange={(e) => setAddCapacityGiB(e.target.value)}
                    placeholder="例如：10"
                  />
                  <p className="text-xs text-muted-foreground">S3 无配额查询接口，必须填写总容量。</p>
                </div>
              )}
              <div className="flex flex-col gap-2">
                <div className="flex items-start justify-between gap-2">
                  <div>
                    <Label htmlFor="add-frac">保留空间（全局）</Label>
                    <p className="mt-0.5 text-xs text-muted-foreground">
                      全局设置，适用于全部后端。100% 表示不预留空间，全部容量均可用；后端已用容量达到该比例后停止写入。
                    </p>
                  </div>
                  <span className="shrink-0 rounded-md bg-muted px-2 py-1 text-sm font-medium tabular-nums">
                    {addFracPct}%
                  </span>
                </div>
                <input
                  id="add-frac"
                  type="range"
                  min={50}
                  max={100}
                  step={1}
                  value={addFracPct}
                  onChange={(e) => setAddFracPct(e.target.value)}
                  className="w-full accent-primary"
                  aria-label="保留空间（全局）"
                />
                <div className="flex justify-between text-xs text-muted-foreground">
                  <span>50%</span>
                  <span>100%</span>
                </div>
              </div>
              {addKind === "s3" && testResult && (
                <p className={testResult.reachable ? "text-sm text-muted-foreground" : "text-sm text-destructive"}>
                  {testResult.reachable
                    ? `连接正常 · 已用 ${fmtSize(testResult.used_bytes ?? 0)} · ${testResult.object_count ?? 0} 个对象${
                        testResult.truncated ? "（对象过多，仅统计前 10 万个）" : ""
                      }${testNote ? ` ${testNote}` : ""}`
                    : `连接失败：${testResult.error || "无响应"}`}
                </p>
              )}
              {addError && <p className="text-sm text-destructive">{addError}</p>}
            </div>
          )}
          {addStep === 3 && addResult && (
            <div className="flex flex-col gap-3">
              {addResult.note && <p className="text-sm text-muted-foreground">{addResult.note}</p>}
              {addResult.docker_command ? (
                <>
                  <div className="flex flex-col gap-2">
                    <Label>在目标服务器上执行：</Label>
                    <pre className="overflow-x-auto rounded-md bg-muted p-3 text-xs leading-relaxed whitespace-pre-wrap break-all">
                      {addResult.docker_command}
                    </pre>
                  </div>
                  <div className="flex items-center justify-between gap-2">
                    <Button
                      variant="outline"
                      onClick={() => void copyText(addResult.docker_command!)}
                    >
                      <Copy className="size-3.5" />
                      复制命令
                    </Button>
                    <div className="flex flex-wrap items-center gap-2">
                      <Button variant="outline" onClick={() => void doCheckAdded()}>
                        检查连接
                      </Button>
                      {addCheckResult && <span className="text-sm text-muted-foreground">{addCheckResult}</span>}
                      <Button
                        onClick={() => {
                          setAddOpen(false);
                          resetAddForm();
                        }}
                      >
                        完成
                      </Button>
                    </div>
                  </div>
                </>
              ) : (
                <div className="flex flex-col items-center gap-2 py-4 text-center">
                  <span className="flex size-12 items-center justify-center rounded-full bg-primary/10 text-primary">
                    <Check className="size-6" />
                  </span>
                  <p className="font-medium">后端 {addResult.backend.name} 已添加</p>
                  <p className="text-sm text-muted-foreground">
                    总容量 {Math.round(addResult.backend.capacity_bytes / GiB)} GiB
                  </p>
                  <div className="mt-2 flex flex-wrap items-center justify-center gap-2">
                    <Button variant="outline" onClick={() => void doCheckAdded()}>
                      检查连接
                    </Button>
                    {addCheckResult && <span className="text-sm text-muted-foreground">{addCheckResult}</span>}
                    <Button
                      onClick={() => {
                        setAddOpen(false);
                        resetAddForm();
                      }}
                    >
                      完成
                    </Button>
                  </div>
                </div>
              )}
            </div>
          )}
          <DialogFooter>
            {addStep === 1 && (
              <>
                <Button variant="outline" onClick={() => setAddOpen(false)}>
                  取消
                </Button>
                <Button onClick={() => setAddStep(2)} disabled={!addKind}>
                  下一步
                </Button>
              </>
            )}
            {addStep === 2 && (
              <>
                <Button variant="outline" onClick={() => setAddStep(1)}>
                  上一步
                </Button>
                {addKind === "s3" && (
                  <Button variant="outline" onClick={() => void doTest()} disabled={testBusy}>
                    {testBusy ? "测试中…" : "测试连接"}
                  </Button>
                )}
                <Button onClick={() => void doAdd()} disabled={addSaving}>
                  {addSaving ? "保存中…" : addKind === "disk" ? "生成部署命令" : "添加后端"}
                </Button>
              </>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Docker command dialog */}
      <Dialog open={dockerTarget !== null} onOpenChange={(o) => !o && setDockerTarget(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Docker 命令：{dockerTarget}</DialogTitle>
          </DialogHeader>
          {dockerLoading ? (
            <Skeleton className="h-24 w-full" />
          ) : (
            <pre className="overflow-x-auto rounded-md bg-muted p-3 text-xs leading-relaxed whitespace-pre-wrap break-all">
              {dockerCommand}
            </pre>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setDockerTarget(null)}>
              关闭
            </Button>
            <Button disabled={!dockerCommand} onClick={() => void copyText(dockerCommand)}>
              <Copy className="size-4" />
              复制命令
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Delete backend dialog */}
      <Dialog
        open={deleteTarget !== null}
        onOpenChange={(o) => {
          if (!o) {
            setDeleteTarget(null);
            setDeleteResult(null);
          }
        }}
      >
        <DialogContent className="max-h-[90vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle>删除后端「{deleteTarget?.name}」</DialogTitle>
          </DialogHeader>
          {deleteResult ? (
            <div className="flex flex-col gap-3">
              <p className="flex items-center gap-2 text-sm font-medium">
                <Check className="size-4 text-green-500" />
                已强制删除 {deleteResult.backend}
              </p>
              <p className="text-sm text-muted-foreground">
                已丢弃 FreePool 里的记录：{deleteResult.discarded?.live ?? 0} 个文件、
                {deleteResult.discarded?.trash ?? 0} 个回收站文件、
                {deleteResult.discarded?.intents ?? 0} 个待上传。
              </p>
              {deleteResult.note && <p className="text-sm text-muted-foreground">{deleteResult.note}</p>}
              {deleteResult.cleanup_command && (
                <div className="flex flex-col gap-2">
                  <Label>节点清理命令（在该服务器上运行）</Label>
                  <pre className="overflow-x-auto rounded-md bg-muted p-3 text-xs leading-relaxed whitespace-pre-wrap break-all">
                    {deleteResult.cleanup_command}
                  </pre>
                  <div>
                    <Button
                      variant="outline"
                      onClick={() => void copyText(deleteResult.cleanup_command!)}
                    >
                      <Copy className="size-3.5" />
                      复制命令
                    </Button>
                  </div>
                </div>
              )}
            </div>
          ) : (
            <div className="flex flex-col gap-4">
              {/* (a) plain delete */}
              <label className="flex cursor-pointer flex-col gap-1 rounded-lg border p-3 hover:bg-accent/50">
                <span className="flex items-center gap-2 text-sm font-medium">
                  <input
                    type="radio"
                    name="delete-mode"
                    checked={deleteMode === "plain"}
                    onChange={() => setDeleteMode("plain")}
                  />
                  直接删除
                </span>
                {deleteCounts.total === 0 ? (
                  <span className="pl-6 text-sm text-muted-foreground">
                    该后端是空的，可以直接删除，只删 FreePool 里的后端记录和密钥。
                  </span>
                ) : (
                  <span className="pl-6 text-sm text-destructive">
                    现在删不了：上面还有 {deleteCounts.live} 个文件、{deleteCounts.trash} 个回收站文件、
                    {deleteCounts.intents} 个待上传。先选下面的「迁移后删除」或「强制删除」。
                  </span>
                )}
              </label>

              {/* (b) migrate then delete */}
              <label className="flex cursor-pointer flex-col gap-2 rounded-lg border p-3 hover:bg-accent/50">
                <span className="flex items-center gap-2 text-sm font-medium">
                  <input
                    type="radio"
                    name="delete-mode"
                    checked={deleteMode === "migrate"}
                    onChange={() => setDeleteMode("migrate")}
                  />
                  迁移后删除
                </span>
                <span className="pl-6 text-sm text-muted-foreground">
                  先把文件完整迁移到别的后端，迁移完成并对账通过后才删除本后端；迁移失败时本后端保留不动。
                </span>
                {deleteMode === "migrate" && (
                  <span className="flex flex-col gap-2 pl-6">
                    <span className="flex flex-wrap gap-4 text-sm">
                      <label className="flex cursor-pointer items-center gap-1.5">
                        <input
                          type="radio"
                          name="migrate-mode"
                          checked={migrateMode === "auto"}
                          onChange={() => setMigrateMode("auto")}
                        />
                        自动选择目标
                      </label>
                      <label className="flex cursor-pointer items-center gap-1.5">
                        <input
                          type="radio"
                          name="migrate-mode"
                          checked={migrateMode === "fixed"}
                          onChange={() => setMigrateMode("fixed")}
                        />
                        固定位置
                      </label>
                    </span>
                    {migrateMode === "fixed" &&
                      (otherBackends.length ? (
                        <Select value={migrateDest} onValueChange={setMigrateDest}>
                          <SelectTrigger>
                            <SelectValue placeholder="选择目标后端" />
                          </SelectTrigger>
                          <SelectContent>
                            {otherBackends.map((b) => (
                              <SelectItem key={b.name} value={b.name}>
                                {b.name}（{b.kind === "disk" ? "服务器" : "S3"}，剩余{" "}
                                {fmtSize(b.effective_free_bytes)}）
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      ) : (
                        <span className="text-sm text-muted-foreground">没有其他后端可选。</span>
                      ))}
                  </span>
                )}
              </label>

              {/* (c) force delete */}
              <label className="flex cursor-pointer flex-col gap-2 rounded-lg border border-destructive/50 p-3 hover:bg-accent/50">
                <span className="flex items-center gap-2 text-sm font-medium text-destructive">
                  <input
                    type="radio"
                    name="delete-mode"
                    checked={deleteMode === "force"}
                    onChange={() => setDeleteMode("force")}
                  />
                  强制删除
                </span>
                <span className="pl-6 text-sm text-muted-foreground">
                  从 FreePool 里丢弃该后端和它上面所有文件的记录（{deleteCounts.live} 个文件、
                  {deleteCounts.trash} 个回收站文件、{deleteCounts.intents} 个待上传），不可恢复。
                  但远端对象不会被删：节点磁盘 / 桶里的文件还在，需要另外清理
                  {deleteTarget?.kind === "disk" ? "（删除后会给出节点清理命令）" : "（去桶里删）"}。
                </span>
                {deleteMode === "force" && (
                  <span className="flex flex-col gap-2 pl-6">
                    <Label htmlFor="force-name">输入后端名称「{deleteTarget?.name}」确认</Label>
                    <Input
                      id="force-name"
                      value={forceName}
                      onChange={(e) => setForceName(e.target.value)}
                      placeholder={deleteTarget?.name}
                      autoComplete="off"
                    />
                  </span>
                )}
              </label>
            </div>
          )}
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setDeleteTarget(null);
                setDeleteResult(null);
              }}
            >
              {deleteResult ? "关闭" : "取消"}
            </Button>
            {!deleteResult && (
              <Button
                variant={deleteMode === "force" ? "destructive" : "default"}
                disabled={confirmDisabled}
                onClick={() => void doDelete()}
              >
                {deleting
                  ? "处理中…"
                  : deleteMode === "plain"
                    ? "删除"
                    : deleteMode === "migrate"
                      ? "开始迁移并删除"
                      : "强制删除"}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
