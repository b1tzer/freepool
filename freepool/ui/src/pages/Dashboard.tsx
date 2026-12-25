import { ArrowUpToLine, Database, Gauge, Plus, ShieldCheck } from "lucide-react";
import { useEffect, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { fetchBackends, fetchQuota } from "@/lib/api";
import type { BackendInfo, QuotaResponse } from "@/lib/types";
import { fmtSize } from "@/lib/utils";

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
  const [backends, setBackends] = useState<BackendInfo[]>([]);
  const [loading, setLoading] = useState(true);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    Promise.all([fetchQuota(), fetchBackends()])
      .then(([q, b]) => {
        if (cancelled) return;
        setQuota(q);
        setBackends(b.backends || []);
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
  const onlineByName = new Map(backends.map((b) => [b.name, b.is_up]));

  const stats = [
    { label: "总容量", value: loading ? "—" : fmtSize(totalCap), caption: "", icon: Database },
    { label: "已用", value: loading ? "—" : fmtSize(totalUsed), caption: "", icon: Gauge },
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
      <div className="grid grid-cols-2 gap-3 sm:gap-4 lg:grid-cols-3">
        {stats.map((s) => {
          const Icon = s.icon;
          return (
            <Card
              key={s.label}
              className={`gap-2 py-4 sm:py-5 ${s.label === "有效剩余" ? "col-span-2 lg:col-span-1" : ""}`}
            >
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
                {s.caption && <p className="text-xs text-muted-foreground">{s.caption}</p>}
              </CardContent>
            </Card>
          );
        })}
      </div>

      {/* Bento: capacity + quick actions */}
      <div className="grid gap-4 sm:gap-5 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader className="pb-2">
            <CardTitle>存储总览（{loading ? "…" : (quota?.backends.length ?? 0)} 个后端）</CardTitle>
            <CardDescription>{stopPct}% 停写线</CardDescription>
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
            {(quota?.backends || []).map((b) => {
              const pct = b.capacity_bytes ? Math.min(100, (b.used_bytes / b.capacity_bytes) * 100) : 0;
              const isUp = onlineByName.get(b.name) ?? true;
              return (
                <div key={b.name} className="flex items-center gap-4">
                  <div className="flex min-w-0 flex-1 flex-col gap-2">
                    <div className="flex flex-wrap items-baseline justify-between gap-2">
                      <p className="flex items-center gap-2 truncate font-medium tracking-tight">
                        <span
                          className={`size-2 shrink-0 rounded-full ${isUp ? "bg-emerald-500" : "bg-destructive"}`}
                          title={isUp ? "在线" : "离线"}
                        />
                        {b.name}{" "}
                        <span className="text-sm font-normal text-muted-foreground">桶 {b.bucket}</span>
                        <span className="text-xs font-normal text-muted-foreground">{isUp ? "在线" : "离线"}</span>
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
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
