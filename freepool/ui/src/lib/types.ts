// API shapes (see freepool/handlers.go, freepool/auth.go, freepool/nodes.go).
// Field names mirror the Go JSON tags exactly.

export interface QuotaBackend {
  name: string;
  bucket: string;
  capacity_bytes: number;
  effective_capacity_bytes: number;
  used_bytes: number;
  reserved_bytes: number;
  free_bytes: number;
  effective_free_bytes: number;
  write_allowed: boolean;
}

export interface QuotaResponse {
  backends: QuotaBackend[];
  write_stop_fraction: number;
}

export interface DiskNode {
  id: string;
  hostname: string;
  addr: string;
  is_up: boolean;
  version: string;
  zone: string;
  capacity_bytes: number;
  data_available_bytes: number;
  data_total_bytes: number;
  last_seen_secs_ago?: number | null;
}

export interface FileRow {
  id: string;
  name: string;
  folder_id?: string;
  size: number;
  sha256?: string;
  content_type: string;
  backend: string;
  bucket: string;
  key: string;
  status: string;
  starred?: boolean;
  created_at: number;
  // Last upload time (Unix seconds). Equals created_at until the
  // file is overwritten. Optional: rows written before the column
  // existed (or a stale cached response) omit it; callers fall
  // back to created_at.
  updated_at?: number;
  version: number;
  deleted_at?: number | null;
}

export interface FolderEntry {
  id: string;
  name: string;
  count: number;
  size: number;
  starred?: boolean;
}

export interface BreadcrumbItem {
  id: string;
  name: string;
}

export interface FolderView {
  files: FileRow[];
  folders: FolderEntry[];
  folder_id: string;
  breadcrumb: BreadcrumbItem[];
  trash: boolean;
}

export interface TreeFolder {
  id: string;
  parent_id: string;
  name: string;
  path: string;
}

// ---- global search (v0.14.0) ----
//
// GET /api/files/search?q= searches all backends and folders. An
// empty q returns recent items (newest first) — Recent, Starred
// and the search dropdown's empty state all read from this one
// endpoint. Field names mirror the contract in the v0.14.0 brief;
// folder_id is the containing folder ("" = root), path is the
// display path when the backend provides one.
export interface SearchResult {
  id: string;
  name: string;
  type: "file" | "folder";
  backend: string;
  size: number;
  folder_id: string;
  path?: string;
  starred?: boolean;
  created_at?: number;
  updated_at: number;
}

export interface SearchResponse {
  results: SearchResult[];
}

export interface AuditListResponse {
  entries: AuditEntry[];
  total?: number;
}

export interface AuditEntry {
  id: number;
  ts: number;
  action: string;
  file_id?: string;
  name?: string;
  backend?: string;
  key?: string;
  detail?: string;
  result: string;
  error?: string;
  // ---- request source (v0.14.3; see freepool/store.go) ----
  // Raw request values + labels derived from the User-Agent.
  // Entries written without an HTTP request (e.g. the background
  // migration worker) leave these empty.
  client_ip?: string;
  user_agent?: string;
  client?: string;
  platform?: string;
  endpoint?: string;
  actor?: string;
}

export interface ProviderSettings {
  enabled: boolean;
  client_id: string;
  has_secret: boolean;
  secret_last4: string;
}

export interface WebdavSettings {
  enabled: boolean;
  username: string;
  has_password: boolean;
  password_last4: string;
  backend: string;
  max_upload_bytes: number;
  lock_timeout_seconds: number;
  max_depth: number;
}

export interface SettingsResponse {
  github: ProviderSettings;
  google: ProviderSettings;
  allowlist: { github: string[]; google: string[] };
  verify_on_complete: boolean;
  write_stop_fraction: number;
  trash_retention_days: number;
  webdav: WebdavSettings;
}

export interface UploadIntent {
  file_id: string;
  backend: string;
  bucket: string;
  key: string;
  upload_url?: string;
  expires_in?: number;
  expires_at?: number;
  dedup?: boolean;
}

export interface AuthConfig {
  github_enabled: boolean;
  google_enabled: boolean;
}

// ---- backends / devices (v0.8.0; see freepool/backends.go) ----

export interface BackendInfo {
  name: string;
  kind: "disk" | "s3";
  endpoint: string;
  public_endpoint: string;
  bucket: string;
  region: string;
  capacity_bytes: number;
  effective_capacity_bytes: number;
  used_bytes: number;
  reserved_bytes: number;
  effective_free_bytes: number;
  write_allowed: boolean;
  live_files: number;
  trash_files: number;
  intents: number;
  is_up: boolean;
  version?: string;
  has_credentials: boolean;
}

export interface CreateBackendBody {
  kind: "disk" | "s3";
  name: string;
  endpoint: string;
  capacity_bytes?: number;
  bucket?: string;
  region?: string;
  access_key?: string;
  secret?: string;
  public_endpoint?: string;
}

export interface CreateBackendResponse {
  backend: BackendInfo;
  docker_command?: string;
  reachable?: boolean;
  note?: string;
}

export interface BackendCheckResult {
  reachable: boolean;
  capacity_bytes?: number;
  capacity_synced?: boolean;
  version?: string;
  hostname?: string;
  disk_total_bytes?: number;
  disk_available_bytes?: number;
  // S3 check also recomputes used space from a bucket listing.
  used_bytes?: number;
  object_count?: number;
  truncated?: boolean;
  error?: string;
}

// POST /api/backends/test (v0.10.0): S3 connectivity pre-check for a
// backend that is not saved yet.
export interface BackendTestResult {
  reachable: boolean;
  used_bytes?: number;
  object_count?: number;
  truncated?: boolean;
  capacity_preset_bytes?: number;
  capacity_preset?: "r2" | "u3" | "oracle";
  error?: string;
}

export interface BackendTestBody {
  endpoint: string;
  bucket: string;
  region: string;
  access_key: string;
  secret: string;
}

// GET /api/backends/:name/files (v0.10.0): live files of one backend,
// flat list with virtual paths, newest first.
export interface BackendFileView {
  id: string;
  name: string;
  path: string;
  size: number;
  content_type: string;
  backend: string;
  bucket: string;
  created_at: number;
  status: string;
}

export interface BackendFilesResponse {
  backend: string;
  files: BackendFileView[];
  total_files: number;
  total_bytes: number;
}

export interface DeleteBackendResponse {
  ok: boolean;
  deleted: boolean;
  backend?: string;
  discarded?: { live: number; trash: number; intents: number };
  cleanup_command?: string;
  note?: string;
  forced?: boolean;
  // migrate-then-delete (202)
  job_id?: string;
  state?: string;
  source?: string;
}

export type MigrationState =
  | "running"
  | "cancelling"
  | "done"
  | "failed"
  | "cancelled"
  | "interrupted";

export interface MigrationJob {
  id: string;
  source: string;
  mode: "auto" | "fixed";
  destination?: string;
  destinations: string[];
  delete_after: boolean;
  state: MigrationState;
  total_files: number;
  total_bytes: number;
  done_files: number;
  done_bytes: number;
  current_file?: string;
  current_bytes: number;
  current_total: number;
  errors?: string[];
  orphans?: { id: string; name: string; size: number; reason: string }[];
  unplaceable?: { backend: string; key: string }[];
  started_at: number;
  updated_at: number;
  finished_at?: number;
  note?: string;
}

export interface MigrationListResponse {
  jobs: MigrationJob[];
}
