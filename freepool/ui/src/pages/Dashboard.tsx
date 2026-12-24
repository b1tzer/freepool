import { Plus } from "lucide-react";
import { useEffect, useState } from "react";
import { toast } from "sonner";

import { RoButton } from "@/components/read-only";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { fetchNodes, fetchQuota } from "@/lib/api";
import type { DiskNode, QuotaResponse } from "@/lib/types";
import { fmtSize } from "@/lib/utils";

const NAME_MAP: Record<string, string> = { "arm64-1-142779": "titan", gaia: "gaia", sphinx: "sphinx" };

function QuotaBar({ pct, stopPct }: { pct: number; stopPct: number }) {
  return (
    <div className="relative h-2.5 w-full overflow-hidden rounded-full bg-primary/15">
      <div className="h-full bg-primary transition-all" style={{ width: `${Math.min(100, pct)}%` }} />
      <div className="absolute inset-y-0 w-0.5 bg-destructive" style={{ left: `${stopPct}%` }} />
    </div>
  );
}

export function Dashboard({
  refreshTick,
  onLoaded,
  onAddDevice,
  readOnly,
}: {
  refreshTick: number;
  onLoaded: () => void;
  // v0.8.1: opens the add-device dialog (navigates to the Devices page).
  onAddDevice?: () => void;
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

  return (
    <div className="flex flex-col gap-6">
      {/* Summary */}
      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        {[
          { label: "后端", value: loading ? "—" : String(quota?.backends.length ?? 0) },
          { label: "总容量", value: loading ? "—" : fmtSize(totalCap) },
          { label: "已用", value: loading ? "—" : fmtSize(totalUsed) },
          { label: "有效剩余", value: loading ? "—" : fmtSize(totalFree) },
        ].map((s) => (
          <Card key={s.label} className="gap-1 py-4">
            <CardHeader className="px-4 pb-0">
              <CardDescription>{s.label}</CardDescription>
            </CardHeader>
            <CardContent className="px-4">
              {loading ? <Skeleton className="h-7 w-20" /> : <p className="text-2xl font-semibold">{s.value}</p>}
            </CardContent>
          </Card>
        ))}
      </div>

      {/* Quota */}
      <Card>
        <CardHeader>
          <CardTitle>存储总览</CardTitle>
          <CardDescription>
            红色竖线是 {stopPct}% 停写线：用到这里就只读不写，不会自动扩容扣费。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-6">
          {loading && (
            <>
              <Skeleton className="h-16 w-full" />
              <Skeleton className="h-16 w-full" />
            </>
          )}
          {!loading && (!quota || !quota.backends.length) && (
            <p className="text-sm text-muted-foreground">没有配置后端。</p>
          )}
          {(quota?.backends || []).map((b) => {
            const pct = b.capacity_bytes ? Math.min(100, (b.used_bytes / b.capacity_bytes) * 100) : 0;
            return (
              <div key={b.name} className="flex flex-col gap-2">
                <div className="flex flex-wrap items-baseline justify-between gap-2">
                  <p className="font-medium">
                    {b.name}{" "}
                    <span className="text-sm font-normal text-muted-foreground">桶 {b.bucket}</span>
                  </p>
                  {b.write_allowed ? <Badge>可写入</Badge> : <Badge variant="secondary">已停写</Badge>}
                </div>
                <QuotaBar pct={pct} stopPct={stopPct} />
                <div className="flex flex-wrap justify-between gap-2 text-sm">
                  <span>
                    已用 {fmtSize(b.used_bytes)} / 总容量 {fmtSize(b.capacity_bytes)}
                  </span>
                  <span className="text-muted-foreground">有效剩余 {fmtSize(b.effective_free_bytes)}</span>
                </div>
                <p className="text-sm text-muted-foreground">
                  {stopPct}% 停写线内可用 {fmtSize(b.effective_capacity_bytes)}
                  {b.reserved_bytes ? ` · 已预留 ${fmtSize(b.reserved_bytes)}` : ""}
                </p>
              </div>
            );
          })}
        </CardContent>
      </Card>

      {/* Nodes */}
      <Card>
        <CardHeader>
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
        <CardContent>
          {loading ? (
            <Skeleton className="h-24 w-full" />
          ) : nodes.length === 0 ? (
            <p className="text-sm text-muted-foreground">没有节点数据。</p>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>节点</TableHead>
                  <TableHead>地址</TableHead>
                  <TableHead>状态</TableHead>
                  <TableHead>配额</TableHead>
                  <TableHead>磁盘剩余 / 总量</TableHead>
                  <TableHead>版本</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {nodes.map((n) => {
                  const name = NAME_MAP[n.hostname] || n.hostname;
                  return (
                    <TableRow key={n.id || n.hostname}>
                      <TableCell>
                        <span className="font-medium">{name}</span>
                        <br />
                        <span className="text-xs text-muted-foreground">{n.hostname}</span>
                      </TableCell>
                      <TableCell>{n.addr}</TableCell>
                      <TableCell>
                        {n.is_up ? <Badge>在线</Badge> : <Badge variant="destructive">离线</Badge>}
                      </TableCell>
                      <TableCell>{fmtSize(n.capacity_bytes)}</TableCell>
                      <TableCell>
                        {fmtSize(n.data_available_bytes)} / {fmtSize(n.data_total_bytes)}
                      </TableCell>
                      <TableCell>{n.version || "-"}</TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
