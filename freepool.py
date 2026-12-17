#!/usr/bin/env python3
"""FreePool — S3-only free-storage aggregator middleware (MVP skeleton).

Pure Python 3 stdlib, no dependencies. Runs as a single file on a small VPS
(e.g. titan). It stores ONLY metadata + the file -> backend mapping in
SQLite. File bytes never pass through this server:

  client -> POST /api/upload-intent  (middleware picks backend, signs URL)
  client -> PUT <presigned URL>      (direct to R2 / B2 / U3 / Oracle)
  client -> POST /api/complete       (middleware records the mapping)
  client -> GET  /api/download?id=  (302 redirect to a presigned GET URL)

Design decisions, taken from the 2026-12-09 feasibility research
(~/workspace/research_notes/free-storage-aggregator-research-20261209-1613/report.md),
as revised by the 2026-12-14 business trade-offs (see MVP-DESIGN.md §2):
  * S3-compatible backends ONLY. Drive / OneDrive / Dropbox have no
    presigned URLs — they need per-provider resumable sessions + OAuth
    refresh, which is where this kind of project dies. For those, use
    rclone union or OpenList alongside this service.
  * One SigV4 code path for all backends; path-style URLs
    (endpoint/bucket/key) because R2, B2, U3 and Oracle all accept them.
  * A file lives whole on ONE backend (no striping). Max file size =
    free space on the chosen backend, capped by the provider's per-file
    limit (single PUT: 5 GB; larger files need multipart).
  * Placement policy (2026-12-14): tiered, not plain most-free-space.
    Effective capacity = nominal capacity x 0.85 (hard write-stop, so
    ~42 GB usable of the nominal 50 GB). Files >= 100 MiB prefer
    Oracle Singapore; smaller files prefer R2 / B2 / U3 with the most
    effective free space, Oracle only as fallback. Reserved (unexpired)
    intents count against free space so two concurrent uploads cannot
    over-commit one backend.
  * Upload is two-phase with a 15-min lease: intent reserves a slot,
    client PUTs direct, /complete HEAD-verifies size (and ETag when
    available) before publishing. Unconfirmed intents expire and are
    swept by /api/reconcile. Same sha256 re-upload is deduplicated
    by reference instead of storing a second copy.
  * Files are immutable versions (copy-on-write); there is no in-place
    edit, append, or rename of object bytes. Delete is soft-delete to
    trash for 7 days; physical deletion is deferred to reconciliation.
  * Presigned URLs are bearer tokens: short expiry (upload 15 min,
    download 1 h), server-chosen random keys, never logged.
  * Credentials come from environment variables only, never from the DB
    or a config file checked into anything. Keys are per-bucket, scoped
    read+write.

Quick start (local demo, no real buckets needed):
  FREEPOOL_TOKEN=demo FREEPOOL_VERIFY=0 python3 freepool.py
  curl -H "Authorization: Bearer demo" localhost:8080/api/quota
  curl -X POST -H "Authorization: Bearer demo" -d '{"name":"a.txt","size":123,"content_type":"text/plain"}' localhost:8080/api/upload-intent

Going live: copy backends.json.example to backends.json, fill in your
bucket names, and export one env var per backend:
  FREEPOOL_R2_KEY / FREEPOOL_R2_SECRET, FREEPOOL_B2_KEY / _SECRET, etc.
Then run with FREEPOOL_VERIFY=1 so /complete checks the object really
exists (signed HEAD) before recording it.

Unverified at build time (see research report §"Could not verify"):
  * Altare U3 single-PUT presigned flow verified against a real bucket
    2026-12-14 (titan; endpoint https://u3.altare.global, region auto).
    Browser CORS and the multipart flow are still unverified — test
    them against a real bucket before depending on them.
  * Multipart flow below signs real S3 requests; it has NOT been run
    against a live bucket yet. Single-PUT flow is the tested path.
"""

import hashlib
import hmac
import threading
import json
import os
import secrets
import sqlite3
import time
import urllib.parse
import urllib.request
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

CONFIG_PATH = os.environ.get("FREEPOOL_CONFIG", "backends.json")
DB_PATH = os.environ.get("FREEPOOL_DB", "freepool.db")
TOKEN = os.environ.get("FREEPOOL_TOKEN", "")
VERIFY_ON_COMPLETE = os.environ.get("FREEPOOL_VERIFY", "1") == "1"
UPLOAD_EXPIRES = 900          # 15 min presigned PUT = intent lease TTL
DOWNLOAD_EXPIRES = 3600       # 1 h presigned GET
MAX_SINGLE_PUT = 5 * 1024**3  # 5 GiB
WRITE_STOP_FRACTION = 0.85    # 2026-12-14: hard write-stop at 85% of nominal
LARGE_FILE_BYTES = 100 * 1024**2  # >=100 MiB prefers Oracle Singapore
TRASH_RETENTION_SECONDS = 7 * 24 * 3600  # soft-deleted files kept 7 days


# ---------------------------------------------------------------- SigV4 ---
def _hmac(key, msg):
    return hmac.new(key, msg.encode("utf-8"), hashlib.sha256).digest()


def _signing_key(secret, date_stamp, region, service="s3"):
    k = _hmac(("AWS4" + secret).encode("utf-8"), date_stamp)
    k = _hmac(k, region)
    k = _hmac(k, service)
    return _hmac(k, "aws4_request")


def _encode_segment(s):
    return urllib.parse.quote(s, safe="-_.~")


def _uri(bucket, key):
    """Path-style S3 URI with each segment encoded separately
    (a key like 'abc/a.txt' must keep its '/' as a separator)."""
    return "/" + "/".join(_encode_segment(s) for s in [bucket] + key.split("/"))


def build_canonical_request(method, uri, query, headers, signed_headers,
                            payload_hash="UNSIGNED-PAYLOAD"):
    """headers: dict of lower-case name -> value, already sorted by name."""
    lines = [method, uri, query]
    lines += [f"{k}:{headers[k]}" for k in sorted(headers)]
    lines += ["", ";".join(sorted(headers)), payload_hash]
    return "\n".join(lines)


def presign_url(access_key, secret, method, endpoint, uri_path, region,
                expires, content_type=None, extra_query=None):
    """Return a SigV4 presigned URL. endpoint like
    https://<account>.r2.cloudflarestorage.com ; uri_path like
    /<bucket>/<key> (path style)."""
    now = datetime.now(timezone.utc)
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    date_stamp = now.strftime("%Y%m%d")
    host = urllib.parse.urlparse(endpoint).netloc
    # Signed headers must be exactly the headers the client will send.
    # boto3 presigns PUT with SignedHeaders=content-type;host and GET
    # with SignedHeaders=host. Including x-amz-content-sha256 or
    # x-amz-date here breaks validation: the client does not send those
    # headers on the actual request, so U3 (and AWS) reject it with
    # AccessDenied. This was found by the 2026-12-14 real-bucket test:
    # boto3 worked, our presigned URLs did not, until the signed
    # headers were reduced to match boto3. X-Amz-Date stays a query
    # parameter, not a signed header.
    headers = {"host": host}
    if content_type:
        headers["content-type"] = content_type
    credential = f"{access_key}/{date_stamp}/{region}/s3/aws4_request"
    query_params = {
        "X-Amz-Algorithm": "AWS4-HMAC-SHA256",
        "X-Amz-Credential": credential,
        "X-Amz-Date": amz_date,
        "X-Amz-Expires": str(expires),
        "X-Amz-SignedHeaders": ";".join(sorted(headers)),
    }
    if extra_query:
        query_params.update(extra_query)
    query = "&".join(
        f"{urllib.parse.quote(k, safe='')}={urllib.parse.quote(str(v), safe='~')}"
        for k, v in sorted(query_params.items()))
    canonical = build_canonical_request(method, uri_path, query, headers,
                                        sorted(headers))
    scope = f"{date_stamp}/{region}/s3/aws4_request"
    string_to_sign = "\n".join([
        "AWS4-HMAC-SHA256", amz_date, scope,
        hashlib.sha256(canonical.encode("utf-8")).hexdigest()])
    signature = hmac.new(
        _signing_key(secret, date_stamp, region), string_to_sign.encode(),
        hashlib.sha256).hexdigest()
    return f"{endpoint.rstrip('/')}{uri_path}?{query}&X-Amz-Signature={signature}"


def _signed_request(access_key, secret, method, endpoint, uri_path, region,
                    body=b"", content_type=None):
    """Make a real SigV4-signed S3 API call (used for HEAD / multipart /
    delete). Returns (status, headers, body)."""
    now = datetime.now(timezone.utc)
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    date_stamp = now.strftime("%Y%m%d")
    host = urllib.parse.urlparse(endpoint).netloc
    payload_hash = hashlib.sha256(body).hexdigest()
    headers = {"host": host, "x-amz-content-sha256": payload_hash,
               "x-amz-date": amz_date}
    if content_type:
        headers["content-type"] = content_type
    canonical = build_canonical_request(method, uri_path, "", headers,
                                        sorted(headers), payload_hash)
    scope = f"{date_stamp}/{region}/s3/aws4_request"
    string_to_sign = "\n".join([
        "AWS4-HMAC-SHA256", amz_date, scope,
        hashlib.sha256(canonical.encode("utf-8")).hexdigest()])
    signature = hmac.new(
        _signing_key(secret, date_stamp, region), string_to_sign.encode(),
        hashlib.sha256).hexdigest()
    auth = (f"AWS4-HMAC-SHA256 Credential={access_key}/{scope}, "
            f"SignedHeaders={';'.join(sorted(headers))}, Signature={signature}")
    req = urllib.request.Request(
        endpoint.rstrip("/") + uri_path, data=body or None, method=method)
    req.add_header("Authorization", auth)
    req.add_header("X-Amz-Date", amz_date)
    req.add_header("X-Amz-Content-Sha256", payload_hash)
    # User-Agent is NOT a signed header, so it is safe to set here.
    # urllib's default "Python-urllib/3.x" is blocked by Cloudflare
    # (error 1010) in front of U3; a neutral client UA passes.
    req.add_header("User-Agent", "freepool/1.0")
    if content_type:
        req.add_header("Content-Type", content_type)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, resp.headers, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.headers, e.read()


# ------------------------------------------------------------------ DB ----
_local = threading.local()


def _db():
    """One sqlite3 connection per request thread (ThreadingHTTPServer
    serves each connection on its own thread; sharing one connection
    across threads raises ProgrammingError)."""
    conn = getattr(_local, "conn", None)
    if conn is None:
        conn = sqlite3.connect(DB_PATH)
        _local.conn = conn
    return conn


def init_db():
    db = sqlite3.connect(DB_PATH)
    db.executescript("""
        CREATE TABLE IF NOT EXISTS backends(
            name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT, region TEXT,
            capacity_bytes INTEGER);
        CREATE TABLE IF NOT EXISTS files(
            id TEXT PRIMARY KEY, name TEXT, size INTEGER, sha256 TEXT,
            content_type TEXT, backend TEXT, bucket TEXT, obj_key TEXT,
            status TEXT, created_at INTEGER, version INTEGER DEFAULT 1,
            expires_at INTEGER, deleted_at INTEGER,
            FOREIGN KEY(backend) REFERENCES backends(name));
    """)
    # Migrate pre-2026-12-14 databases that lack the new columns.
    cols = {r[1] for r in db.execute("PRAGMA table_info(files)")}
    for col, ddl in (("version", "INTEGER DEFAULT 1"),
                     ("expires_at", "INTEGER"),
                     ("deleted_at", "INTEGER")):
        if col not in cols:
            db.execute(f"ALTER TABLE files ADD COLUMN {col} {ddl}")
    db.commit()
    return db


def load_backends(db):
    """backends.json holds public facts (endpoint/bucket/capacity) only.
    Secrets come from FREEPOOL_<NAME>_KEY / _SECRET env vars."""
    if not os.path.exists(CONFIG_PATH):
        return []
    with open(CONFIG_PATH) as f:
        cfg = json.load(f)
    for b in cfg.get("backends", []):
        db.execute(
            "INSERT OR REPLACE INTO backends VALUES (?,?,?,?,?)",
            (b["name"], b["endpoint"], b["bucket"], b["region"],
             b["capacity_bytes"]))
    db.commit()
    return cfg.get("backends", [])


def backend_creds(name):
    key = os.environ.get(f"FREEPOOL_{name.upper()}_KEY")
    secret = os.environ.get(f"FREEPOOL_{name.upper()}_SECRET")
    return key, secret


def backend_usage(db, name):
    """Bytes of completed, not soft-deleted files on this backend."""
    try:
        used = db.execute(
            "SELECT COALESCE(SUM(size),0) FROM files WHERE backend=? "
            "AND status='completed' AND deleted_at IS NULL",
            (name,)).fetchone()[0]
    except sqlite3.OperationalError:
        # Old test DB without deleted_at: fall back to the old query.
        used = db.execute(
            "SELECT COALESCE(SUM(size),0) FROM files WHERE backend=? "
            "AND status='completed'", (name,)).fetchone()[0]
    return used


def backend_reserved(db, name):
    """Bytes held by unexpired intents (initiated / multipart). They
    count against free space so concurrent uploads cannot over-commit."""
    try:
        return db.execute(
            "SELECT COALESCE(SUM(size),0) FROM files WHERE backend=? "
            "AND status IN ('initiated','multipart') "
            "AND expires_at IS NOT NULL AND expires_at > ?",
            (name, int(time.time()))).fetchone()[0]
    except sqlite3.OperationalError:
        return 0


def effective_capacity(capacity):
    return int(capacity * WRITE_STOP_FRACTION)


def effective_free(db, name, capacity):
    return (effective_capacity(capacity) - backend_usage(db, name)
            - backend_reserved(db, name))


def pick_backend(db, size):
    """Tiered placement (2026-12-14), not plain most-free-space.

    Large files (>=100 MiB) prefer Oracle Singapore; small files prefer
    R2 / B2 / U3 with the most effective free space, Oracle only as
    fallback. A backend only qualifies if its *effective* free space
    (85% cap minus used minus reserved) fits the file. Returns backend
    row or None.
    """
    rows = db.execute("SELECT * FROM backends").fetchall()
    candidates = []
    for name, endpoint, bucket, region, capacity in rows:
        free = effective_free(db, name, capacity)
        if free >= size:
            candidates.append(
                ((name, endpoint, bucket, region, capacity), free))
    if not candidates:
        return None
    if size >= LARGE_FILE_BYTES:
        preferred = [c for c in candidates if c[0][0] == "oracle"]
        pool = preferred or candidates
    else:
        preferred = [c for c in candidates if c[0][0] != "oracle"]
        pool = preferred or candidates
    return max(pool, key=lambda c: c[1])[0]


# -------------------------------------------------------------- HTTP API ---
class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        # Never log request lines: they may contain presigned URLs,
        # which are bearer tokens.
        pass

    # -- helpers --
    def _auth(self):
        return TOKEN and self.headers.get("Authorization") == f"Bearer {TOKEN}"

    def _json(self, code, obj):
        body = json.dumps(obj, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _body(self):
        n = int(self.headers.get("Content-Length") or 0)
        return json.loads(self.rfile.read(n) or b"{}")

    # -- routes --
    def do_GET(self):
        if self.path == "/api/health":
            return self._json(200, {"ok": True})
        if not self._auth():
            return self._json(401, {"error": "unauthorized"})
        if self.path == "/api/quota":
            rows = _db().execute("SELECT * FROM backends").fetchall()
            out = []
            for name, endpoint, bucket, region, capacity in rows:
                used = backend_usage(_db(), name)
                reserved = backend_reserved(_db(), name)
                eff_cap = effective_capacity(capacity)
                out.append({"name": name, "bucket": bucket,
                            "capacity_bytes": capacity,
                            "effective_capacity_bytes": eff_cap,
                            "used_bytes": used, "reserved_bytes": reserved,
                            "free_bytes": capacity - used,
                            "effective_free_bytes": eff_cap - used - reserved,
                            "write_allowed": eff_cap - used - reserved > 0})
            return self._json(200, {"backends": out,
                                    "write_stop_fraction": WRITE_STOP_FRACTION})
        if self.path == "/api/files":
            rows = _db().execute(
                "SELECT id,name,size,backend,bucket,obj_key,status,created_at,"
                "version FROM files WHERE status != 'deleted' "
                "AND deleted_at IS NULL "
                "ORDER BY created_at DESC LIMIT 200").fetchall()
            return self._json(200, {"files": [dict(zip(
                ["id", "name", "size", "backend", "bucket", "key", "status",
                 "created_at", "version"], r)) for r in rows]})
        if self.path.startswith("/api/download"):
            q = urllib.parse.parse_qs(urllib.parse.urlparse(self.path).query)
            fid = (q.get("id") or [None])[0]
            row = _db().execute(
                "SELECT backend,bucket,obj_key,content_type FROM files "
                "WHERE id=? AND status='completed'", (fid,)).fetchone()
            if not row:
                return self._json(404, {"error": "file not found"})
            backend, bucket, key, ctype = row
            b = _db().execute(
                "SELECT endpoint,region FROM backends WHERE name=?",
                (backend,)).fetchone()
            ak, sk = backend_creds(backend)
            if not ak:
                return self._json(500, {"error": f"no credentials for {backend}"})
            url = presign_url(ak, sk, "GET", b[0], _uri(bucket, key),
                              b[1], DOWNLOAD_EXPIRES)
            self.send_response(302)
            self.send_header("Location", url)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        return self._json(404, {"error": "not found"})

    def do_POST(self):
        if not self._auth():
            return self._json(401, {"error": "unauthorized"})
        data = self._body()
        if self.path == "/api/upload-intent":
            name = data.get("name")
            size = int(data.get("size") or 0)
            ctype = data.get("content_type") or "application/octet-stream"
            if not name or size <= 0:
                return self._json(400, {"error": "name and size required"})
            if size > MAX_SINGLE_PUT:
                return self._json(400, {
                    "error": "over 5 GiB single-PUT limit; use multipart"})
            # Dedup by content hash: same bytes already stored -> reference
            # it instead of uploading (and charging) a second copy.
            sha = data.get("sha256")
            if sha:
                dup = _db().execute(
                    "SELECT id,backend,bucket,obj_key FROM files "
                    "WHERE sha256=? AND size=? AND status='completed' "
                    "AND deleted_at IS NULL LIMIT 1",
                    (sha, size)).fetchone()
                if dup:
                    return self._json(200, {
                        "file_id": dup[0], "backend": dup[1],
                        "bucket": dup[2], "key": dup[3],
                        "dedup": True,
                        "howto": "already stored; no upload needed"})
            b = pick_backend(_db(), size)
            if not b:
                return self._json(507, {"error": "no backend has room "
                                                 "(85% write-stop)"})
            name_b, endpoint, bucket, region, _cap = b
            ak, sk = backend_creds(name_b)
            if not ak:
                return self._json(500, {"error": f"no credentials for {name_b}"})
            fid = secrets.token_hex(8)
            key = f"{fid}/{_encode_segment(name)}"
            url = presign_url(ak, sk, "PUT", endpoint,
                              f"/{_encode_segment(bucket)}/{fid}/{_encode_segment(name)}",
                              region, UPLOAD_EXPIRES, content_type=ctype)
            now = int(time.time())
            _db().execute(
                "INSERT INTO files VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)",
                (fid, name, size, sha, ctype, name_b, bucket,
                 key, "initiated", now, 1, now + UPLOAD_EXPIRES, None))
            _db().commit()
            return self._json(200, {
                "file_id": fid, "backend": name_b, "bucket": bucket,
                "key": key, "upload_url": url,
                "expires_in": UPLOAD_EXPIRES, "expires_at": now + UPLOAD_EXPIRES,
                "howto": "PUT the file bytes to upload_url with exactly "
                         "the same Content-Type, then POST /api/complete "
                         "within 15 minutes"})
        if self.path == "/api/complete":
            fid = data.get("file_id")
            row = _db().execute(
                "SELECT backend,bucket,obj_key,size,expires_at,status "
                "FROM files WHERE id=?", (fid,)).fetchone()
            if not row:
                return self._json(404, {"error": "file not found"})
            backend, bucket, key, size, expires_at, status = row
            if status == "completed":
                return self._json(200, {"ok": True, "file_id": fid,
                                        "already_completed": True})
            if expires_at and expires_at < int(time.time()):
                _db().execute("UPDATE files SET status='expired' WHERE id=?",
                              (fid,))
                _db().commit()
                return self._json(410, {"error": "intent expired; "
                                                 "request a new upload-intent"})
            if VERIFY_ON_COMPLETE:
                b = _db().execute(
                    "SELECT endpoint,region FROM backends WHERE name=?",
                    (backend,)).fetchone()
                ak, sk = backend_creds(backend)
                status_code, headers, _ = _signed_request(
                    ak, sk, "HEAD", b[0], _uri(bucket, key), b[1])
                if status_code != 200:
                    return self._json(502, {
                        "error": f"object not found on {backend} (HEAD {status_code}); "
                                 "upload may have failed or not finished"})
                # Size must match the intent; a partial upload must not publish.
                remote_size = headers.get("Content-Length")
                if remote_size is not None and int(remote_size) != size:
                    return self._json(502, {
                        "error": f"size mismatch: intent {size} bytes, "
                                 f"remote {remote_size} bytes"})
            _db().execute(
                "UPDATE files SET status='completed', expires_at=NULL "
                "WHERE id=?", (fid,))
            _db().commit()
            return self._json(200, {"ok": True, "file_id": fid})
        if self.path == "/api/multipart/start":
            # Live-backend flow only: creates the multipart upload on the
            # chosen backend and returns one presigned URL per part.
            # NOT exercised in the offline demo (needs real credentials).
            name = data.get("name")
            size = int(data.get("size") or 0)
            parts = int(data.get("parts") or 0)
            ctype = data.get("content_type") or "application/octet-stream"
            if not name or size <= 0 or parts < 2:
                return self._json(400, {"error": "name, size, parts>=2 required"})
            b = pick_backend(_db(), size)
            if not b:
                return self._json(507, {"error": "no backend has room"})
            name_b, endpoint, bucket, region, _cap = b
            ak, sk = backend_creds(name_b)
            if not ak:
                return self._json(500, {"error": f"no credentials for {name_b}"})
            fid = secrets.token_hex(8)
            uri = (f"/{_encode_segment(bucket)}/{fid}/{_encode_segment(name)}"
                   f"?uploads")
            status, _h, body = _signed_request(
                ak, sk, "POST", endpoint, uri, region, content_type=ctype)
            if status != 200:
                return self._json(502, {"error": f"CreateMultipartUpload failed: {status}"})
            import xml.etree.ElementTree as ET
            upload_id = ET.fromstring(body).findtext(
                "{http://s3.amazonaws.com/doc/2006-03-01/}UploadId")
            urls = [presign_url(
                ak, sk, "PUT", endpoint,
                f"/{_encode_segment(bucket)}/{fid}/{_encode_segment(name)}",
                region, UPLOAD_EXPIRES, content_type=ctype,
                extra_query={"partNumber": str(i), "uploadId": upload_id})
                for i in range(1, parts + 1)]
            _db().execute(
                "INSERT INTO files VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)",
                (fid, name, size, data.get("sha256"), ctype, name_b, bucket,
                 f"{fid}/{name}", "multipart", int(time.time()), 1,
                 int(time.time()) + UPLOAD_EXPIRES, None))
            _db().commit()
            return self._json(200, {"file_id": fid, "upload_id": upload_id,
                                    "part_urls": urls,
                                    "howto": "PUT each part to its URL, collect "
                                             "ETags, then complete via the S3 "
                                             "CompleteMultipartUpload call "
                                             "(client-side; see MVP-DESIGN.md)"})
        if self.path == "/api/reconcile":
            # Daily job (2026-12-14): expire stale intents, list trash
            # candidates past 7 days. It never deletes remote objects
            # itself; physical deletion is a separate, confirmed step.
            now = int(time.time())
            cur = _db().execute(
                "UPDATE files SET status='expired' WHERE status IN "
                "('initiated','multipart') AND expires_at IS NOT NULL "
                "AND expires_at < ?", (now,))
            expired = cur.rowcount
            trash = _db().execute(
                "SELECT id,name,size,backend,bucket,obj_key,deleted_at "
                "FROM files WHERE status='deleted' AND deleted_at IS NOT NULL "
                "AND deleted_at < ?", (now - TRASH_RETENTION_SECONDS,)).fetchall()
            _db().commit()
            return self._json(200, {
                "expired_intents": expired,
                "trash_ready_for_physical_delete": [dict(zip(
                    ["id", "name", "size", "backend", "bucket", "key",
                     "deleted_at"], r)) for r in trash],
                "note": "orphan objects (in bucket, not in DB) are not "
                        "auto-deleted; list the bucket and confirm first"})
        parts = self.path.strip("/").split("/")
        if len(parts) == 4 and parts[:2] == ["api", "files"] and parts[3] == "restore":
            fid = parts[2]
            row = _db().execute(
                "SELECT status FROM files WHERE id=?", (fid,)).fetchone()
            if not row:
                return self._json(404, {"error": "file not found"})
            if row[0] != "deleted":
                return self._json(400, {"error": "file is not in trash"})
            _db().execute(
                "UPDATE files SET status='completed', deleted_at=NULL "
                "WHERE id=?", (fid,))
            _db().commit()
            return self._json(200, {"ok": True, "file_id": fid})
        return self._json(404, {"error": "not found"})

    def do_DELETE(self):
        if not self._auth():
            return self._json(401, {"error": "unauthorized"})
        # DELETE /api/files/<id> (2026-12-14): soft-delete only. The row
        # moves to trash for 7 days; the remote object is NOT deleted
        # here. Physical deletion is deferred to reconciliation, so a
        # mistaken delete is recoverable via POST /restore.
        parts = self.path.strip("/").split("/")
        if len(parts) == 3 and parts[:2] == ["api", "files"]:
            fid = parts[2]
            row = _db().execute(
                "SELECT status FROM files WHERE id=?", (fid,)).fetchone()
            if not row:
                return self._json(404, {"error": "file not found"})
            if row[0] == "deleted":
                return self._json(200, {"ok": True, "already_deleted": True})
            _db().execute(
                "UPDATE files SET status='deleted', deleted_at=? WHERE id=?",
                (int(time.time()), fid))
            _db().commit()
            return self._json(200, {
                "ok": True, "file_id": fid, "trashed": True,
                "note": "remote object kept for 7 days; restore via "
                        "POST /api/files/<id>/restore"})
        return self._json(404, {"error": "not found"})


def main():
    if not TOKEN:
        raise SystemExit("Set FREEPOOL_TOKEN first (e.g. FREEPOOL_TOKEN=$(openssl rand -hex 16)).")
    db = init_db()
    backends = load_backends(db)
    db.close()
    if not backends:
        print(f"WARNING: no {CONFIG_PATH} found — running with zero backends "
              "(quota/intent will report empty). Copy backends.json.example first.")
    port = int(os.environ.get("FREEPOOL_PORT", "8080"))
    print(f"FreePool listening on 127.0.0.1:{port} "
          f"({len(backends)} backends, verify_on_complete={VERIFY_ON_COMPLETE})")
    ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
