import {
  ArrowRightLeft,
  Check,
  Cloud,
  Copy,
  FolderOpen,
  HardDrive,
  Plus,
  RefreshCw,
  Server,
  Terminal,
  Trash2,
} from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { toast } from "sonner";

import { DeviceFilesView } from "@/pages/DeviceFiles";
import { RoButton } from "@/components/read-only";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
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
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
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
import { fmtSize, fmtTime } from "@/lib/utils";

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

// Same pattern as the Dashboard quota bar: the red line is the
// write-stop line; past it the backend goes read-only.
function UsageBar({ pct, stopPct }: { pct: number; stopPct: number }) {
  return (
    <div className="relative h-2.5 w-full overflow-hidden rounded-full bg-primary/15">
      <div className="h-full bg-primary transition-all" style={{ width: `${Math.min(100, pct)}%` }} />
      <div className="absolute inset-y-0 w-0.5 bg-destructive" style={{ left: `${stopPct}%` }} />
    </div>
  );
}

// S3 check result (v0.10.0): the check also recomputes used space
// from a bucket listing — show it next to the reachability result.
function usedSuffix(r: { used_bytes?: number; object_count?: number; truncated?: boolean }): string {
  if (r.used_bytes == null || r.object_count == null) return "";
  return ` · 已用 ${fmtSize(r.used_bytes)} · ${r.object_count} 个对象${
    r.truncated ? "（对象过多，仅统计前 10 万个）" : ""
  }`;
}

export function DevicesPage({
  refreshTick,
  onLoaded,
  readOnly,
  onMigrationUpdate,
  addOpenRequest,
  onAddOpenConsumed,
}: {
  refreshTick: number;
  onLoaded: () => void;
  readOnly?: boolean;
  onMigrationUpdate?: () => void;
  // v0.8.1: set by the Dashboard's 添加设备 button — open the add dialog once, then consume.
  addOpenRequest?: boolean;
  onAddOpenConsumed?: () => void;
}) {
  const [backends, setBackends] = useState<BackendInfo[]>([]);
  const [jobs, setJobs] = useState<MigrationJob[]>([]);
  const [stopPct, setStopPct] = useState(85);
  const [loading, setLoading] = useState(true);

  // Add dialog
  const [addOpen, setAddOpen] = useState(false);
  const [addKind, setAddKind] = useState<"disk" | "s3">("disk");
  const [addName, setAddName] = useState("");
  const [addEndpoint, setAddEndpoint] = useState("");
  const [addCapacityGiB, setAddCapacityGiB] = useState("");
  const [addBucket, setAddBucket] = useState("");
  const [addRegion, setAddRegion] = useState("");
  const [addAccessKey, setAddAccessKey] = useState("");
  const [addSecret, setAddSecret] = useState("");
  const [addSaving, setAddSaving] = useState(false);
  const [addError, setAddError] = useState("");
  const [addResult, setAddResult] = useState<CreateBackendResponse | null>(null);
  const [addCheckResult, setAddCheckResult] = useState<string>("");
  // S3 connectivity pre-check (v0.10.0): tests the form values
  // before saving; a matched capacity preset prefills the capacity
  // field (only when it is still empty — the user can change it).
  const [testBusy, setTestBusy] = useState(false);
  const [testResult, setTestResult] = useState<BackendTestResult | null>(null);
  const [testNote, setTestNote] = useState("");

  // Per-device file browser (v0.10.0): which backend's files are
  // shown; null = the backend list.
  const [selectedBackend, setSelectedBackend] = useState<BackendInfo | null>(null);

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
      setStopPct(Math.round((q.write_stop_fraction ?? 0.85) * 100));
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
    setAddKind("disk");
    setAddName("");
    setAddEndpoint("");
    setAddCapacityGiB("");
    setAddBucket("");
    setAddRegion("");
    setAddAccessKey("");
    setAddSecret("");
    setAddError("");
    setAddResult(null);
    setAddCheckResult("");
    setTestResult(null);
    setTestNote("");
    setTestBusy(false);
  };

  // v0.8.1: the Dashboard's 添加设备 button navigates here with a
  // request to open the add dialog. Open it once, then consume the
  // request so later visits to this page do not reopen it.
  useEffect(() => {
    if (!addOpenRequest) return;
    resetAddForm();
    setAddOpen(true);
    onAddOpenConsumed?.();
  }, [addOpenRequest, onAddOpenConsumed]);

  const nameError = (): string => {
    const n = addName.trim();
    if (!n) return "";
    if (!NAME_RE.test(n)) return "名称只能用小写字母、数字和 -，首尾必须是字母或数字，1–64 个字符。";
    if (addKind === "disk" && !n.endsWith("-disk")) return "服务器后端名称必须以 -disk 结尾。";
    if (addKind === "s3" && n.endsWith("-disk")) return "S3 后端名称不能以 -disk 结尾。";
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
    const endpoint = addEndpoint.trim();
    if (!endpoint) {
      setAddError("请填写地址。");
      return;
    }
    const capGiB = addCapacityGiB.trim() === "" ? 0 : Number(addCapacityGiB);
    if (Number.isNaN(capGiB) || capGiB < 0) {
      setAddError("容量必须是大于等于 0 的数字（GiB）。");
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
      if (capGiB <= 0) {
        setAddError("S3 需要填写容量（GiB），这是要强制执行的配额。");
        return;
      }
    }
    setAddSaving(true);
    setAddError("");
    try {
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

  return (
    <div className="flex flex-col gap-6">
      {/* Header actions */}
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
        <Button variant="outline" onClick={() => void load()}>
          <RefreshCw className="size-4" />
          刷新
        </Button>
      </div>

      {selectedBackend ? (
        <DeviceFilesView
          backend={selectedBackend}
          readOnly={readOnly}
          onBack={() => setSelectedBackend(null)}
          onFilesChanged={() => void loadBackends()}
        />
      ) : (
        <>
      {/* Backend list */}
      <Card>
        <CardHeader>
          <CardTitle>后端</CardTitle>
          <CardDescription>
            {stopPct}% 停写线。文件整份存放，不切分。
          </CardDescription>
        </CardHeader>
        <CardContent>
          {loading ? (
            <div className="flex flex-col gap-3">
              <Skeleton className="h-16 w-full" />
              <Skeleton className="h-16 w-full" />
            </div>
          ) : backends.length === 0 ? (
            <div className="flex flex-col items-center gap-2 py-12 text-center">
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
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>设备</TableHead>
                  <TableHead className="w-64">容量</TableHead>
                  <TableHead>文件</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead className="text-right">操作</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {backends.map((b) => {
                  const pct = b.capacity_bytes
                    ? Math.min(100, (b.used_bytes / b.capacity_bytes) * 100)
                    : 0;
                  const KindIcon = b.kind === "disk" ? Server : Cloud;
                  return (
                    <TableRow key={b.name}>
                      <TableCell>
                        <button
                          className="flex items-center gap-2 font-medium hover:underline"
                          onClick={() => setSelectedBackend(b)}
                          title="查看该设备的文件"
                        >
                          <span
                            className={`flex size-7 shrink-0 items-center justify-center rounded-md ${
                              b.kind === "disk"
                                ? "bg-primary/10 text-primary"
                                : "bg-teal-500/10 text-teal-600 dark:text-teal-400"
                            }`}
                          >
                            <KindIcon className="size-4" />
                          </span>
                          {b.name}
                          <Badge variant="outline">{b.kind === "disk" ? "服务器" : "S3"}</Badge>
                        </button>
                        <span className="mt-0.5 block text-xs text-muted-foreground">
                          {b.endpoint}
                          {b.kind === "s3" ? ` · 桶 ${b.bucket} · ${b.region}` : ""}
                        </span>
                      </TableCell>
                      <TableCell>
                        {b.capacity_bytes ? (
                          <div className="flex flex-col gap-1.5">
                            <UsageBar pct={pct} stopPct={stopPct} />
                            <span className="text-xs text-muted-foreground">
                              已用 {fmtSize(b.used_bytes)} / {fmtSize(b.capacity_bytes)} · 剩余{" "}
                              {fmtSize(b.effective_free_bytes)}
                            </span>
                          </div>
                        ) : (
                          <span className="text-xs text-muted-foreground">
                            容量未设置，首次检查连接时自动检测
                          </span>
                        )}
                      </TableCell>
                      <TableCell className="text-sm">
                        {b.live_files} 个文件
                        <span className="block text-xs text-muted-foreground">
                          回收站 {b.trash_files} · 待上传 {b.intents}
                        </span>
                      </TableCell>
                      <TableCell>
                        <span className="flex items-center gap-1.5 text-sm">
                          <span
                            className={`size-2 shrink-0 rounded-full ${b.is_up ? "bg-emerald-500" : "bg-destructive"}`}
                          />
                          {b.is_up ? "在线" : "离线"}
                        </span>
                        <span className="text-xs text-muted-foreground">{b.version || "—"}</span>
                      </TableCell>
                      <TableCell>
                        <div className="flex flex-wrap justify-end gap-1">
                          <Button variant="outline" size="sm" onClick={() => setSelectedBackend(b)}>
                            <FolderOpen className="size-3.5" />
                            文件
                          </Button>
                          <Button
                            variant="outline"
                            size="sm"
                            disabled={checkBusy === b.name}
                            onClick={() => void doCheck(b)}
                          >
                            {checkBusy === b.name ? "检查中…" : "检查连接"}
                          </Button>
                          {b.kind === "disk" && (
                            <Button variant="outline" size="sm" onClick={() => void openDockerCommand(b.name)}>
                              <Terminal className="size-3.5" />
                              Docker 命令
                            </Button>
                          )}
                          <RoButton readOnly={readOnly}>
                            <Button
                              variant="outline"
                              size="sm"
                              disabled={readOnly}
                              onClick={() => openDelete(b)}
                            >
                              <Trash2 className="size-3.5" />
                              删除
                            </Button>
                          </RoButton>
                        </div>
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {/* Migrations */}
      <Card>
        <CardHeader>
          <CardTitle>迁移任务</CardTitle>
          <CardDescription>
            迁移进行时全站只读，上传和删除暂停。
          </CardDescription>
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
                    正在搬 {activeJob.current_file}（{fmtSize(activeJob.current_bytes)} /{" "}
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
                  <Button variant="outline" size="sm" onClick={() => void doCancelJob(activeJob)}>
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
                  className={`flex flex-wrap items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm hover:bg-accent ${
                    j.id === activeJobId ? "bg-accent" : ""
                  }`}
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
        </>
      )}

      {/* Add backend dialog */}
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
            <DialogDescription>
              添加一个存储后端。
            </DialogDescription>
          </DialogHeader>
          {addResult ? (
            <div className="flex flex-col gap-3">
              <p className="text-sm">
                已添加后端 <span className="font-medium">{addResult.backend.name}</span>
                {addResult.reachable ? "，节点已在线。" : "。"}
              </p>
              {addResult.note && <p className="text-sm text-muted-foreground">{addResult.note}</p>}
              {addResult.docker_command && (
                <div className="flex flex-col gap-2">
                  <Label>在新服务器上运行（包含该节点的密钥，不要外发；可随时在设备页重新获取）</Label>
                  <pre className="overflow-x-auto rounded-md bg-muted p-3 text-xs leading-relaxed whitespace-pre-wrap break-all">
                    {addResult.docker_command}
                  </pre>
                  <div>
                    <Button
                      variant="outline"
                      size="sm"
                      onClick={() => void copyText(addResult.docker_command!)}
                    >
                      <Copy className="size-3.5" />
                      复制命令
                    </Button>
                  </div>
                </div>
              )}
              <div className="flex flex-wrap items-center gap-2">
                <Button variant="outline" size="sm" onClick={() => void doCheckAdded()}>
                  检查连接
                </Button>
                {addCheckResult && <span className="text-sm text-muted-foreground">{addCheckResult}</span>}
              </div>
            </div>
          ) : (
            <div className="flex flex-col gap-4">
              <div className="flex flex-col gap-2">
                <Label htmlFor="add-kind">类型</Label>
                <Select
                  value={addKind}
                  onValueChange={(v) => {
                    setAddKind(v as "disk" | "s3");
                    setAddError("");
                  }}
                >
                  <SelectTrigger id="add-kind">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="disk">服务器（pool-agent 节点）</SelectItem>
                    <SelectItem value="s3">S3 兼容对象存储</SelectItem>
                  </SelectContent>
                </Select>
              </div>
              <div className="flex flex-col gap-2">
                <Label htmlFor="add-name">名称</Label>
                <Input
                  id="add-name"
                  value={addName}
                  onChange={(e) => setAddName(e.target.value)}
                  placeholder={addKind === "disk" ? "例如：gaia-disk" : "例如：u3-backup"}
                />
                <p className="text-xs text-muted-foreground">
                  1–64 个字符，小写字母、数字和 -，首尾是字母或数字；
                  {addKind === "disk" ? "服务器名称必须以 -disk 结尾。" : "S3 名称不能以 -disk 结尾。"}
                </p>
              </div>
              <div className="flex flex-col gap-2">
                <Label htmlFor="add-endpoint">{addKind === "disk" ? "服务器地址" : "S3 地址"}</Label>
                <Input
                  id="add-endpoint"
                  value={addEndpoint}
                  onChange={(e) => setAddEndpoint(e.target.value)}
                  placeholder={addKind === "disk" ? "例如：100.112.17.123" : "https://s3.example.com"}
                />
                <p className="text-xs text-muted-foreground">
                  {addKind === "disk"
                    ? "建议填 Tailscale IP；不填端口时自动用 3900。"
                    : "填 S3 兼容服务的地址，例如 https://s3.us-east-1.amazonaws.com。"}
                </p>
              </div>
              {addKind === "s3" && (
                <>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-bucket">桶名</Label>
                    <Input
                      id="add-bucket"
                      value={addBucket}
                      onChange={(e) => setAddBucket(e.target.value)}
                      placeholder="例如：my-bucket"
                    />
                  </div>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-region">区域</Label>
                    <Input
                      id="add-region"
                      value={addRegion}
                      onChange={(e) => setAddRegion(e.target.value)}
                      placeholder="auto（留空为 auto）"
                    />
                  </div>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-access-key">Access Key</Label>
                    <Input
                      id="add-access-key"
                      value={addAccessKey}
                      onChange={(e) => setAddAccessKey(e.target.value)}
                      autoComplete="off"
                    />
                  </div>
                  <div className="flex flex-col gap-2">
                    <Label htmlFor="add-secret">Secret</Label>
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
              <div className="flex flex-col gap-2">
                <Label htmlFor="add-capacity">容量（GiB）</Label>
                <Input
                  id="add-capacity"
                  inputMode="decimal"
                  value={addCapacityGiB}
                  onChange={(e) => setAddCapacityGiB(e.target.value)}
                  placeholder={addKind === "disk" ? "留空 = 整块磁盘" : "必填，强制执行的配额"}
                />
                <p className="text-xs text-muted-foreground">
                  {addKind === "disk"
                    ? "留空为整块磁盘；首次检查连接时按节点磁盘同步。"
                    : "容量为配额；测试连接后按服务商免费额度预填，可修改。"}
                </p>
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
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setAddOpen(false);
                resetAddForm();
              }}
            >
              {addResult ? "完成" : "取消"}
            </Button>
            {!addResult && addKind === "s3" && (
              <Button variant="outline" onClick={() => void doTest()} disabled={testBusy}>
                {testBusy ? "测试中…" : "测试连接"}
              </Button>
            )}
            {!addResult && (
              <Button onClick={() => void doAdd()} disabled={addSaving}>
                {addSaving ? "保存中…" : "保存"}
              </Button>
            )}
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Docker command dialog */}
      <Dialog open={dockerTarget !== null} onOpenChange={(o) => !o && setDockerTarget(null)}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Docker 命令：{dockerTarget}</DialogTitle>
            <DialogDescription>
              在这台服务器上运行，启动 pool-agent 节点。命令里包含该节点的密钥，不要外发；需要时可随时重新获取。
            </DialogDescription>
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
            <DialogDescription>选择一种删除方式。</DialogDescription>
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
                      size="sm"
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
                  先把文件整份搬到别的后端，搬完并对账通过后才删除本后端；迁移失败时本后端保留不动。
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
