import type {
  AuthConfig,
  FolderView,
  QuotaResponse,
  SearchResponse,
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

// ApiError keeps the HTTP status and the parsed response body on
// the thrown error, so callers can distinguish a 409 conflict
// (and read its conflict list) from any other failure. The
// message still carries the server's error text, as before.
export class ApiError extends Error {
  readonly status: number;
  readonly body: unknown;
  constructor(status: number, body: unknown, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.body = body;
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
  if (!r.ok) throw new ApiError(r.status, data, (data as { error?: string }).error || `HTTP ${r.status}`);
  return data as T;
}

function postJSON<T>(path: string, body: unknown, extraHeaders: Record<string, string> = {}): Promise<T> {
  return request<T>(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...extraHeaders },
    body: JSON.stringify(body),
  });
}

// v0.14.1: cookie sessions (OAuth) need the double-submit CSRF
// token on state-changing calls; Bearer callers are exempt (the
// token itself is the credential, and GET /api/csrf returns no
// token for them). The header is only attached when a token comes
// back, so a CSRF fetch failure degrades to the server's own 403
// instead of failing the call here.
async function csrfHeaders(): Promise<Record<string, string>> {
  if (token) return {};
  try {
    const c = await request<{ csrf_token?: string }>("/api/csrf");
    return c.csrf_token ? { "X-CSRF-Token": c.csrf_token } : {};
  } catch {
    return {};
  }
}

async function postJSONWithCSRF<T>(path: string, body: unknown): Promise<T> {
  return postJSON<T>(path, body, await csrfHeaders());
}

// ---- auth / boot ----

export function fetchAuthConfig(): Promise<AuthConfig> {
  return request<AuthConfig>("/api/auth-config");
}

// v0.14.2: who-am-I — the current session's username, how it
// authed, and (for OAuth) the provider identity.
export interface AuthMe {
  username: string;
  method: string;
  identity: string;
}

export function fetchAuthMe(): Promise<AuthMe> {
  return request<AuthMe>("/api/auth/me");
}

// v0.14.2: build version injected at build time ("dev" for dev
// builds).
export function fetchVersion(): Promise<{ version: string }> {
  return request<{ version: string }>("/api/version");
}

// v0.14.0: username/password login. The username the user signed
// in with is kept in localStorage (this browser only) so the
// sidebar and the 账号安全 card can show it — /api/auth/me is the
// primary source now; this is only the fallback when that call
// fails, and "" when there is no previous login on record.
export const USERNAME_KEY = "freepool_username";

export function getUsername(): string {
  try {
    return localStorage.getItem(USERNAME_KEY) || "";
  } catch {
    return "";
  }
}

export function setUsername(u: string) {
  try {
    localStorage.setItem(USERNAME_KEY, u);
  } catch {
    // Storage unavailable — the display name just falls back.
  }
}

export interface LoginResponse {
  token?: string;
  session_token?: string;
  access_token?: string;
  username?: string;
}

export async function login(username: string, password: string): Promise<string> {
  const d = await postJSON<LoginResponse>("/api/auth/login", { username, password });
  const t = d.token || d.session_token || d.access_token;
  if (!t) throw new Error("登录失败：服务器未返回 token");
  setToken(t);
  setUsername(d.username || username);
  return t;
}

export async function changePassword(currentPassword: string, newPassword: string): Promise<unknown> {
  return postJSONWithCSRF("/api/auth/change-password", {
    current_password: currentPassword,
    new_password: newPassword,
  });
}

export async function changeUsername(username: string, password: string): Promise<unknown> {
  return postJSONWithCSRF("/api/auth/change-username", { username, password });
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

// ---- overwrite conflicts (v0.14.6) ----

// FileConflict is one entry of the POST /api/files/check-conflicts
// response: a live file already occupies the target path.
export interface FileConflict {
  folder_id: string;
  name: string;
  path: string;
  existing: { id: string; name: string; size: number; created_at: number };
}

// RestoreConflict is one entry of a restore 409: the trashed file
// (id/name/path) would overwrite the live file in `existing`.
export interface RestoreConflict {
  id: string;
  name: string;
  path: string;
  existing: { id: string; name: string; size: number };
}

export interface RestoreAllResult {
  restored?: Array<{ id: string; name: string; path: string; overwrote?: string }>;
  skipped?: Array<{ id: string; name: string; path: string; reason: string }>;
  failed?: Array<{ id: string; name: string; path: string; error: string }>;
  conflicts?: RestoreConflict[];
  // Batch cap: each call restores at most 200 files. remaining
  // is how many trashed files are still left, has_more whether
  // another call is needed.
  remaining?: number;
  has_more?: boolean;
}

// checkConflicts asks the backend which of the given target paths
// already hold a live file. This is an advisory pre-check for the
// upload confirmation dialog: the backend still overwrites by
// path, so a file created between the check and the upload is
// covered by the same rule, not by a second prompt.
export function checkConflicts(files: Array<{ folder_id: string; name: string }>): Promise<{ conflicts: FileConflict[] }> {
  return postJSON("/api/files/check-conflicts", { files });
}

export function restoreFile(id: string, opts?: { overwrite?: boolean }): Promise<{ file_id: string; overwrote?: string }> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/restore`, opts?.overwrite ? { overwrite: true } : {});
}

export function purgeFile(id: string): Promise<unknown> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/purge`, {});
}

export function purgeAll(): Promise<{ purged?: unknown[]; failed?: unknown[]; remaining?: number; has_more?: boolean }> {
  return postJSON("/api/files/purge-all", {});
}

export function restoreAll(opts?: { overwrite?: boolean }): Promise<RestoreAllResult> {
  return postJSON("/api/files/restore-all", opts?.overwrite ? { overwrite: true } : {});
}

export function moveFile(id: string, folderId: string): Promise<unknown> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/move`, { folder_id: folderId });
}

// v0.10.0: rename a completed file (metadata only).
export function renameFile(id: string, name: string): Promise<{ ok: boolean; file_id: string; name: string }> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/rename`, { name });
}

// ---- global search + starring (v0.14.0) ----

// Searches all backends and folders. An empty q returns recent
// items (newest first) — the dropdown's empty state, 最近使用 and
// 已加星标 all read from this one endpoint. Pass starred to filter
// to starred / unstarred items server-side.
export function searchFiles(q: string, opts?: { backend?: string; starred?: boolean; limit?: number }): Promise<SearchResponse> {
  const p = new URLSearchParams({ q });
  if (opts?.backend) p.set("backend", opts.backend);
  if (opts?.starred !== undefined) p.set("starred", String(opts.starred));
  if (opts?.limit !== undefined) p.set("limit", String(opts.limit));
  return request<SearchResponse>(`/api/files/search?${p.toString()}`);
}

export function starFile(id: string, starred: boolean): Promise<unknown> {
  return postJSON(`/api/files/${encodeURIComponent(id)}/star`, { starred });
}

export function starFolder(id: string, starred: boolean): Promise<unknown> {
  return postJSON(`/api/folders/${encodeURIComponent(id)}/star`, { starred });
}

// One star call for files and folders: the contract endpoint is
// POST /api/files/:id/star for both. If a folder star 404s there
// (the backend may have added a folder-specific endpoint), fall
// back to POST /api/folders/:id/star once.
export async function starItem(kind: "file" | "folder", id: string, starred: boolean): Promise<void> {
  try {
    await starFile(id, starred);
  } catch (e) {
    if (kind === "folder" && (e as Error).message.includes("404")) {
      await starFolder(id, starred);
      return;
    }
    throw e;
  }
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

// v0.14.0: filters are passed as query params (q, backend,
// action, result) and honoured server-side; limit defaults to 100.
// v0.14.3: client (exact match on the derived client label).
export function fetchAudit(opts?: {
  q?: string;
  backend?: string;
  action?: string;
  result?: string;
  client?: string;
  limit?: number;
}): Promise<{ entries: import("./types").AuditEntry[]; total?: number }> {
  const p = new URLSearchParams({ limit: String(opts?.limit ?? 100) });
  if (opts?.q) p.set("q", opts.q);
  if (opts?.backend) p.set("backend", opts.backend);
  if (opts?.action) p.set("action", opts.action);
  if (opts?.result) p.set("result", opts.result);
  if (opts?.client) p.set("client", opts.client);
  return request(`/api/audit?${p.toString()}`);
}

// ---- settings ----

export function fetchSettings(): Promise<SettingsResponse> {
  return request<SettingsResponse>("/api/settings");
}

export async function saveSettings(body: unknown): Promise<SettingsResponse> {
  // Cookie sessions need a CSRF token; Bearer callers are exempt.
  return postJSON<SettingsResponse>("/api/settings", body, await csrfHeaders());
}

// ---- upload: intent -> PUT (direct to backend) -> complete ----

export interface UploadProgress {
  loaded: number;
  total: number;
  pct: number;
}

// v0.11.0: while any upload is in flight (single, relay or
// multipart), navigating away or refreshing kills it — or, for
// multipart, loses only the part in flight. Register the standard
// "leave site?" prompt while uploading so a refresh or navigation
// is a choice, not a surprise.
// v0.12.0: one guard counter for everything that must survive the
// page: in-flight uploads (trackUploadStart/End) and queued tasks
// (the queue adds one per enqueued task and removes it when the
// task settles). The prompt stays up while the counter is above
// zero, so queued work is guarded too.
let guardCount = 0;
function beforeUnloadHandler(e: BeforeUnloadEvent) {
  e.preventDefault();
}
function guardAdd() {
  if (guardCount === 0) window.addEventListener("beforeunload", beforeUnloadHandler);
  guardCount++;
}
function guardRemove() {
  guardCount = Math.max(0, guardCount - 1);
  if (guardCount === 0) window.removeEventListener("beforeunload", beforeUnloadHandler);
}
function trackUploadStart() {
  guardAdd();
}
function trackUploadEnd() {
  guardRemove();
}

export function uploadFile(
  file: File,
  folderId: string,
  onProgress: (p: UploadProgress) => void,
  // v0.10.0: when set, the file is placed on this backend; absent =
  // best-fit (unchanged).
  backend?: string,
  // v0.12.0: reports the server row as soon as the intent exists,
  // so the upload queue can link the task record to it.
  onStarted?: (info: { fileId: string; backend: string }) => void,
  // v0.12.0: hands the queue an abort handle so an active upload
  // can be cancelled mid-way (the task then fails with 上传已取消).
  onAbortHandle?: (abort: () => void) => void,
): Promise<{ backend: string; dedup: boolean }> {
  trackUploadStart();
  const p = new Promise<{ backend: string; dedup: boolean }>((resolve, reject) => {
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
        onStarted?.({ fileId: intent.file_id, backend: intent.backend });
        const xhr = new XMLHttpRequest();
        xhr.open("PUT", intent.upload_url!);
        xhr.setRequestHeader("Content-Type", ctype);
        onAbortHandle?.(() => xhr.abort());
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
        xhr.onabort = () => reject(new Error("上传已取消"));
        xhr.send(file);
      })
      .catch(reject);
  });
  p.then(trackUploadEnd, trackUploadEnd);
  return p;
}

// v0.10.0: relay upload for the device file view. The browser cannot
// PUT directly to a disk backend (plain-http Tailscale endpoint:
// cross-origin from the https UI, and mixed content), and some S3
// buckets have no CORS rule. The bytes go through FreePool instead;
// the global Files upload stays direct (see uploadFile above).
export function uploadFileViaRelay(
  file: File,
  backend: string,
  folderId: string,
  onProgress: (p: UploadProgress) => void,
  // v0.12.0: hands the queue an abort handle (see uploadFile).
  onAbortHandle?: (abort: () => void) => void,
): Promise<{ file_id: string; backend: string; name: string; size: number }> {
  trackUploadStart();
  const p = new Promise<{ file_id: string; backend: string; name: string; size: number }>((resolve, reject) => {
    const ctype = file.type || "application/octet-stream";
    const q = new URLSearchParams({ backend, name: file.name, folder_id: folderId });
    const xhr = new XMLHttpRequest();
    xhr.open("POST", `/api/upload-relay?${q.toString()}`);
    xhr.setRequestHeader("Content-Type", ctype);
    if (token) xhr.setRequestHeader("Authorization", `Bearer ${token}`);
    onAbortHandle?.(() => xhr.abort());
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
    xhr.onabort = () => reject(new Error("上传已取消"));
    xhr.send(file);
  });
  p.then(trackUploadEnd, trackUploadEnd);
  return p;
}

// ---- resumable multipart upload (v0.11.0) ----
//
// Files over 100 MiB upload as a multipart upload relayed through
// FreePool, 32 MiB per part, sequentially: a page refresh or a
// navigation only loses the part in flight. Progress is persisted
// to localStorage after every completed part, so the upload resumes
// from the next missing part — the completed parts are never
// re-uploaded. The server row lives 2 hours; after it expires the
// saved progress is dropped and the upload starts over. The runner
// lives at module scope, not in a page component: leaving the Files
// page mid-upload does not stop it; only a real refresh or tab
// close does, and then the saved progress resumes it.

export const MULTIPART_THRESHOLD_BYTES = 100 * 1024 * 1024;
export const MULTIPART_PART_SIZE = 32 * 1024 * 1024;

export interface MultipartPart {
  part_number: number;
  etag: string;
}

export interface MultipartState {
  file_id: string;
  upload_id: string;
  name: string;
  size: number;
  folder_id: string;
  backend: string;
  part_size: number;
  done: MultipartPart[];
  updated_at: number;
}

export interface PendingUpload {
  id: string;
  name: string;
  size: number;
  backend: string;
  status: "initiated" | "multipart";
  folder_id: string;
  created_at: number;
  expires_at: number;
}

const MULTIPART_STORE_KEY = "freepool-multipart-uploads";

export function loadMultipartStates(): MultipartState[] {
  try {
    const raw = localStorage.getItem(MULTIPART_STORE_KEY);
    if (!raw) return [];
    const data = JSON.parse(raw) as Record<string, MultipartState>;
    return Object.values(data).filter(
      (s) => s && typeof s.file_id === "string" && typeof s.upload_id === "string" && Array.isArray(s.done),
    );
  } catch {
    return [];
  }
}

function saveMultipartStates(states: MultipartState[]) {
  try {
    const data: Record<string, MultipartState> = {};
    for (const s of states) data[s.file_id] = s;
    localStorage.setItem(MULTIPART_STORE_KEY, JSON.stringify(data));
  } catch {
    // Storage unavailable — the upload still runs, it just cannot
    // resume after a refresh.
  }
}

export function saveMultipartState(state: MultipartState) {
  const states = loadMultipartStates().filter((s) => s.file_id !== state.file_id);
  states.push({ ...state, updated_at: Math.floor(Date.now() / 1000) });
  saveMultipartStates(states);
}

export function removeMultipartState(fileId: string) {
  saveMultipartStates(loadMultipartStates().filter((s) => s.file_id !== fileId));
}

export function fetchPendingUploads(): Promise<{ uploads: PendingUpload[] }> {
  return request("/api/uploads/pending");
}

export function discardUpload(fileId: string): Promise<{ ok: boolean }> {
  return postJSON("/api/uploads/discard", { file_id: fileId });
}

export function abortMultipart(fileId: string, uploadId?: string): Promise<{ ok: boolean }> {
  return postJSON("/api/multipart/abort", { file_id: fileId, ...(uploadId ? { upload_id: uploadId } : {}) });
}

function uploadMultipartPart(
  fileId: string,
  uploadId: string,
  partNumber: number,
  blob: Blob,
  onPartProgress: (loaded: number) => void,
  // v0.12.0: hands the queue an abort handle (see uploadFile).
  onAbortHandle?: (abort: () => void) => void,
): Promise<string> {
  return new Promise((resolve, reject) => {
    const q = new URLSearchParams({
      file_id: fileId,
      part_number: String(partNumber),
      upload_id: uploadId,
    });
    const xhr = new XMLHttpRequest();
    xhr.open("POST", `/api/multipart/part?${q.toString()}`);
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    if (token) xhr.setRequestHeader("Authorization", `Bearer ${token}`);
    onAbortHandle?.(() => xhr.abort());
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable) onPartProgress(e.loaded);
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
        const d = JSON.parse(xhr.responseText) as { etag?: unknown };
        if (typeof d.etag !== "string" || !d.etag) throw new Error("no etag");
        resolve(d.etag);
      } catch {
        reject(new Error("上传失败：服务器返回异常"));
      }
    };
    xhr.onerror = () => reject(new Error("上传失败：网络错误"));
    xhr.onabort = () => reject(new Error("上传已取消"));
    xhr.send(blob);
  });
}

// runMultipartUpload uploads one file in 32 MiB parts through the
// relay. With resume, it continues from the next missing part; the
// caller must have re-selected the same file (name + size must
// match the saved progress). Progress is persisted after every
// part, so a refresh resumes instead of restarting. On success the
// saved progress is removed; on failure it stays, for Resume.
export async function runMultipartUpload(
  file: File,
  opts: {
    folderId: string;
    backend?: string;
    resume?: MultipartState;
    onProgress: (p: UploadProgress) => void;
    // v0.12.0: reports the server row as soon as it exists (fresh
    // start) or immediately for a resume, so the upload queue can
    // link the task record to it.
    onStarted?: (info: { fileId: string; uploadId: string; backend: string }) => void;
    // v0.12.0: hands the queue an abort handle, and a cancellation
    // check between parts, so an active upload can be cancelled
    // mid-way (the task then fails with 上传已取消).
    onAbortHandle?: (abort: () => void) => void;
    shouldCancel?: () => boolean;
  },
): Promise<{ file_id: string; backend: string }> {
  trackUploadStart();
  try {
    const ctype = file.type || "application/octet-stream";
    let state: MultipartState;
    if (opts.resume) {
      if (opts.resume.name !== file.name || opts.resume.size !== file.size) {
        throw new Error("请选择与未完成的上传相同的文件（名称和大小一致）。");
      }
      state = { ...opts.resume, done: [...opts.resume.done] };
      opts.onStarted?.({ fileId: state.file_id, uploadId: state.upload_id, backend: state.backend });
    } else {
      const totalParts = Math.ceil(file.size / MULTIPART_PART_SIZE);
      const started = await request<{ file_id: string; upload_id: string; backend?: string }>("/api/multipart/start", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name: file.name,
          folder_id: opts.folderId,
          size: file.size,
          parts: totalParts,
          content_type: ctype,
          ...(opts.backend ? { backend: opts.backend } : {}),
        }),
      });
      state = {
        file_id: started.file_id,
        upload_id: started.upload_id,
        name: file.name,
        size: file.size,
        folder_id: opts.folderId,
        backend: started.backend || opts.backend || "",
        part_size: MULTIPART_PART_SIZE,
        done: [],
        updated_at: Math.floor(Date.now() / 1000),
      };
      saveMultipartState(state);
      opts.onStarted?.({ fileId: state.file_id, uploadId: state.upload_id, backend: state.backend });
    }
    const totalParts = Math.ceil(file.size / state.part_size);
    const doneSet = new Set(state.done.map((d) => d.part_number));
    const report = (loadedBytes: number) => {
      const pct = Math.min(100, Math.round((loadedBytes / file.size) * 100));
      opts.onProgress({ loaded: loadedBytes, total: file.size, pct });
    };
    let uploadedBytes = state.done.reduce((n, d) => {
      const start = (d.part_number - 1) * state.part_size;
      return n + Math.min(state.part_size, file.size - start);
    }, 0);
    report(uploadedBytes);
    for (let n = 1; n <= totalParts; n++) {
      if (doneSet.has(n)) continue;
      if (opts.shouldCancel?.()) throw new Error("上传已取消");
      const start = (n - 1) * state.part_size;
      const end = Math.min(file.size, start + state.part_size);
      const base = uploadedBytes;
      const etag = await uploadMultipartPart(
        state.file_id,
        state.upload_id,
        n,
        file.slice(start, end),
        (loaded) => report(base + loaded),
        opts.onAbortHandle,
      );
      state.done = [...state.done, { part_number: n, etag }].sort((a, b) => a.part_number - b.part_number);
      uploadedBytes = base + (end - start);
      saveMultipartState(state);
      report(uploadedBytes);
    }
    if (opts.shouldCancel?.()) throw new Error("上传已取消");
    await postJSON("/api/multipart/complete", {
      file_id: state.file_id,
      upload_id: state.upload_id,
      parts: state.done,
    });
    removeMultipartState(state.file_id);
    return { file_id: state.file_id, backend: state.backend };
  } finally {
    trackUploadEnd();
  }
}

// ---- concurrent upload queue + task records (v0.12.0) ----
//
// One shared queue for the Files view and the device-view upload,
// at module scope so SPA navigation doesn't kill it (same pattern
// as the v0.11.0 multipart runner). Up to UPLOAD_CONCURRENCY tasks
// run at once; the rest wait as 等待中 and start in order as slots
// free. Parts stay sequential within one file.
//
// Every task is a record in localStorage (this browser only): active
// and queued tasks, plus history of completed and failed tasks.
// The File objects themselves live only in memory — a refresh drops
// them, so queued single-PUT tasks cannot resume (their record is
// marked failed on load) and multipart tasks resume by re-selecting
// the same file (name + size must match, as in v0.11.0).

export const UPLOAD_CONCURRENCY = 3;
export const MAX_UPLOAD_TASKS = 50;

export type UploadTaskStatus = "queued" | "uploading" | "completed" | "failed" | "discarded";
export type UploadTaskKind = "single" | "multipart" | "relay";

export interface UploadTaskRecord {
  id: string;
  fileId?: string;
  uploadId?: string;
  name: string;
  size: number;
  backend: string;
  backendPin?: string;
  folderId: string;
  kind: UploadTaskKind;
  status: UploadTaskStatus;
  pct: number;
  loaded: number;
  error?: string;
  startedAt: number;
  finishedAt?: number;
  dedup?: boolean;
}

export interface UploadTaskSnapshot {
  tasks: UploadTaskRecord[];
  activeIds: string[];
  queuedIds: string[];
}

const TASKS_STORE_KEY = "freepool-upload-tasks";

function newTaskId(): string {
  return Math.random().toString(36).slice(2, 10) + Date.now().toString(36);
}

function isValidTaskRecord(t: unknown): t is UploadTaskRecord {
  if (!t || typeof t !== "object") return false;
  const r = t as Partial<UploadTaskRecord>;
  return (
    typeof r.id === "string" &&
    typeof r.name === "string" &&
    typeof r.size === "number" &&
    typeof r.startedAt === "number" &&
    (r.status === "queued" ||
      r.status === "uploading" ||
      r.status === "completed" ||
      r.status === "failed" ||
      r.status === "discarded")
  );
}

function pruneTaskRecords(list: UploadTaskRecord[]): UploadTaskRecord[] {
  const sorted = [...list].sort((a, b) => b.startedAt - a.startedAt);
  let keptFinished = 0;
  return sorted.filter((t) => {
    if (t.status === "queued" || t.status === "uploading") return true;
    if (keptFinished < MAX_UPLOAD_TASKS) {
      keptFinished++;
      return true;
    }
    return false;
  });
}

// Records left queued/uploading by a previous page lifetime: the
// File objects are gone. A multipart task with saved progress can
// still resume (it waits for the user to re-select the file); any
// other interrupted task is marked failed — its retry re-selects
// the file and starts over.
function loadTaskRecords(): UploadTaskRecord[] {
  try {
    const raw = localStorage.getItem(TASKS_STORE_KEY);
    if (!raw) return [];
    const now = Math.floor(Date.now() / 1000);
    const states = loadMultipartStates();
    const arr = (JSON.parse(raw) as unknown[]).filter(isValidTaskRecord);
    const reconciled = arr.map((t) => {
      if (t.status !== "queued" && t.status !== "uploading") return t;
      if (t.kind === "multipart" && t.fileId && states.some((s) => s.file_id === t.fileId)) {
        return { ...t, status: "queued" as const };
      }
      return { ...t, status: "failed" as const, error: "页面刷新，上传中断", finishedAt: now };
    });
    return pruneTaskRecords(reconciled);
  } catch {
    return [];
  }
}

let tasks: UploadTaskRecord[] = loadTaskRecords();

function persistTasks() {
  try {
    tasks = pruneTaskRecords(tasks);
    localStorage.setItem(TASKS_STORE_KEY, JSON.stringify(tasks));
  } catch {
    // Storage unavailable — the queue still runs, records just
    // don't survive a refresh.
  }
}

type UploadTaskListener = (snap: UploadTaskSnapshot) => void;
const taskListeners = new Set<UploadTaskListener>();

let lastEmitAt = 0;
let emitTimer: ReturnType<typeof setTimeout> | null = null;
let lastPersistAt = 0;

function snapshotTasks(): UploadTaskSnapshot {
  return {
    tasks: tasks.map((t) => ({ ...t })),
    activeIds: [...activeTaskIds],
    queuedIds: waitQueue.map((e) => e.taskId),
  };
}

function emitNow() {
  lastEmitAt = Date.now();
  const snap = snapshotTasks();
  taskListeners.forEach((fn) => fn(snap));
}

function scheduleEmit() {
  const now = Date.now();
  if (now - lastEmitAt >= 200) {
    emitNow();
    return;
  }
  if (emitTimer) return;
  emitTimer = setTimeout(() => {
    emitTimer = null;
    emitNow();
  }, 200);
}

function schedulePersist() {
  const now = Date.now();
  if (now - lastPersistAt >= 1000) {
    lastPersistAt = now;
    persistTasks();
    return;
  }
  // Persisting is also flushed by the next status change (which
  // calls persistTasks directly), so progress is never lost for
  // long even if the tab closes mid-upload.
}

export function getUploadTasks(): UploadTaskSnapshot {
  return snapshotTasks();
}

export function subscribeUploadTasks(fn: UploadTaskListener): () => void {
  taskListeners.add(fn);
  return () => {
    taskListeners.delete(fn);
  };
}

interface QueuedEntry {
  taskId: string;
  file: File;
  folderId: string;
  backendPin?: string;
  resume?: MultipartState;
}

const waitQueue: QueuedEntry[] = [];
const activeTaskIds = new Set<string>();
let activeUploads = 0;

// v0.12.0: cancellation. Each active upload registers its current
// XHR abort handle here; cancelUploadTask fires it (and marks the
// task cancelled, so a multipart runner stops between parts too).
// The runner rejects with 上传已取消 and the task becomes failed
// with a retry action — it is NOT discarded.
const cancelledTaskIds = new Set<string>();
const abortFns = new Map<string, () => void>();

export function cancelUploadTask(taskId: string): boolean {
  if (!activeTaskIds.has(taskId)) return false;
  cancelledTaskIds.add(taskId);
  abortFns.get(taskId)?.();
  return true;
}

function updateTask(taskId: string, patch: Partial<UploadTaskRecord>, opts?: { persist?: boolean; emit?: boolean }) {
  const t = tasks.find((x) => x.id === taskId);
  if (!t) return;
  Object.assign(t, patch);
  if (opts?.persist) {
    lastPersistAt = Date.now();
    persistTasks();
  } else {
    schedulePersist();
  }
  if (opts?.emit) emitNow();
  else scheduleEmit();
}

function pump() {
  while (activeUploads < UPLOAD_CONCURRENCY && waitQueue.length > 0) {
    const entry = waitQueue.shift()!;
    activeUploads++;
    activeTaskIds.add(entry.taskId);
    void runQueuedUpload(entry).finally(() => {
      activeUploads--;
      activeTaskIds.delete(entry.taskId);
      // The runner's status update already emitted while this task
      // was still listed as active; emit again now that it is out
      // of activeTaskIds, or the row would briefly (and, if this
      // was the last emit, permanently) show the wrong actions —
      // e.g. a failed task with 取消 instead of 移除.
      emitNow();
      pump();
    });
  }
}

async function runQueuedUpload(entry: QueuedEntry): Promise<void> {
  const task = tasks.find((t) => t.id === entry.taskId);
  if (!task) return;
  const kind: UploadTaskKind =
    entry.file.size > MULTIPART_THRESHOLD_BYTES ? "multipart" : entry.backendPin ? "relay" : "single";
  const resumeBytes = entry.resume
    ? entry.resume.done.reduce((n, d) => {
        const start = (d.part_number - 1) * entry.resume!.part_size;
        return n + Math.min(entry.resume!.part_size, entry.file.size - start);
      }, 0)
    : 0;
  updateTask(
    entry.taskId,
    {
      status: "uploading",
      pct: entry.file.size > 0 ? Math.round((resumeBytes / entry.file.size) * 100) : 0,
      loaded: resumeBytes,
    },
    { persist: true, emit: true },
  );
  const onProgress = (p: UploadProgress) => {
    updateTask(entry.taskId, { pct: p.pct, loaded: p.loaded });
  };
  const onStarted = (info: { fileId: string; backend: string; uploadId?: string }) => {
    updateTask(
      entry.taskId,
      { fileId: info.fileId, backend: info.backend, ...(info.uploadId ? { uploadId: info.uploadId } : {}) },
      { persist: true, emit: true },
    );
  };
  const onAbortHandle = (abort: () => void) => {
    abortFns.set(entry.taskId, abort);
  };
  const shouldCancel = () => cancelledTaskIds.has(entry.taskId);
  try {
    if (kind === "multipart") {
      const r = await runMultipartUpload(entry.file, {
        folderId: entry.folderId,
        backend: entry.backendPin,
        resume: entry.resume,
        onProgress,
        onStarted: (info) => onStarted({ fileId: info.fileId, uploadId: info.uploadId, backend: info.backend }),
        onAbortHandle,
        shouldCancel,
      });
      updateTask(
        entry.taskId,
        { status: "completed", pct: 100, loaded: entry.file.size, finishedAt: Math.floor(Date.now() / 1000), backend: r.backend },
        { persist: true, emit: true },
      );
    } else if (kind === "relay") {
      const r = await uploadFileViaRelay(entry.file, entry.backendPin!, entry.folderId, onProgress, onAbortHandle);
      updateTask(
        entry.taskId,
        { status: "completed", pct: 100, loaded: entry.file.size, finishedAt: Math.floor(Date.now() / 1000), backend: r.backend },
        { persist: true, emit: true },
      );
    } else {
      const r = await uploadFile(
        entry.file,
        entry.folderId,
        onProgress,
        entry.backendPin,
        (info) => onStarted({ fileId: info.fileId, backend: info.backend }),
        onAbortHandle,
      );
      updateTask(
        entry.taskId,
        {
          status: "completed",
          pct: 100,
          loaded: entry.file.size,
          finishedAt: Math.floor(Date.now() / 1000),
          backend: r.backend,
          ...(r.dedup ? { dedup: true } : {}),
        },
        { persist: true, emit: true },
      );
    }
  } catch (e) {
    updateTask(
      entry.taskId,
      { status: "failed", error: (e as Error).message, finishedAt: Math.floor(Date.now() / 1000) },
      { persist: true, emit: true },
    );
  } finally {
    cancelledTaskIds.delete(entry.taskId);
    abortFns.delete(entry.taskId);
    guardRemove();
  }
}

// Enqueue files for upload. Invalid files are the caller's job to
// filter (size cap, empty file) — this only takes files that may
// upload. A reused task id (retry/resume) resets that record
// instead of adding a second row for the same file.
export function enqueueUploads(
  files: File[],
  opts: { folderId: string; backendPin?: string; reuseTaskId?: string; resume?: MultipartState },
): UploadTaskRecord[] {
  const created: UploadTaskRecord[] = [];
  for (const file of files) {
    const now = Math.floor(Date.now() / 1000);
    let record: UploadTaskRecord | undefined;
    if (opts.reuseTaskId) {
      record = tasks.find((t) => t.id === opts.reuseTaskId);
      if (record && (activeTaskIds.has(record.id) || waitQueue.some((e) => e.taskId === record!.id))) {
        created.push(record);
        continue;
      }
    }
    if (record) {
      const doneBytes = opts.resume
        ? opts.resume.done.reduce((n, d) => {
            const start = (d.part_number - 1) * opts.resume!.part_size;
            return n + Math.min(opts.resume!.part_size, file.size - start);
          }, 0)
        : 0;
      Object.assign(record, {
        name: file.name,
        size: file.size,
        backend: opts.backendPin || record.backend,
        backendPin: opts.backendPin,
        folderId: opts.folderId,
        kind: file.size > MULTIPART_THRESHOLD_BYTES ? "multipart" : opts.backendPin ? "relay" : "single",
        status: "queued" as const,
        pct: file.size > 0 ? Math.round((doneBytes / file.size) * 100) : 0,
        loaded: doneBytes,
        error: undefined,
        finishedAt: undefined,
        dedup: undefined,
        startedAt: now,
        ...(opts.resume ? { fileId: opts.resume.file_id, uploadId: opts.resume.upload_id } : { fileId: undefined, uploadId: undefined }),
      });
    } else {
      record = {
        id: newTaskId(),
        name: file.name,
        size: file.size,
        backend: opts.backendPin || "",
        backendPin: opts.backendPin,
        folderId: opts.folderId,
        kind: file.size > MULTIPART_THRESHOLD_BYTES ? "multipart" : opts.backendPin ? "relay" : "single",
        status: "queued",
        pct: 0,
        loaded: 0,
        startedAt: now,
      };
      tasks = [record, ...tasks];
    }
    waitQueue.push({ taskId: record.id, file, folderId: opts.folderId, backendPin: opts.backendPin, resume: opts.resume });
    guardAdd();
    created.push(record);
  }
  persistTasks();
  emitNow();
  pump();
  return created;
}

// Reconcile task records against the server's unfinished rows
// (called after loadPending). A record that is not running in this
// browser, is older than the grace window, and has no live server
// row has expired (or completed elsewhere) — mark it failed so the
// user sees it and can retry, instead of it waiting forever.
export function reconcileTasksWithPending(pending: PendingUpload[]) {
  const now = Math.floor(Date.now() / 1000);
  const live = new Set(pending.map((r) => r.id));
  let changed = false;
  for (const t of tasks) {
    if (t.status !== "queued" && t.status !== "uploading") continue;
    if (activeTaskIds.has(t.id) || waitQueue.some((e) => e.taskId === t.id)) continue;
    if (now - t.startedAt < 60) continue;
    if (t.fileId && live.has(t.fileId)) continue;
    t.status = "failed";
    t.error = "上传中断，请检查文件列表或重新上传";
    t.finishedAt = now;
    changed = true;
  }
  if (changed) {
    persistTasks();
    emitNow();
  }
}

// One row of the unified "上传任务" list: a local task record
// merged with its server pending row when one exists, or a
// server-only pending row (created elsewhere / another browser).
export interface UploadTaskRow {
  key: string;
  taskId?: string;
  fileId?: string;
  uploadId?: string;
  name: string;
  size: number;
  backend: string;
  backendPin?: string;
  folderId: string;
  kind: UploadTaskKind;
  status: "queued" | "uploading" | "completed" | "failed";
  pct: number;
  loaded: number;
  error?: string;
  startedAt: number;
  finishedAt?: number;
  expiresAt?: number;
  dedup?: boolean;
  doneParts?: number;
  totalParts?: number;
  note?: string;
  canResume: boolean;
  canRetry: boolean;
  canDiscard: boolean;
  canCancel: boolean;
  resumeState?: MultipartState;
  serverOnly: boolean;
  isActive: boolean;
}

export function buildUploadTaskRows(
  snap: UploadTaskSnapshot,
  pending: PendingUpload[],
  mpStates: MultipartState[],
): UploadTaskRow[] {
  const rows: UploadTaskRow[] = [];
  const matchedPending = new Set<string>();
  const stateById = new Map(mpStates.map((s) => [s.file_id, s]));
  for (const t of snap.tasks) {
    const row = pending.find((p) => t.fileId && p.id === t.fileId);
    if (row) matchedPending.add(row.id);
    const state = t.fileId ? stateById.get(t.fileId) : undefined;
    const totalParts = Math.ceil(t.size / (state?.part_size || MULTIPART_PART_SIZE));
    const isActive = snap.activeIds.includes(t.id);
    const isQueuedHere = snap.queuedIds.includes(t.id);
    const interrupted = (t.status === "queued" || t.status === "uploading") && !isActive && !isQueuedHere;
    const canResume =
      t.kind === "multipart" && !!state && (t.status === "failed" || (t.status === "queued" && interrupted));
    rows.push({
      key: `task-${t.id}`,
      taskId: t.id,
      fileId: t.fileId,
      uploadId: t.uploadId,
      name: t.name,
      size: t.size,
      backend: t.backend || row?.backend || "",
      backendPin: t.backendPin,
      folderId: t.folderId,
      kind: t.kind,
      status: t.status === "queued" || t.status === "uploading" ? t.status : t.status === "completed" ? "completed" : "failed",
      pct: t.status === "completed" ? 100 : t.pct,
      loaded: t.loaded,
      error: t.error,
      startedAt: t.startedAt,
      finishedAt: t.finishedAt,
      expiresAt: row?.expires_at,
      dedup: t.dedup,
      doneParts: t.kind === "multipart" ? (t.status === "completed" ? totalParts : (state?.done.length ?? 0)) : undefined,
      totalParts: t.kind === "multipart" ? totalParts : undefined,
      canResume,
      canRetry: t.status === "failed" && !canResume,
      canDiscard: !isActive,
      canCancel: isActive,
      resumeState: state,
      serverOnly: false,
      isActive,
    });
  }
  for (const p of pending) {
    if (matchedPending.has(p.id)) continue;
    const state = stateById.get(p.id);
    const totalParts = Math.ceil(p.size / (state?.part_size || MULTIPART_PART_SIZE));
    rows.push({
      key: `pending-${p.id}`,
      fileId: p.id,
      uploadId: state?.upload_id,
      name: p.name,
      size: p.size,
      backend: p.backend,
      folderId: p.folder_id,
      kind: p.status === "multipart" ? "multipart" : "single",
      status: "queued",
      pct: 0,
      loaded: 0,
      startedAt: p.created_at,
      expiresAt: p.expires_at,
      doneParts: p.status === "multipart" ? (state?.done.length ?? 0) : undefined,
      totalParts: p.status === "multipart" ? totalParts : undefined,
      note:
        p.status === "multipart" && !state ? "此浏览器没有该上传的进度，只能放弃" : undefined,
      canResume: p.status === "multipart" && !!state,
      canRetry: false,
      canDiscard: true,
      canCancel: false,
      resumeState: state,
      serverOnly: true,
      isActive: false,
    });
  }
  const rank = (r: UploadTaskRow) =>
    r.status === "uploading" ? 0 : r.status === "queued" ? 1 : r.status === "failed" ? 2 : 3;
  rows.sort((a, b) => {
    const ra = rank(a);
    const rb = rank(b);
    if (ra !== rb) return ra - rb;
    if (ra <= 1) return a.startedAt - b.startedAt;
    return b.startedAt - a.startedAt;
  });
  return rows;
}

// Discard a task: remove it from the list and, when it still has a
// server row, abort/expire that row as v0.11.0 did (multipart rows
// are aborted, single-PUT intents are discarded). Actively
// uploading tasks cannot be discarded — their bytes are in flight.
export async function discardUploadTaskRow(row: UploadTaskRow): Promise<void> {
  if (row.isActive) throw new Error("正在上传中，无法放弃");
  const qi = waitQueue.findIndex((e) => e.taskId === row.taskId);
  if (qi >= 0) {
    waitQueue.splice(qi, 1);
    guardRemove();
  }
  if (row.fileId) {
    try {
      if (row.kind === "multipart") await abortMultipart(row.fileId, row.uploadId);
      else await discardUpload(row.fileId);
    } catch {
      // Row already expired or gone — the discard still stands.
    }
    removeMultipartState(row.fileId);
  }
  if (row.taskId) tasks = tasks.filter((t) => t.id !== row.taskId);
  persistTasks();
  emitNow();
  pump();
}
