# FreePool

Aggregate free S3-compatible storage into one logical pool.

FreePool stores file metadata and the file → backend mapping in a
pluggable metadata store (SQLite by default; MySQL, PostgreSQL or
Redis) and picks a backend for each upload. File contents are never
kept on the FreePool server (WebDAV uploads without a length are staged
on disk until they finish), but some transfers do pass through it:

| Transfer | Path today |
|---|---|
| Web upload ≤ 100 MiB, no backend selected | direct to the backend (presigned PUT) |
| Web upload > 100 MiB, or with a backend selected | relayed through FreePool |
| Web / API download | direct from the backend (presigned GET) |
| WebDAV upload | relayed through FreePool |
| WebDAV download < 100 MiB, or any Range request | relayed through FreePool |
| WebDAV download ≥ 100 MiB without Range | direct (302 to a presigned GET) |

Relaying everything is planned, see [Planned changes](#planned-changes-not-implemented-yet).

Backends can be any S3-compatible storage (Cloudflare R2, Backblaze B2,
Altare U3, Oracle Object Storage, …) plus local disks exposed through the
bundled `pool-agent`, a minimal S3-compatible store that keeps each object
as exactly one whole file on disk.

```
Direct path:
browser / CLI ──POST /api/upload-intent──▶ FreePool
     │   ◀── presigned PUT URL (15 min) ──┘
     │   ──PUT file directly──▶ R2 / B2 / U3 / Oracle / pool-agent
     │   ──POST /api/complete──▶ FreePool HEAD-verifies size, then publishes
     │   ──GET /api/download?id=──▶ 302 to a presigned GET URL (1 h)
```

## Why this exists

Free tiers are small on their own — 10 GB here, 10 GB there — and each
comes with its own console, keys and limits. Existing aggregators either
stripe files across backends (one dead backend kills the file) or drag
in OAuth token-refresh machinery for Drive-style storage. FreePool does
the boring thing instead:

- **Whole files, one backend each. Never split.** A file lives entirely
  in one backend, so losing a backend loses only the files on it.
- **Best-fit placement.** A file goes to the backend with the *smallest*
  effective free space that can still hold it, so small pools fill first
  and large pools stay available for files only they can hold.
- **Configurable write-stop.** Writes stop at a set fraction of nominal
  capacity (50–100%, default 95%, i.e. a 5% reserve). Lower it to keep a
  margin below a free tier. Files in trash are **not** counted as used
  today although they still occupy the backend, so actual usage can
  exceed the write-stop.
- **Two-phase upload.** Intent → presigned PUT (15 min lease) →
  `/complete` HEAD-verifies the size before publishing. Expired intents
  are swept by the reconciler.
- **Soft-delete trash (7 days by default), sha256 dedup.** Uploading
  over an existing file replaces its object in place: the previous
  content does **not** go to trash and cannot be recovered.
- **WebDAV is native since v0.6.0** (same binary, same store, see
  below). SMB/NFS/FTP are left to rclone mounts.

## Layout

```
.
├── freepool/              # FreePool control plane (Go, main implementation)
│   ├── main.go            # env config, constants, routes (FREEPOOL_HOST, default 127.0.0.1)
│   ├── handlers.go        # all API endpoints
│   ├── auth.go            # OAuth login (GitHub/Google), sessions, allowlist, CSRF, settings API
│   ├── settings.go        # settings cache, validation, env seeding
│   ├── crypto.go          # master key, AES-256-GCM secret encryption, HMAC session signing
│   ├── store.go           # Store interface, usage accounting, best-fit
│   ├── folders.go         # metadata-only folders: path helpers, migration, recursive delete
│   ├── store_sql.go       # SQLite / MySQL / PostgreSQL (one impl, dialect adapter)
│   ├── store_redis.go     # Redis (KV counters, Lua transitions, recount)
│   ├── store_conformance_test.go  # same scenarios vs SQLite + Redis
│   ├── sigv4.go           # SigV4 signing / presigned URLs (hand-rolled)
│   ├── dav.go             # native WebDAV mount (v0.6.0): PROPFIND/PUT/GET/MOVE/COPY/LOCK/PROPPATCH
│   ├── dav_test.go        # WebDAV tests (httptest + fake S3 backend)
│   ├── nodes.go           # GET /api/nodes: polls pool-agents' /health
│   ├── Dockerfile         # multi-stage build (node UI stage + Go) → ghcr.io/b1tzer/freepool
│   └── ui/                # management UI (v0.7.0): Vite + React + TS + Tailwind + shadcn/ui; `npm run build` → dist, go:embed
├── pool-agent/            # minimal S3 store for one local disk (Go)
│   ├── main.go            # config, quota, /health, startup disk scan
│   ├── s3.go              # PUT/GET/HEAD/DELETE + multipart + ListObjectsV2
│   ├── Dockerfile         # multi-stage build → ghcr.io/b1tzer/pool-agent
│   └── verify.go          # SigV4 verification (mirrors freepool/sigv4.go)
├── docker-compose.yml     # one-command stack: freepool + pool-agent (+ optional db profiles)
├── docker-compose.test.yml # test override (test ports/volumes, no live data)
├── .env.example           # all settings, commented (Chinese)
├── install.sh             # one-click install: checks Docker, generates keys, starts stack
├── .github/workflows/docker.yml  # published release / manual run → multi-arch images to GHCR
├── freepool.py            # original Python prototype (reference only)
├── backends.json.example  # backend list template — secrets never go here
└── test_sigv4.py          # SigV4 test against the AWS docs example
```

## Quick start

### 1. Configure backends

Copy `backends.json.example` to `backends.json` and fill in your endpoints,
buckets, regions and capacities:

```json
{"backends": [
  {"name": "u3", "endpoint": "https://u3.altare.global",
   "bucket": "freepool", "region": "auto", "capacity_bytes": 10737418240}
]}
```

Secrets come from the environment only, one pair per backend:

```sh
export FREEPOOL_TOKEN=$(openssl rand -hex 16)   # Bearer token for the API
export FREEPOOL_U3_KEY=... FREEPOOL_U3_SECRET=...
```

### 2. Build and run FreePool

```sh
cd freepool
go test ./...                                   # tests, incl. AWS SigV4 example
go build -o freepool .
FREEPOOL_CONFIG=../backends.json FREEPOOL_DB=freepool.db ./freepool
# listens on 127.0.0.1:8080 — put nginx/Caddy in front for TLS
```

Cross-compile for ARM:

```sh
CGO_ENABLED=0 GOARCH=arm64 go build -o freepool-arm64 .
```

### 3. (Optional) Add a local disk as a backend

```sh
cd pool-agent
go build -o pool-agent .
POOL_ADDR=:3900 POOL_DIR=/srv/pool POOL_BUCKET=pool \
  POOL_ACCESS_KEY=... POOL_SECRET_KEY=... POOL_CAPACITY_BYTES=64424509440 \
  ./pool-agent
```

Then add it to `backends.json` as e.g. `{"name": "titan-disk",
"endpoint": "http://<node>:3900", "bucket": "pool", "region": "pool",
"capacity_bytes": 64424509440}` and set
`FREEPOOL_TITAN_DISK_KEY` / `FREEPOOL_TITAN_DISK_SECRET` for FreePool.

## Docker

The fastest way to run FreePool on any machine with Docker:

```sh
cp .env.example .env && ./install.sh
```

`install.sh` checks for Docker, generates a random API token and
pool-agent keys into `.env` (only if empty), copies
`backends.json.example` to `backends.json` (single local-disk backend),
pulls the published images from GHCR (or builds locally if the pull
fails), starts the stack and prints the URL and the token — **once**.
Save the token in your password manager; it also lives in `.env`.

Manual route: same two copies, then `docker compose up -d`.

### What runs

| Service | Image | What it is |
|---|---|---|
| `freepool` | `ghcr.io/b1tzer/freepool:latest` | Control plane + UI, port 8080 |
| `pool-agent` | `ghcr.io/b1tzer/pool-agent:latest` | One local disk as an S3 backend, port 3900 |

Both images are multi-arch (linux/amd64, linux/arm64), built by GitHub
Actions when a release is published (pushing a tag alone does not
build; a manual run is also possible), and run as non-root
(uid 10001). Data lives in named volumes (`freepool-data` for the SQLite
db + audit log, `pool-data` for the files) — upgrading only swaps the
images, never the volumes.

### Configuration

All settings are environment variables (see `.env.example`, commented in
Chinese) plus `backends.json`:

| Variable | Default | Meaning |
|---|---|---|
| `FREEPOOL_TOKEN` | (required) | Bearer token for the API/UI |
| `FREEPOOL_SECRET_KEY` | (auto-generated) | Master key (32 bytes) for OAuth secret encryption + session signing; auto-generated to `/data/secret.key` on first start if unset — back it up with the database |
| `FREEPOOL_GITHUB_CLIENT_ID` / `FREEPOOL_GITHUB_CLIENT_SECRET` | (empty) | GitHub OAuth App credentials; seed the settings on a fresh store, or paste them in the Settings tab |
| `FREEPOOL_GOOGLE_CLIENT_ID` / `FREEPOOL_GOOGLE_CLIENT_SECRET` | (empty) | Google OAuth client credentials; same seeding rule |
| `FREEPOOL_ALLOWED_GITHUB_USERS` / `FREEPOOL_ALLOWED_GOOGLE_EMAILS` | `b1tzer` / `wk983843@gmail.com` | Login allowlist (comma-separated); seeds the settings on a fresh store |
| `FREEPOOL_HOST_PORT` | 8080 | Host port for the UI/API |
| `POOL_HOST_PORT` | 3900 | Host port for pool-agent |
| `POOL_ACCESS_KEY` / `POOL_SECRET_KEY` | (required) | pool-agent's S3 key pair; compose reuses it as `FREEPOOL_LOCAL_DISK_KEY/SECRET` |
| `POOL_CAPACITY_BYTES` | 20 GiB | Local-disk quota (keep in sync with `capacity_bytes` in `backends.json`) |
| `POOL_MIN_FREE_BYTES` | 2 GiB | Disk-free reserve |
| `FREEPOOL_STORE` / `FREEPOOL_DSN` | sqlite | Metadata store (see below) |

Two addresses per backend in `backends.json`: `endpoint` is what the
freepool container uses (e.g. `http://pool-agent:3900`), `public_endpoint`
is what your browser/phone uses for presigned upload/download URLs
(e.g. `http://localhost:3900`). If you change `POOL_HOST_PORT`, change
`public_endpoint`'s port too. From another device on your LAN, set
`public_endpoint` to `http://<this machine's LAN IP>:3900`.

### Multi-node

Compose manages one machine. For a second disk on another server, run
`pool-agent` there (binary or its Docker image), add it to `backends.json`:

> 注意：`docker compose build` 只能编出本机架构的镜像。titan 是 arm64，
> gaia/sphinx 是 amd64——不要把一台机器上本地编的镜像拷到另一架构的
> 机器上，容器会 `exec format error` 起不来（2026-12-17 gaia 迁移时
> 踩过这个坑）。异构节点直接拉 GHCR 的多架构镜像，例如
> `ghcr.io/b1tzer/pool-agent:0.4.1`，或者在那台机器上本地构建。

```json
{"name": "node2-disk", "endpoint": "http://<node2>:3900",
 "public_endpoint": "http://<node2>:3900",
 "bucket": "pool", "region": "pool", "capacity_bytes": 21474836480}
```

and set `FREEPOOL_NODE2_DISK_KEY` / `FREEPOOL_NODE2_DISK_SECRET` for
FreePool. U3/R2/B2 backends are added the same way (see
`backends.json.example`).

### Other metadata stores

Default is SQLite (no extra service). For Redis/PostgreSQL/MySQL, set
`FREEPOOL_STORE` + `FREEPOOL_DSN` in `.env` and start the matching
profile, e.g. `docker compose --profile redis up -d`. DSN examples are in
`.env.example`. Switching stores does not migrate existing data.

### Upgrade, backup, FAQ

- Upgrade: `docker compose pull && docker compose up -d`. Data stays in
  the volumes.
- Backup: `freepool-data` (SQLite + audit log), `pool-data` (the files),
  `.env`, `backends.json`. E.g. `docker run --rm -v freepool-data:/data
  -v "$PWD/backup:/backup" alpine tar czf /backup/freepool-data.tgz -C /data .`
- Stop without deleting data: `docker compose down`. `down -v` deletes
  everything — only for a fresh start.
- Port conflict: change `FREEPOOL_HOST_PORT` / `POOL_HOST_PORT` in `.env`
  (and `public_endpoint`'s port in `backends.json` if you changed the pool
  port), then `up -d` again.
- Forgot the token: `grep FREEPOOL_TOKEN .env`. To rotate it, edit `.env`
  and `docker compose up -d` (the token is read at startup).
- `permission denied` on `backends.json`: the container runs as non-root,
  the file must be readable — `chmod 644 backends.json` (`install.sh`
  does this for you).
- Status/logs: `docker compose ps`, `docker compose logs -f freepool`.

## Login and settings

Three ways in, all accepted by every `/api/*` endpoint (except
`/api/health` and `/api/auth-config`, which are public):

- **Bearer token** (`FREEPOOL_TOKEN`) — for API clients.
- **Username / password** (v0.14.0) — the web login. Until a password is
  set, the username is `admin` and the password is the API token.
  Sessions last 30 days and are kept in memory, so a restart logs them
  out.
- **OAuth login** (GitHub / Google) — authorization-code flow; on
  success the server sets an HMAC-signed session cookie (HttpOnly,
  SameSite=Lax, Secure on HTTPS, 7 days). OAuth only proves who you
  are; a project-side allowlist decides who may enter (defaults:
  GitHub `b1tzer`, Google `wk983843@gmail.com`).

The **Settings tab** in the UI edits the OAuth switches, client IDs
and secrets, the allowlist, the verify toggle, the write-stop
fraction (0.5–1.0, default 0.95) and the trash retention (1–90 days,
default 7). Changes apply immediately, no restart. Client secrets
are stored AES-256-GCM-encrypted and the API only ever returns
`has_secret` + the last 4 characters; a blank secret field keeps the
stored one. Settings are stored in the metadata store (SQL
`settings` table / Redis `fp:settings` hash) and cached in memory.
Saving a setting writes an audit entry naming only the changed keys.
Cookie sessions must send the `X-CSRF-Token` from `GET /api/csrf`
when saving; Bearer callers are exempt. Switching the metadata store
itself still needs a restart and is not in the UI. Full detail
(including the already-created OAuth apps and the master-key rules)
is in `freepool/README.md`.

## API

All endpoints except `GET /api/health` and `GET /api/auth-config`
require `Authorization: Bearer <FREEPOOL_TOKEN>` or a valid session
cookie.

| Endpoint | What it does |
|---|---|
| `GET /api/health` | Liveness check |
| `GET /api/quota` | Per-backend capacity / used / reserved / effective free |
| `GET /api/nodes` | Local-disk node health (from pool-agents) |
| `GET /api/files` | File list (metadata store, never S3 List); `?trash=1` lists the trash; `?folder_id=<id>` lists one folder (default root) and returns its direct subfolders as `folders` (with recursive counts) + `breadcrumb`; `?prefix=folder/` is the pre-v0.5 compat shim, resolved against the folder tree |
| `GET /api/folders?parent_id=<id>` | Direct subfolders of one folder (+ breadcrumb); `?tree=1` returns the whole tree flat with full paths (for the move picker) |
| `POST /api/folders` | Create a folder `{parent_id, name}` (409 on duplicate name in the parent) |
| `POST /api/folders/<id>/rename` | Rename a folder `{name}` (409 on clash) |
| `POST /api/folders/<id>/move` | Move a folder `{parent_id}` (409 into itself/descendant, or on name clash in the target) |
| `DELETE /api/folders/<id>` | Delete a folder: subtree files to trash, folder rows gone (empty folder deletes immediately); returns `files_trashed` + `folders_deleted` |
| `POST /api/files/<id>/move` | Move a file `{folder_id}` ("" = root; 409 if moved concurrently) |
| `GET /api/download?id=` | 302 to a presigned GET URL |
| `GET /api/download-url?id=` | Same URL as JSON (for the UI) |
| `POST /api/upload-intent` | Pick backend, return `file_id` + presigned PUT URL; sha256 dedup; `folder_id` selects the folder, or a legacy `name` with `/` auto-creates the folders; the object key is the flat file id |
| `POST /api/complete` | HEAD-verify size, then publish (conditional transition; concurrent completes are idempotent) |
| `POST /api/upload-relay?backend=&name=&folder_id=` | Upload one file through FreePool to the given backend (Content-Length required, ≤ 5 GiB) |
| `POST /api/multipart/start` | CreateMultipartUpload + per-part presigned URLs |
| `POST /api/multipart/part` · `/complete` · `/abort` | Relay one part through FreePool / finish / cancel (what the web UI uses above 100 MiB) |
| `GET /api/uploads/pending` · `POST /api/uploads/discard` | List unfinished uploads / drop an unfinished single upload |
| `DELETE /api/files/<id>` | Soft-delete to trash (7 days); completed files only (409 otherwise) |
| `POST /api/files/<id>/restore` | Restore from trash (re-parents to the root if its folder is gone) |
| `POST /api/files/<id>/purge` | Permanently delete a trashed file: claim row → DELETE object → HEAD-verify 404 → delete row + audit, one transaction; 409 if not in trash, 409 `already_purged` if already gone; a row stranded in `purging` by a crash is reclaimed to trash at startup |
| `POST /api/files/purge-all` | Purge trashed files, per-file results; at most the 200 most recently deleted per call; returns `remaining` + `has_more` |
| `POST /api/files/restore-all` | Restore trashed files; same 200-file limit, returns `remaining` + `has_more`; 409 with the conflict list unless `{"overwrite": true}` |
| `GET /api/audit?limit=100&action=` | Append-only audit log, newest first |
| `POST /api/reconcile` | Expire stale intents; HEAD-check completed objects (missing reported only); report live files whose folder points at a missing row (`dangling_folders`); physically purge trash past the retention days; list orphan objects (reported only) |
| `GET /auth/github` · `GET /auth/google` | Start OAuth login (redirect to the provider) |
| `GET /auth/github/callback` · `GET /auth/google/callback` | OAuth callback: verify state, exchange code, check allowlist, set session cookie |
| `POST /api/logout` | Clear the session cookie |
| `GET /api/auth-config` | Public: which OAuth providers are enabled |
| `GET /api/csrf` | CSRF token for cookie-session settings saves |
| `GET /api/settings` | All settings, secrets masked (`has_secret` + last 4 chars) |
| `POST /api/settings` | Save settings (validated; cookie sessions need `X-CSRF-Token`; blank secret keeps the stored one) |

The UI at `/` is a single-page Chinese management interface (v0.7.0:
Vite + React + TypeScript + Tailwind CSS + shadcn/ui, built to
`freepool/ui/dist` and embedded in the binary; `npm run build` in
`freepool/ui` is required before `go build`, the Dockerfile does it
in a node stage): login (username / password or GitHub / Google), a
sidebar with two sections — 存储 (概览：quota overview with the
write-stop line + node status; 文件：upload/download/delete/restore
with folder navigation, search and sorting; 回收站：per-file purge
and empty-trash) and 系统 (审计日志 tab, 设置：OAuth, allowlist,
parameters, WebDAV). Browser uploads above 100 MiB are sent in 32 MiB
parts and can resume after a page refresh (within a 2-hour lease). The
browser rejects files over 5 GiB; those need the multipart API.

## Folders (v0.5.0, metadata-only)

Folders are rows in the metadata store (`folders` table / Redis
`fp:folder:*`), never real directories or objects on a backend. A
file carries `folder_id` ("" = root) and its stored name is the
basename only; the virtual path ("照片/2026/a.jpg") is computed by
walking parents (`virtualPath` in `folders.go`, reused by the
WebDAV mount since v0.6.0 to present the tree as collections).
Object keys are flat file ids since v0.5.0, so renaming or moving a
folder never changes a key — and the old single-PUT vs multipart
key-encoding split is gone. Existing files keep the key they were
created with (never re-keyed).

- Create/rename/move/delete folders via the API (see table above);
  folder names are unique per parent, moving into itself or a
  descendant is a 409, and folder writes are conditional (same
  applied-flag pattern as purge claims), so a concurrent move loses
  with 409 instead of silently winning.
- Deleting a folder soft-deletes its subtree's files to trash and
  removes the folder rows; an empty folder just disappears. Folders
  have no trash state of their own — restoring a file whose folder
  is gone re-parents it to the root.
- Migration runs once per store open and is idempotent: legacy names
  containing `/` are split into folder rows + basename, keys
  untouched. Verified against a copy of a real pre-v0.5 database
  before release.
- Reconcile reports live files whose `folder_id` points at a missing
  folder row (`dangling_folders`, report-only); the listing shows
  such files at the root so they stay visible.

## WebDAV (v0.6.0, native)

Mounted inside the freepool binary at the fixed path `/dav`
(not user-configurable since v0.6.2) on the existing host —
`https://files.xpro.wang/dav/`, no separate subdomain. Enable it in
the Settings tab (WebDAV section) or via `POST /api/settings`
(`webdav.enabled`); it ships disabled. Toggling it on/off takes
effect immediately.

- **Auth:** HTTP Basic with the username/password from Settings
  (password AES-GCM-encrypted at rest, masked in the UI, blank means
  keep). The Bearer API token and the OAuth session cookie are also
  accepted. Missing/invalid credentials get 401 with a Basic challenge.
- **Methods:** OPTIONS (`DAV: 1, 2`), PROPFIND (Depth 0/1; infinity is
  capped by `dav_max_depth`, default 1), GET, HEAD, PUT, DELETE, MKCOL,
  MOVE, COPY, LOCK, UNLOCK, PROPPATCH. All mutations are audited
  (`dav-put`, `dav-delete`, …). GET on a collection returns a plain
  HTML directory listing (v0.6.3) so opening `/dav/` in a browser
  shows the files instead of a 405; GET on a file is the download
  (302 to the presigned URL, Range relayed).
- **Uploads — always relay (redirect mode removed in v0.9.2):** the body
  streams through FreePool to the backend with the shared intent →
  PUT → complete (HEAD-verify) flow. Content-Length present: streamed
  straight through; chunked/no-length: staged under
  `<db-dir>/.dav-staging` first (swept on startup), then uploaded.
  Single-PUT only, ≤ 5 GiB by default (`dav_max_upload_bytes`, 413
  beyond), the write-stop applies (507). New file → 201, overwrite →
  204 (replaced in place since v0.14.6, the old content is not kept).
  A proxy in front may impose a lower limit: Cloudflare caps a request
  body at 100 MB on Free/Pro plans. PUT never auto-creates intermediate
  folders: missing parent is 409. A REST client that PUT directly to a
  presigned URL without calling /complete is completed lazily on next
  DAV access (HEAD-verified, then published).
- **GET:** files under 100 MiB are relayed with a 200 (some clients,
  notably floccus, treat any 3xx as an error); larger ones are a 302 to
  the presigned download URL (same as `/api/download`). Range GET is
  always relayed through the server, because a
  redirect would drop the Range header. All DAV responses carry
  `Cache-Control: no-store`, and the 302 advertises `Accept-Ranges:
  bytes`, so a CDN in front (Cloudflare) forwards Range requests
  instead of fetching the full object without Range (v0.6.1 fix).
- **Storage source (`dav_backend`):** empty = best-fit placement like
  the REST API; a backend name (`u3`, `gaia-disk`, `titan-disk`,
  `sphinx-disk`) pins WebDAV uploads to that backend (validated
  against the backend list when saved).
- **MOVE** is metadata-only and works across backends. **COPY** is
  same-backend only (502 otherwise): S3 CopyObject where the backend
  supports it (U3), relayed stream copy otherwise — pool-agent has no
  CopyObject (it answers 200 with an empty body), so the copied object
  is always HEAD size-checked and a mismatch falls back to the relayed
  copy. Folder COPY is recursive.
- **LOCK:** exclusive write locks, in-memory only (lost on restart),
  timeout from `dav_lock_timeout_seconds` (default 3600), refresh via
  LOCK with an `If` header, `lockdiscovery` in PROPFIND. PUT/DELETE/
  MOVE to a locked resource without its token get 423.
- **PROPPATCH / dead properties:** stored per file/folder
  (`dav_props` table / Redis hash), set/remove with per-property
  status in the multistatus; live properties (resourcetype,
  getcontentlength, …) are protected (403). Included in `allprop`.
- **Limits (v1):** no multipart relay upload over 5 GiB, no
  lock-null resources, no separate `dav.xpro.wang` subdomain. A
  user-facing S3-compatible gateway is a separate follow-up.
- **Clients:** rclone (`rclone config create fp webdav url
  https://files.xpro.wang/dav/ user dav pass …`, verified 2026-12-17
  against a local test instance: MKCOL, PUT, GET byte-identical
  including a 20 MB file, MOVE, COPY, unicode names, LOCK 423/204),
  macOS Finder (Connect to Server), any DAV client speaking Basic auth.

## Two signature pitfalls (already fixed — don't "fix" them back)

1. **Presigned SignedHeaders must be exactly what the client sends.**
   PUT is `content-type;host`, GET is `host`. Signing `x-amz-content-sha256`
   or `x-amz-date` makes the backend reject every request with
   AccessDenied, because the client never sends those headers.
2. **Default User-Agents get blocked.** Cloudflare in front of some S3
   providers blocks `Go-http-client/1.1` / `Python-urllib/3.x` (error
   1010). Signed requests use a neutral `freepool-go/1.0` User-Agent,
   which is *not* a signed header.

Also: a client following the download 302 must not forward the FreePool
Bearer token to the backend — two auth methods on one request are
rejected.

## pool-agent details

- One object key = one whole file under the pool dir (atomic temp file +
  fsync + rename). ETag and Content-Type live in xattrs.
- Multipart parts are staged under `.uploads/<id>/` and concatenated into
  one whole file on CompleteMultipartUpload; completes/aborts are
  serialized per upload id.
- Quota is enforced at admission (capacity + 2 GiB disk-free reserve);
  used bytes are counted by a startup walk of the pool dir.
- ListObjectsV2 is implemented (1.1.0) so FreePool's reconcile can
  enumerate a backend and find orphans; FreePool's file list still
  comes from its metadata store. Header-auth signatures canonicalize
  the query AWS-style (percent-encoded); presigned-URL verification
  keeps the verbatim form — the two must not be mixed up.

## Metadata storage

`FREEPOOL_STORE=sqlite` (default), `mysql`, `postgres` or `redis`;
`FREEPOOL_DSN` carries the connection string for the last three (a
driver DSN for MySQL/PostgreSQL, a `redis://` URL or `host:port` for
Redis; SQLite keeps using `FREEPOOL_DB`). Placement, the
write-stop, leases, dedup and trash behave the same on every store —
one conformance suite runs the same scenarios against SQLite and
Redis; MySQL/PostgreSQL conformance is env-gated
(`FREEPOOL_TEST_MYSQL_DSN` / `FREEPOOL_TEST_PG_DSN`). Switching stores
on an instance that already holds data needs a manual copy (there is
no `migrate` subcommand yet); see `freepool/README.md` for the key
layout and the honest migration path.

## Status / limitations

- Verified end-to-end against a real U3 bucket and against three
  pool-agent disks (including 9 GiB multipart uploads, byte-identical).
  WebDAV (v0.6.0) is verified against a local pool-agent instance with
  rclone (see the WebDAV section).
- No SMB / NFS / FTP native implementation. Logical folders exist only
  at the service layer (name prefixes); S3 itself has no folders.
- Trash past the configured retention (default 7 days) is physically
  purged by an hourly background sweep and by `/api/reconcile`, or by
  hand via purge / purge-all; orphan objects are reported, never
  auto-deleted.
- Finishing a multipart upload waits at most 30 s for the backend.
  `pool-agent` concatenates the parts at that point, which takes minutes
  for multi-GiB files (~7 min observed for 9 GiB), so large web uploads
  to a local disk can fail at the last step.
- All status transitions are conditional updates (complete /
  soft-delete / restore / purge claim); concurrent races are covered
  by tests. Every mutation is written to an append-only audit log
  (store + `/srv/freepool/audit.log`).
- The metadata store is the lifeline: back it up. It is not
  replicated anywhere by this project.

## Planned changes (not implemented yet)

Proposed, pending confirmation. Everything above describes the current
behaviour.

- **Relay all transfers.** Every upload and download goes through
  FreePool. Clients no longer need to reach a backend, so
  `public_endpoint` and bucket CORS rules stop mattering; the server
  carries all traffic (each transfer counts once in and once out).
- **No fixed web upload limit.** The 5 GiB check goes away. A file is
  still stored whole on one backend, so the real limit is the free space
  of the largest backend and that provider's own object limit.
- **Trash covers overwrites.** Overwriting keeps the previous content as
  a restorable trash entry, trash counts towards used space, and deleted
  folders are restored with their structure.

## License

MIT — see [LICENSE](LICENSE).
