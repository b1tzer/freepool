import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

export function fmtSize(n: number | null | undefined): string {
  if (n == null) return "-";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024;
    i++;
  }
  return v >= 100 || i === 0 ? `${v.toFixed(0)} ${u[i]}` : `${v.toFixed(1)} ${u[i]}`;
}

export function fmtTime(ts: number | null | undefined): string {
  if (!ts) return "-";
  const d = new Date(ts * 1000);
  const p = (x: number) => String(x).padStart(2, "0");
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

// Compact mobile time: "12-25 17:51" (no year).
export function fmtTimeShort(ts: number | null | undefined): string {
  if (!ts) return "-";
  const d = new Date(ts * 1000);
  const p = (x: number) => String(x).padStart(2, "0");
  return `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}

// Relative time for the Recent page only: "今天 HH:MM" for today,
// "昨天 HH:MM" for yesterday, otherwise the compact "MM-DD HH:MM".
// Day difference is computed on calendar days (local midnights),
// so a file from yesterday evening never lands in "今天".
export function fmtTimeRelative(ts: number | null | undefined): string {
  if (!ts) return "-";
  const d = new Date(ts * 1000);
  const p = (x: number) => String(x).padStart(2, "0");
  const now = new Date();
  const startOfToday = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const startOfDayTs = new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
  // Math.round (not floor): across a DST change two local midnights
  // can be 23 h or 25 h apart, still exactly one calendar day.
  const diffDays = Math.round((startOfToday - startOfDayTs) / 86400000);
  const hm = `${p(d.getHours())}:${p(d.getMinutes())}`;
  if (diffDays <= 0) return `今天 ${hm}`;
  if (diffDays === 1) return `昨天 ${hm}`;
  return fmtTimeShort(ts);
}

// GiB with one decimal, for the Storage focus line ("可用容量 X GiB").
export function fmtGiB(n: number | null | undefined): string {
  if (n == null) return "-";
  return `${(n / (1024 * 1024 * 1024)).toFixed(1)} GiB`;
}
