import type {
  AuthConfig,
  FolderView,
  QuotaResponse,
  SettingsResponse,
  TreeFolder,
  UploadIntent,
} from "./types";

export const TOKEN_KEY = "freepool_token";
export const MAX_UPLOAD_BYTES = 5 * 1024 * 1024 * 1024;

let token = localStorage.getItem(TOKEN_KEY) || "";

export function getToken(): string {
  return token;
}

export function setToken(t: string) {
  token = t;
  if (t) localStorage.setItem(TOKEN_KEY, t);
  else localStorage.removeItem(TOKEN_KEY);
}

export function clearToken() {
  setToken("");
}

export class UnauthorizedError extends Error {
  constructor() {
    super("unauthorized");
    this.name = "UnauthorizedError";
  }
}

async function request<T>(path: string, opts: RequestInit = {}): Promise<T> {
  const headers: Record<string, string> = {
    ...(opts.headers as Record<string, string> | undefined),
  };
  if (token) headers["Authorization"] = `Bearer ${token}`;
  const r = await fetch(path, { ...opts, headers });
  // 401: silent — the boot probe with a stale stored token is
  // expected; the login screen must not show a stale error.
  if (r.status === 401) throw new UnauthorizedError();
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error((data as { error?: string }).error || `HTTP ${r.status}`);
  return data as T;
}

function postJSON<T>(path: string, body: unknown, extraHeaders: Record<string, string> = {}): Promise<T> {
  return request<T>(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...extraHeaders },
    body: JSON.stringify(body),
  });
}

// ---- auth / boot ----

export function fetchAuthConfig(): Promise<AuthConfig> {
  return request<AuthConfig>("/api/auth-config");
}

export function fetchQuota(): Promise<QuotaResponse> {
  return request<QuotaResponse>("/api/quota");
}

export function logout(): Promise<{ ok: boolean }> {
  return request<{ ok: boolean }>("/api/logout", { method: "POST" });
}

// ---- quota / nodes ----

export function fetchNodes(): Promise<{ nodes: import("./types").DiskNode[] }> {
  return request("/api/nodes");
}

// ---- files / folders ----

export function fetchFolder(folderId: string, trash = false): Promise<FolderView> {
  const q = new URLSearchParams({ folder_id: folderId });
  if (trash) q.set("trash", "1");
  return request<FolderView>(`/api/files?${q.toString()}`);
}

export function fetchFolderTree(): Promise<{ folders: TreeFolder[] }> {
  return request("/api/folders?tree=1");
}

export function createFolder(parentId: string, name: string): Promise<unknown> {
  return postJSON("/api/folders", { parent_id: parentId, name });
}

export function renameFolder(id: string, name: string): Promise<unknown> {
  return postJSON(`/api/folders/${encodeURIComponent(id)}/rename`, { name });
}

export function moveFolder(id: string, parentId: string): Promise<unknown> {
  return postJSON(`/api/folders/${encodeURIComponent(id)}/move`, { parent_id: parentId });
}

export function deleteFolder(id: string): Promise<{ files_trashed?: number }> {
  return request(`/api/folders/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export function downloadUrl(id: string): Promise<{ url: string }> {
  return request<{ url: string }>(`/api/download-url?id=${encodeURIComponent(id)}`);
}

export function softDeleteFile(id: string): Promise<unknown> {
  return request(`/api/files/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export function restoreFile(id: string): Promise<unknown> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/restore`, {});
}

export function purgeFile(id: string): Promise<unknown> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/purge`, {});
}

export function purgeAll(): Promise<{ purged?: unknown[]; failed?: unknown[] }> {
  return postJSON("/api/files/purge-all", {});
}

export function moveFile(id: string, folderId: string): Promise<unknown> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/move`, { folder_id: folderId });
}

// v0.10.0: rename a completed file (metadata only).
export function renameFile(id: string, name: string): Promise<{ ok: boolean; file_id: string; name: string }> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/rename`, { name });
}

// ---- backends / devices (v0.8.0) ----

export function fetchBackends(): Promise<{ backends: import("./types").BackendInfo[] }> {
  return request("/api/backends");
}

export function createBackend(body: import("./types").CreateBackendBody): Promise<import("./types").CreateBackendResponse> {
  return postJSON("/api/backends", body);
}

export function fetchDockerCommand(name: string): Promise<{ docker_command: string }> {
  return request(`/api/backends/${encodeURIComponent(name)}/docker-command`);
}

export function checkBackend(name: string): Promise<import("./types").BackendCheckResult> {
  return postJSON(`/api/backends/${encodeURIComponent(name)}/check`, {});
}

// v0.10.0: S3 connectivity pre-check for a backend that is not saved
// yet. Returns reachable + used space + an optional capacity preset.
export function testBackend(
  body: import("./types").BackendTestBody,
): Promise<import("./types").BackendTestResult> {
  return postJSON("/api/backends/test", body);
}

// v0.10.0: live files of one backend (flat list, virtual paths).
export function fetchBackendFiles(
  name: string,
): Promise<import("./types").BackendFilesResponse> {
  return request(`/api/backends/${encodeURIComponent(name)}/files`);
}

export function deleteBackend(
  name: string,
  body?: { force?: boolean; migrate?: { mode: "auto" | "fixed"; destination?: string } },
): Promise<import("./types").DeleteBackendResponse> {
  // Plain delete sends no body; force / migrate send a JSON body.
  if (!body) return request(`/api/backends/${encodeURIComponent(name)}`, { method: "DELETE" });
  return request(`/api/backends/${encodeURIComponent(name)}`, {
    method: "DELETE",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

export function migrateBackend(
  name: string,
  mode: "auto" | "fixed",
  destination?: string,
): Promise<{ job_id: string; state: string }> {
  return postJSON(`/api/backends/${encodeURIComponent(name)}/migrate`, {
    mode,
    ...(destination ? { destination } : {}),
  });
}

// ---- migrations ----

export function fetchMigrations(): Promise<import("./types").MigrationListResponse> {
  return request("/api/migrations");
}

export function fetchMigration(id: string): Promise<{ job: import("./types").MigrationJob }> {
  return request(`/api/migrations/${encodeURIComponent(id)}`);
}

export function cancelMigration(id: string): Promise<{ job_id: string; state: string }> {
  return postJSON(`/api/migrations/${encodeURIComponent(id)}/cancel`, {});
}

// ---- audit ----

export function fetchAudit(action: string): Promise<{ entries: import("./types").AuditEntry[] }> {
  const q = new URLSearchParams({ limit: "100" });
  if (action) q.set("action", action);
  return request(`/api/audit?${q.toString()}`);
}

// ---- settings ----

export function fetchSettings(): Promise<SettingsResponse> {
  return request<SettingsResponse>("/api/settings");
}

export async function saveSettings(body: unknown): Promise<SettingsResponse> {
  // Cookie sessions need a CSRF token; Bearer callers are exempt.
  const headers: Record<string, string> = {};
  if (!token) {
    const c = await request<{ csrf_token?: string }>("/api/csrf");
    if (c.csrf_token) headers["X-CSRF-Token"] = c.csrf_token;
  }
  return postJSON<SettingsResponse>("/api/settings", body, headers);
}

// ---- upload: intent -> PUT (direct to backend) -> complete ----

export interface UploadProgress {
  loaded: number;
  total: number;
  pct: number;
}

export function uploadFile(
  file: File,
  folderId: string,
  onProgress: (p: UploadProgress) => void,
  // v0.10.0: when set, the file is placed on this backend; absent =
  // best-fit (unchanged).
  backend?: string,
): Promise<{ backend: string; dedup: boolean }> {
  return new Promise((resolve, reject) => {
    const ctype = file.type || "application/octet-stream";
    request<UploadIntent>("/api/upload-intent", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: file.name,
        folder_id: folderId,
        size: file.size,
        content_type: ctype,
        ...(backend ? { backend } : {}),
      }),
    })
      .then((intent) => {
        if (intent.dedup) {
          resolve({ backend: intent.backend, dedup: true });
          return;
        }
        const xhr = new XMLHttpRequest();
        xhr.open("PUT", intent.upload_url!);
        xhr.setRequestHeader("Content-Type", ctype);
        xhr.upload.onprogress = (e) => {
          if (e.lengthComputable) {
            onProgress({ loaded: e.loaded, total: e.total, pct: Math.round((e.loaded / e.total) * 100) });
          }
        };
        xhr.onload = () => {
          if (xhr.status < 200 || xhr.status >= 300) {
            reject(new Error(`上传失败：HTTP ${xhr.status}`));
            return;
          }
          request("/api/complete", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ file_id: intent.file_id }),
          })
            .then(() => resolve({ backend: intent.backend, dedup: false }))
            .catch(reject);
        };
        xhr.onerror = () => reject(new Error("上传失败：网络错误"));
        xhr.send(file);
      })
      .catch(reject);
  });
}

// v0.10.0: relay upload for the device file view. The browser cannot
// PUT directly to a disk backend (plain-http Tailscale endpoint:
// cross-origin from the https UI, and mixed content), and some S3
// buckets have no CORS rule. The bytes go through FreePool instead;
// the global Files upload stays direct (see uploadFile above).
export function uploadFileViaRelay(
  file: File,
  backend: string,
  onProgress: (p: UploadProgress) => void,
): Promise<{ file_id: string; backend: string; name: string; size: number }> {
  return new Promise((resolve, reject) => {
    const ctype = file.type || "application/octet-stream";
    const q = new URLSearchParams({ backend, name: file.name });
    const xhr = new XMLHttpRequest();
    xhr.open("POST", `/api/upload-relay?${q.toString()}`);
    xhr.setRequestHeader("Content-Type", ctype);
    if (token) xhr.setRequestHeader("Authorization", `Bearer ${token}`);
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) {
        onProgress({ loaded: e.loaded, total: e.total, pct: Math.round((e.loaded / e.total) * 100) });
      }
    };
    xhr.onload = () => {
      if (xhr.status < 200 || xhr.status >= 300) {
        let msg = `上传失败：HTTP ${xhr.status}`;
        try {
          const d = JSON.parse(xhr.responseText) as { error?: unknown };
          if (typeof d.error === "string" && d.error) msg = d.error;
        } catch {
          // keep the HTTP fallback
        }
        reject(new Error(msg));
        return;
      }
      try {
        resolve(JSON.parse(xhr.responseText) as { file_id: string; backend: string; name: string; size: number });
      } catch {
        reject(new Error("上传失败：服务器返回异常"));
      }
    };
    xhr.onerror = () => reject(new Error("上传失败：网络错误"));
    xhr.send(file);
  });
}
