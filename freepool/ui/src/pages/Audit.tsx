// Audit page (v0.14.0). Reached from Settings' 系统 card, from
// ⌘K and from the mobile More sheet — not from the sidebar.
// Filters (q, backend, action, result) are passed to the audit
// list endpoint as query params. The header has 返回设置; the
// sidebar gear stays highlighted while this page is open (see
// layout.tsx).
// v0.14.3: three source columns (IP / 客户端 / 接口) plus a client
// filter; the detail cell also carries the remaining source fields
// (platform / actor / user_agent) so no field is hidden.
import { ArrowLeft, ScrollText, Search } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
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
import { fetchAudit, fetchBackends } from "@/lib/api";
import type { AuditEntry } from "@/lib/types";
import { fmtTime } from "@/lib/utils";

export function AuditPage({
  refreshTick,
  onLoaded,
  onBackToSettings,
}: {
  refreshTick: number;
  onLoaded: () => void;
  onBackToSettings?: () => void;
}) {
  const [q, setQ] = useState("");
  const [backend, setBackend] = useState("");
  const [action, setAction] = useState("");
  const [result, setResult] = useState("");
  const [client, setClient] = useState("");
  const [backends, setBackends] = useState<string[]>([]);
  const [actions, setActions] = useState<string[]>([]);
  const [clients, setClients] = useState<string[]>([]);
  const [entries, setEntries] = useState<AuditEntry[]>([]);
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const d = await fetchAudit({
        q: q.trim() || undefined,
        backend: backend || undefined,
        action: action || undefined,
        result: result || undefined,
        client: client || undefined,
      });
      setEntries(d.entries || []);
      // The action filter offers the actions seen in this page of
      // results, plus whatever is typed.
      setActions((prev) => {
        const seen = new Set([...prev, ...(d.entries || []).map((e) => e.action)]);
        return [...seen].sort();
      });
      // Same for the client filter: the client labels seen in this
      // page of results, plus whatever was typed before.
      setClients((prev) => {
        const seen = new Set([
          ...prev,
          ...(d.entries || []).map((e) => e.client).filter((c): c is string => !!c),
        ]);
        return [...seen].sort();
      });
      onLoaded();
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [q, backend, action, result, client, onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  useEffect(() => {
    fetchBackends()
      .then((d) => setBackends((d.backends || []).map((b) => b.name)))
      .catch(() => setBackends([]));
  }, []);

  return (
    <div className="flex flex-col gap-4">
      {onBackToSettings && (
        <div>
          <Button variant="outline" size="sm" onClick={onBackToSettings}>
            <ArrowLeft className="size-4" />
            返回设置
          </Button>
        </div>
      )}
      <Card>
        <CardHeader>
          <CardTitle>审计日志</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="flex flex-wrap gap-2">
            <div className="relative min-w-52 flex-1">
              <Search className="absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input
                value={q}
                onChange={(e) => setQ(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") void load();
                }}
                placeholder="搜索操作、文件名、详情…"
                className="pl-8"
              />
            </div>
            <Select value={backend || "all"} onValueChange={(v) => setBackend(v === "all" ? "" : v)}>
              <SelectTrigger className="w-40">
                <SelectValue placeholder="全部后端" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部后端</SelectItem>
                {backends.map((b) => (
                  <SelectItem key={b} value={b}>
                    {b}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Select value={action || "all"} onValueChange={(v) => setAction(v === "all" ? "" : v)}>
              <SelectTrigger className="w-40">
                <SelectValue placeholder="全部操作" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部操作</SelectItem>
                {actions.map((a) => (
                  <SelectItem key={a} value={a}>
                    {a}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Select value={result || "all"} onValueChange={(v) => setResult(v === "all" ? "" : v)}>
              <SelectTrigger className="w-32">
                <SelectValue placeholder="全部结果" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部结果</SelectItem>
                <SelectItem value="ok">成功</SelectItem>
                <SelectItem value="fail">失败</SelectItem>
              </SelectContent>
            </Select>
            <Select value={client || "all"} onValueChange={(v) => setClient(v === "all" ? "" : v)}>
              <SelectTrigger className="w-40">
                <SelectValue placeholder="全部客户端" />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部客户端</SelectItem>
                {clients.map((c) => (
                  <SelectItem key={c} value={c}>
                    {c}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <Button onClick={() => void load()}>查询</Button>
          </div>

          {loading ? (
            <div className="flex flex-col gap-3">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          ) : entries.length === 0 ? (
            <div className="flex flex-col items-center gap-2 py-12 text-center">
              <span className="flex size-14 items-center justify-center rounded-2xl bg-primary/10">
                <ScrollText className="size-7 text-primary" />
              </span>
              <p className="font-medium tracking-tight">没有审计记录</p>
              <p className="text-sm text-muted-foreground">换个过滤条件再试。</p>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>时间</TableHead>
                  <TableHead>操作</TableHead>
                  <TableHead>文件</TableHead>
                  <TableHead>后端</TableHead>
                  <TableHead>IP</TableHead>
                  <TableHead>客户端</TableHead>
                  <TableHead>接口</TableHead>
                  <TableHead>结果</TableHead>
                  <TableHead>详情</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {entries.map((e) => (
                  <TableRow key={e.id}>
                    <TableCell className="whitespace-nowrap">{fmtTime(e.ts)}</TableCell>
                    <TableCell>
                      <code className="rounded bg-muted px-1.5 py-0.5 text-xs">{e.action}</code>
                    </TableCell>
                    <TableCell className="max-w-48 truncate">{e.name || e.file_id || "-"}</TableCell>
                    <TableCell>{e.backend || "-"}</TableCell>
                    <TableCell className="whitespace-nowrap tabular-nums">{e.client_ip || "-"}</TableCell>
                    <TableCell>{e.client || "-"}</TableCell>
                    <TableCell className="max-w-48 truncate">
                      {e.endpoint ? (
                        <code className="rounded bg-muted px-1.5 py-0.5 text-xs">{e.endpoint}</code>
                      ) : (
                        "-"
                      )}
                    </TableCell>
                    <TableCell>
                      {e.result === "ok" ? <Badge>成功</Badge> : <Badge variant="destructive">失败</Badge>}
                    </TableCell>
                    <TableCell className="max-w-64 truncate text-muted-foreground">
                      {[e.error || e.detail, e.platform, e.actor, e.user_agent]
                        .filter(Boolean)
                        .join(" · ")}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
