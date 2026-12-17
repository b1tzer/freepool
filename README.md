# FreePool

Aggregate free S3-compatible storage into one logical pool — without ever
routing file bytes through your server.

FreePool is a control plane only. It stores file metadata and the
file → backend mapping in a pluggable metadata store (SQLite by
default; MySQL, PostgreSQL or Redis), picks a backend for each upload,
and hands the client a presigned URL. The client uploads and downloads
**directly** to/from the backend. Your server never sees a file byte.

Backends can be any S3-compatible storage (Cloudflare R2, Backblaze B2,
Altare U3, Oracle Object Storage, …) plus local disks exposed through the
bundled `pool-agent`, a minimal S3-compatible store that keeps each object
as exactly one whole file on disk.

```
browser / CLI ──POST /api/upload-intent──▶ FreePool
     │   ◀── presigned PUT URL (15 min) ──┘
     │   ──PUT file directly──▶ R2 / B2 / U3 / Oracle / pool-agent
     │   ──POST /api/complete──▶ FreePool HEAD-verifies size, then publishes
     │   ──GET /api/download?id=──▶ 302 to a presigned GET URL (1 h)
```

## Why this exists

Free tiers are small on their own — 10 GB here, 10 GB there — and each
comes with its own console, keys and limits. Existing aggregators either
stripe files across backends (one dead backend kills the file), route
bytes through a middleman, or drag in OAuth token-refresh machinery for
Drive-style storage. FreePool does the boring thing instead:

- **Whole files, one backend each. Never split.** A file lives entirely
  in one backend, so losing a backend loses only the files on it.
- **Best-fit placement.** A file goes to the backend with the *smallest*
  effective free space that can still hold it, so small pools fill first
  and large pools stay available for files only they can hold.
- **85% hard write-stop.** Effective capacity is 85% of nominal; writes
  stop there, so a free tier is never accidentally overrun into billing.
- **Two-phase upload.** Intent → presigned PUT (15 min lease) →
  `/complete` HEAD-verifies the size before publishing. Expired intents
  are swept by the reconciler.
- **Copy-on-write versions, soft-delete trash (7 days), sha256 dedup.**
- **S3-native API only.** WebDAV is a possible translation layer on top;
  SMB/NFS/FTP are left to rclone mounts.

## Layout

```
.
├── freepool/              # FreePool control plane (Go, main implementation)
│   ├── main.go            # env config, constants, routes (127.0.0.1 only)
│   ├── handlers.go        # all API endpoints
│   ├── store.go           # Store interface, usage accounting, best-fit
│   ├── store_sql.go       # SQLite / MySQL / PostgreSQL (one impl, dialect adapter)
│   ├── store_redis.go     # Redis (KV counters, Lua transitions, recount)
│   ├── store_conformance_test.go  # same scenarios vs SQLite + Redis
│   ├── sigv4.go           # SigV4 signing / presigned URLs (hand-rolled)
│   ├── nodes.go           # GET /api/nodes: polls pool-agents' /health
│   └── ui/index.html      # management UI (single file, go:embed)
├── pool-agent/            # minimal S3 store for one local disk (Go)
│   ├── main.go            # config, quota, /health, startup disk scan
│   ├── s3.go              # PUT/GET/HEAD/DELETE + multipart (List → 501)
│   └── verify.go          # SigV4 verification (mirrors freepool/sigv4.go)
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

## API

All endpoints except `GET /api/health` require
`Authorization: Bearer <FREEPOOL_TOKEN>`.

| Endpoint | What it does |
|---|---|
| `GET /api/health` | Liveness check |
| `GET /api/quota` | Per-backend capacity / used / reserved / effective free |
| `GET /api/nodes` | Local-disk node health (from pool-agents) |
| `GET /api/files` | File list (metadata store, never S3 List); `?trash=1` lists the trash |
| `GET /api/download?id=` | 302 to a presigned GET URL |
| `GET /api/download-url?id=` | Same URL as JSON (for the UI) |
| `POST /api/upload-intent` | Pick backend, return `file_id` + presigned PUT URL; sha256 dedup |
| `POST /api/complete` | HEAD-verify size, then publish |
| `POST /api/multipart/start` | CreateMultipartUpload + per-part presigned URLs |
| `DELETE /api/files/<id>` | Soft-delete to trash (7 days) |
| `POST /api/files/<id>/restore` | Restore from trash |
| `POST /api/reconcile` | Expire stale intents; list trash past 7 days (never deletes by itself) |

The UI at `/` is a single-page Chinese management interface: login,
quota overview with the 85% write-stop line, node status, file
upload/download/delete/restore, and trash. Browser upload is single-PUT
only (≤ 5 GiB); larger files need rclone or API multipart upload.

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
- No List operation by design — FreePool lists from its metadata.

## Metadata storage

`FREEPOOL_STORE=sqlite` (default), `mysql`, `postgres` or `redis`;
`FREEPOOL_DSN` carries the connection string for the last three (a
driver DSN for MySQL/PostgreSQL, a `redis://` URL or `host:port` for
Redis; SQLite keeps using `FREEPOOL_DB`). Placement, the 85%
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
- No WebDAV / SMB / NFS / FTP native implementation; no directory tree
  (flat file list, S3-style keys only).
- Trash has no automatic physical purge yet — `/api/reconcile` only
  lists candidates; physical deletion is a separate, confirmed step.
- The metadata store is the lifeline: back it up. It is not
  replicated anywhere by this project.

## License

MIT — see [LICENSE](LICENSE).
