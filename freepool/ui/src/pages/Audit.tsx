import { ScrollText, Search } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { fetchAudit } from "@/lib/api";
import type { AuditEntry } from "@/lib/types";
import { fmtTime } from "@/lib/utils";

export function AuditPage({ refreshTick, onLoaded }: { refreshTick: number; onLoaded: () => void }) {
  const [filter, setFilter] = useState("");
  const [entries, setEntries] = useState<AuditEntry[]>([]);
  const [loading, setLoading] = useState(true);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const d = await fetchAudit(filter.trim());
      setEntries(d.entries || []);
      onLoaded();
    } catch (e) {
      toast.error(`加载失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, [filter, onLoaded]);

  useEffect(() => {
    void load();
  }, [load, refreshTick]);

  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader>
          <CardTitle>审计日志</CardTitle>
          <CardDescription>
            记录上传、删除、彻底删除、恢复、对账和文件夹操作（创建、改名、移动、删除）；同一份日志还写在服务器的审计文件里。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="flex gap-2">
            <div className="relative flex-1">
              <Search className="absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input
                value={filter}
                onChange={(e) => setFilter(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") void load();
                }}
                placeholder="按操作过滤，如 purge、delete、reconcile（留空看全部）"
                className="pl-8"
              />
            </div>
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
              <p className="text-sm text-muted-foreground">换个过滤条件，或等有操作之后再来看。</p>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>时间</TableHead>
                  <TableHead>操作</TableHead>
                  <TableHead>文件</TableHead>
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
                    <TableCell>
                      {e.result === "ok" ? <Badge>成功</Badge> : <Badge variant="destructive">失败</Badge>}
                    </TableCell>
                    <TableCell className="max-w-64 truncate text-muted-foreground">{e.error || e.detail || ""}</TableCell>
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
