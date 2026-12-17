"""Tests for freepool.py — run: python3 test_sigv4.py

1. Canonical request: must match the AWS documentation example byte for
   byte (GET /test.txt, 2013-05-24, examplebucket). This is the part of
   SigV4 where a single wrong header breaks every signature.
2. Presign determinism + structure: same inputs -> same URL, signature is
   64 hex chars, required query params present.
3. Placement: most-free-space backend wins; a backend with no room is
   skipped; nothing fits -> None.
"""
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import freepool

# --- 1. AWS docs canonical request example ---
# From AWS "Task 1: Create a Canonical Request" (presigned URL example).
headers = {
    "host": "examplebucket.s3.amazonaws.com",
    "x-amz-content-sha256": "UNSIGNED-PAYLOAD",
    "x-amz-date": "20130524T000000Z",
}
query = ("X-Amz-Algorithm=AWS4-HMAC-SHA256"
         "&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request"
         "&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400"
         "&X-Amz-SignedHeaders=host%3Bx-amz-content-sha256%3Bx-amz-date")
expected_canonical = (
    "GET\n"
    "/test.txt\n"
    f"{query}\n"
    "host:examplebucket.s3.amazonaws.com\n"
    "x-amz-content-sha256:UNSIGNED-PAYLOAD\n"
    "x-amz-date:20130524T000000Z\n"
    "\n"
    "host;x-amz-content-sha256;x-amz-date\n"
    "UNSIGNED-PAYLOAD"
)
got = freepool.build_canonical_request("GET", "/test.txt", query, headers,
                                       sorted(headers))
assert got == expected_canonical, f"canonical request mismatch:\n{got!r}\nvs\n{expected_canonical!r}"
print("canonical request: OK (matches AWS docs example)")

# --- 2. presign determinism / structure ---
url1 = freepool.presign_url(
    "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
    "PUT", "https://examplebucket.s3.amazonaws.com", "/mybucket/a.txt",
    "us-east-1", 900, content_type="text/plain")
url2 = freepool.presign_url(
    "AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
    "PUT", "https://examplebucket.s3.amazonaws.com", "/mybucket/a.txt",
    "us-east-1", 900, content_type="text/plain")
# Same second -> identical; signature present and 64 hex chars.
import re
assert url1 == url2, "presign not deterministic within the same second"
m = re.search(r"X-Amz-Signature=([0-9a-f]{64})(&|$)", url1)
assert m, f"no 64-hex signature in URL: {url1}"
for param in ["X-Amz-Algorithm=AWS4-HMAC-SHA256", "X-Amz-Expires=900",
              "X-Amz-SignedHeaders="]:
    assert param in url1, f"missing {param}"
print("presign URL: OK (deterministic, 64-hex signature, required params)")

# --- 3. placement ---
import sqlite3
db = sqlite3.connect(":memory:")
db.executescript("""
    CREATE TABLE backends(name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT,
                          region TEXT, capacity_bytes INTEGER);
    CREATE TABLE files(id TEXT PRIMARY KEY, name TEXT, size INTEGER,
                       sha256 TEXT, content_type TEXT, backend TEXT,
                       bucket TEXT, obj_key TEXT, status TEXT, created_at INTEGER);
    INSERT INTO backends VALUES ('r2','https://r2.example','b','auto',1000);
    INSERT INTO backends VALUES ('b2','https://b2.example','b','us',1000);
    INSERT INTO backends VALUES ('u3','https://u3.example','b','us',100);
""")
# r2 and b2 both have 1000 free; first inserted wins the tie.
assert freepool.pick_backend(db, 100)[0] == "r2"
# Fill r2 with a completed 900-byte file -> b2 (1000 free) wins.
db.execute("INSERT INTO files VALUES ('x','f',900,NULL,'text/plain','r2','b','k','completed',1)")
db.commit()
assert freepool.pick_backend(db, 100)[0] == "b2"
# Nothing fits a 2000-byte file.
assert freepool.pick_backend(db, 2000) is None
print("placement (most-free-space): OK")

# --- 4. tiered placement (2026-12-14) ---
# Small files avoid Oracle (kept for large/hot); large files prefer it;
# effective capacity is 85% of nominal, and unexpired intents reserve space.
db2 = sqlite3.connect(":memory:")
db2.executescript("""
    CREATE TABLE backends(name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT,
                          region TEXT, capacity_bytes INTEGER);
    CREATE TABLE files(id TEXT PRIMARY KEY, name TEXT, size INTEGER,
                       sha256 TEXT, content_type TEXT, backend TEXT,
                       bucket TEXT, obj_key TEXT, status TEXT, created_at INTEGER,
                       version INTEGER DEFAULT 1, expires_at INTEGER,
                       deleted_at INTEGER);
    INSERT INTO backends VALUES ('r2','https://r2.example','b','auto',1000);
    INSERT INTO backends VALUES ('oracle','https://oracle.example','b','sg',2000);
""")
assert freepool.pick_backend(db2, 100)[0] == "r2", "small file should avoid oracle"
# Large file (>=100 MiB) with room on both: oracle wins.
db3 = sqlite3.connect(":memory:")
db3.executescript("""
    CREATE TABLE backends(name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT,
                          region TEXT, capacity_bytes INTEGER);
    CREATE TABLE files(id TEXT PRIMARY KEY, name TEXT, size INTEGER,
                       sha256 TEXT, content_type TEXT, backend TEXT,
                       bucket TEXT, obj_key TEXT, status TEXT, created_at INTEGER,
                       version INTEGER DEFAULT 1, expires_at INTEGER,
                       deleted_at INTEGER);
    INSERT INTO backends VALUES ('r2','https://r2.example','b','auto',1000000000);
    INSERT INTO backends VALUES ('oracle','https://oracle.example','b','sg',1000000000);
""")
assert freepool.pick_backend(db3, 150 * 1024 * 1024)[0] == "oracle"
# 85% write-stop: 850 of 1000 effective used -> a 100-byte file does not fit.
db4 = sqlite3.connect(":memory:")
db4.executescript("""
    CREATE TABLE backends(name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT,
                          region TEXT, capacity_bytes INTEGER);
    CREATE TABLE files(id TEXT PRIMARY KEY, name TEXT, size INTEGER,
                       sha256 TEXT, content_type TEXT, backend TEXT,
                       bucket TEXT, obj_key TEXT, status TEXT, created_at INTEGER,
                       version INTEGER DEFAULT 1, expires_at INTEGER,
                       deleted_at INTEGER);
    INSERT INTO backends VALUES ('r2','https://r2.example','b','auto',1000);
    INSERT INTO files VALUES ('x','f',800,NULL,'text/plain','r2','b','k','completed',1,1,NULL,NULL);
""")
assert freepool.pick_backend(db4, 100) is None, "85% cap should block at 800/1000 used"
assert freepool.pick_backend(db4, 50)[0] == "r2"
print("placement (tiered + 85% write-stop): OK")

print("ALL TESTS PASSED")
