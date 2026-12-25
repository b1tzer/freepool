import { ArrowUpToLine, Database, Gauge, Layers, Plus, ShieldCheck } from "lucide-react";
import { useEffect, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { fetchNodes, fetchQuota } from "@/lib/api";
import type { DiskNode, QuotaResponse } from "@/lib/types";
import { fmtSize } from "@/lib/utils";

const NAME_MAP: Record<string, string> = { "arm64-1-142779": "titan", gaia: "gaia", sphinx: "sphinx" };

// Donut colours cycle through the chart palette so backends are
// distinguishable at a glance; past the stop line a backend turns red.
const DONUT_COLORS = [
  "var(--chart-1)",
  "var(--chart-2)",
  "var(--chart-3)",
  "var(--chart-4)",
  "var(--chart-5)",
];

function CapacityRing({
  pct,
  stopPct,
  color,
  size = 64,
}: {
  pct: number;
  stopPct: number;
  color: string;
  size?: number;
}) {
  const stroke = 7;
  const r = (size - stroke) / 2;
  const c = 2 * Math.PI * r;
  const over = pct >= stopPct;
  const ringColor = over ? "var(--destructive)" : color;
  return (
    <div className="relative shrink-0" style={{ width: size, height: size }}>
      <svg width={size} height={size} className="-rotate-90">
        <circle cx={size / 2} cy={size / 2} r={r} fill="none" strokeWidth={stroke} className="stroke-muted" />
        <circle
          cx={size / 2}
          cy={size / 2}
          r={r}
          fill="none"
          strokeWidth={stroke}
          strokeLinecap="round"
          style={{ stroke: ringColor }}
          strokeDasharray={`${(Math.min(100, pct) / 100) * c} ${c}`}
          className="transition-all duration-500"
        />
      </svg>
      <span className="absolute inset-0 flex items-center justify-center text-xs font-semibold tabular-nums">
        {Math.round(pct)}%
      </span>
    </div>
  );
}

function QuotaBar({ pct, stopPct }: { pct: number; stopPct: number }) {
  return (
    <div className="relative h-2 w-full overflow-hidden rounded-full bg-primary/15">
      <div className="h-full bg-primary transition-all" style={{ width: `${Math.min(100, pct)}%` }} />
      <div className="absolute inset-y-0 w-0.5 bg-destructive" style={{ left: `${stopPct}%` }} />
    </div>
  );
}

export function Dashboard({
  refreshTick,
  onLoaded,
  onAddDevice,
  onUpload,
  readOnly,
}: {
  refreshTick: number;
  onLoaded: () => void;
  // v0.8.1: opens the add-device dialog (navigates to the Devices page).
  onAddDevice?: () => void;
  // v0.9.0: opens the file picker (navigates to the Files page).
  onUpload?: () => void;
  readOnly?: boolean;
}) {
  const [quota, setQuota] = useState<QuotaResponse | null>(null);
  const [nodes, setNodes] = useState<DiskNode[]>([]);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    Promise.all([fetchQuota(), fetchNodes()])
      .then(([q, n]) => {
        if (cancelled) return;
        setQuota(q);
        setNodes(n.nodes || []);
        onLoaded();
      })
      .catch((e) => {
        if (!cancelled) toast.error(`加载失败：${(e as Error).message}`);
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [refreshTick]);

  const stopPct = Math.round((quota?.write_stop_fraction ?? 0.85) * 100);
  const totalCap = (quota?.backends || []).reduce((s, b) => s + b.capacity_bytes, 0);
  const totalUsed = (quota?.backends || []).reduce((s, b) => s + b.used_bytes, 0);
  const totalFree = (quota?.backends || []).reduce((s, b) => s + b.effective_free_bytes, 0);
  const onlineNodes = nodes.filter((n) => n.is_up).length;

  const stats = [
    { label: "后端", value: loading ? "—" : String(quota?.backends.length ?? 0), caption: "个存储后端", icon: Layers },
    { label: "总容量", value: loading ? "—" : fmtSize(totalCap), caption: "全部后端加总", icon: Database },
    { label: "已用", value: loading ? "—" : fmtSize(totalUsed), caption: "已存文件大小", icon: Gauge },
    {
      label: "有效剩余",
      value: loading ? "—" : fmtSize(totalFree),
      caption: `${stopPct}% 停写线内可用`,
      icon: ShieldCheck,
    },
  ];

  return (
    <div className="flex flex-col gap-4 sm:gap-5">
      {/* Summary stats */}
      <div className="grid grid-cols-2 gap-3 sm:gap-4 lg:grid-cols-4">
        {stats.map((s) => {
          const Icon = s.icon;
          return (
            <Card key={s.label} className="gap-2 py-4 sm:py-5">
              <CardContent className="flex flex-col gap-2 px-4 sm:px-5">
                <span className="flex items-center gap-1.5 text-xs font-medium tracking-wide text-muted-foreground uppercase">
                  <Icon className="size-3.5 text-primary" />
                  {s.label}
                </span>
                {loading ? (
                  <Skeleton className="h-8 w-24" />
                ) : (
                  <p className="text-2xl font-semibold tracking-tight tabular-nums sm:text-[28px]">{s.value}</p>
                )}
                <p className="text-xs text-muted-foreground">{s.caption}</p>
              </CardContent>
            </Card>
          );
        })}
      </div>

      {/* Bento: capacity + quick actions */}
      <div className="grid gap-4 sm:gap-5 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader className="pb-2">
            <CardTitle>存储总览</CardTitle>
            <CardDescription>
              红色竖线是 {stopPct}% 停写线：用到这里就只读不写，不会自动扩容扣费。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-5">
            {loading && (
              <>
                <Skeleton className="h-16 w-full" />
                <Skeleton className="h-16 w-full" />
              </>
            )}
            {!loading && (!quota || !quota.backends.length) && (
              <div className="flex flex-col items-start gap-2 py-6">
                <p className="text-sm font-medium">还没有配置后端</p>
                <p className="text-sm text-muted-foreground">先添加一台服务器或一个 S3 桶，文件才有地方放。</p>
                <RoButton readOnly={readOnly}>
                  <Button size="sm" disabled={readOnly} onClick={onAddDevice} className="mt-1">
                    <Plus className="size-4" />
                    添加设备
                  </Button>
                </RoButton>
              </div>
            )}
            {(quota?.backends || []).map((b, i) => {
              const pct = b.capacity_bytes ? Math.min(100, (b.used_bytes / b.capacity_bytes) * 100) : 0;
              return (
                <div key={b.name} className="flex items-center gap-4">
                  <CapacityRing pct={pct} stopPct={stopPct} color={DONUT_COLORS[i % DONUT_COLORS.length]} />
                  <div className="flex min-w-0 flex-1 flex-col gap-2">
                    <div className="flex flex-wrap items-baseline justify-between gap-2">
                      <p className="truncate font-medium tracking-tight">
                        {b.name}{" "}
                        <span className="text-sm font-normal text-muted-foreground">桶 {b.bucket}</span>
                      </p>
                      {b.write_allowed ? (
                        <Badge variant="outline" className="border-primary/30 text-primary">
                          可写入
                        </Badge>
                      ) : (
                        <Badge variant="secondary">已停写</Badge>
                      )}
                    </div>
                    <QuotaBar pct={pct} stopPct={stopPct} />
                    <p className="flex flex-wrap justify-between gap-2 text-sm tabular-nums">
                      <span>
                        已用 {fmtSize(b.used_bytes)} / 总容量 {fmtSize(b.capacity_bytes)}
                      </span>
                      <span className="text-muted-foreground">有效剩余 {fmtSize(b.effective_free_bytes)}</span>
                    </p>
                    {b.reserved_bytes > 0 && (
                      <p className="text-xs text-muted-foreground">已预留 {fmtSize(b.reserved_bytes)}</p>
                    )}
                  </div>
                </div>
              );
            })}
          </CardContent>
        </Card>

        {/* Quick actions */}
        <Card>
          <CardHeader className="pb-2">
            <CardTitle>快捷操作</CardTitle>
            <CardDescription>
              {nodes.length ? `${onlineNodes} / ${nodes.length} 台节点在线` : "常用操作，一键直达"}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            <RoButton readOnly={readOnly}>
              <Button disabled={readOnly} onClick={onUpload} className="w-full justify-start">
                <ArrowUpToLine className="size-4" />
                上传文件
              </Button>
            </RoButton>
            <RoButton readOnly={readOnly}>
              <Button variant="outline" disabled={readOnly} onClick={onAddDevice} className="w-full justify-start">
                <Plus className="size-4" />
                添加设备
              </Button>
            </RoButton>
            <p className="pt-2 text-xs leading-relaxed text-muted-foreground">
              文件直传到存储后端，不经过本站服务器；小文件先装 U3，大文件进本地盘。
            </p>
          </CardContent>
        </Card>
      </div>

      {/* Nodes */}
      <Card>
        <CardHeader className="pb-2">
          <div className="flex items-start justify-between gap-2">
            <div className="flex flex-col gap-1.5">
              <CardTitle>接入设备</CardTitle>
              <CardDescription>每台节点各存完整文件，不切分；一台机器坏了只丢它上面那份文件，重要文件请另外备份。</CardDescription>
            </div>
            <RoButton readOnly={readOnly}>
              <Button size="sm" disabled={readOnly} onClick={onAddDevice} className="shrink-0">
                <Plus className="size-4" />
                添加设备
              </Button>
            </RoButton>
          </div>
        </CardHeader>
        <CardContent className="flex flex-col gap-1">
          {loading ? (
            <>
              <Skeleton className="h-14 w-full" />
              <Skeleton className="h-14 w-full" />
            </>
          ) : nodes.length === 0 ? (
            <p className="py-4 text-sm text-muted-foreground">没有节点数据。</p>
          ) : (
            nodes.map((n) => {
              const name = NAME_MAP[n.hostname] || n.hostname;
              const diskPct = n.data_total_bytes
                ? Math.min(100, ((n.data_total_bytes - n.data_available_bytes) / n.data_total_bytes) * 100)
                : 0;
              return (
                <div
                  key={n.id || n.hostname}
                  className="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-lg px-2 py-3 transition-colors hover:bg-accent/50"
                >
                  <span
                    className={`size-2 shrink-0 rounded-full ${n.is_up ? "bg-emerald-500" : "bg-destructive"}`}
                    title={n.is_up ? "在线" : "离线"}
                  />
                  <div className="min-w-32">
                    <p className="font-medium tracking-tight">{name}</p>
                    <p className="text-xs text-muted-foreground">{n.hostname}</p>
                  </div>
                  <span className="text-sm text-muted-foreground">{n.addr}</span>
                  <span className="ml-auto hidden text-sm tabular-nums sm:inline">
                    {fmtSize(n.data_available_bytes)} / {fmtSize(n.data_total_bytes)}
                  </span>
                  <span className="hidden w-28 md:block">
                    <span className="relative block h-1.5 overflow-hidden rounded-full bg-primary/15">
                      <span className="block h-full bg-primary" style={{ width: `${diskPct}%` }} />
                    </span>
                  </span>
                  <Badge variant={n.is_up ? "outline" : "destructive"} className={n.is_up ? "border-emerald-500/40 text-emerald-600 dark:text-emerald-400" : ""}>
                    {n.is_up ? "在线" : "离线"}
                  </Badge>
                  <span className="text-xs text-muted-foreground">{n.version || "-"}</span>
                </div>
              );
            })
          )}
        </CardContent>
      </Card>
    </div>
  );
}
