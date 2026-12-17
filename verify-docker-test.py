#!/usr/bin/env python3
"""Full-chain verification for a FreePool Docker test stack.
Reads the API token from .env next to this script. Prints PASS/FAIL per step.
Usage: python3 verify-test.py
"""
import hashlib
import json
import os
import sys
import urllib.request
import urllib.error

HERE = os.path.dirname(os.path.abspath(__file__))
BASE = "http://127.0.0.1:18080"


def token():
    with open(os.path.join(HERE, ".env")) as f:
        for line in f:
            if line.startswith("FREEPOOL_TOKEN="):
                return line.strip().split("=", 1)[1]
    raise SystemExit("no FREEPOOL_TOKEN in .env")


TOKEN = token()
passed = []
failed = []


def check(name, ok, detail=""):
    (passed if ok else failed).append(name)
    print(("PASS " if ok else "FAIL ") + name + (" | " + str(detail) if detail else ""))


def req(method, path, body=None, headers=None, raw_url=None, follow=True):
    url = raw_url or (BASE + path)
    data = json.dumps(body).encode() if body is not None else None
    h = {"Authorization": "Bearer " + TOKEN}
    if data is not None:
        h["Content-Type"] = "application/json"
    if headers:
        h.update(headers)
    r = urllib.request.Request(url, data=data, headers=h, method=method)
    opener = urllib.request.build_opener(
        urllib.request.HTTPHandler()
    )
    if not follow:
        class NoRedir(urllib.request.HTTPRedirectHandler):
            def redirect_request(self, req, fp, code, msg, headers, newurl):
                return None
        opener = urllib.request.build_opener(NoRedir())
    try:
        with opener.open(r) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()


# 1. health (no auth)
s, b = req("GET", "/api/health")
check("health 200", s == 200, s)

# 2. pool-agent health on its test port
s, b = req("GET", "/api/health", raw_url="http://127.0.0.1:13900/health")
check("pool-agent health 200", s == 200, s)

# 3. login page loads
s, b = req("GET", "/", headers={"Authorization": ""})
check("login page 200", s == 200 and b"FreePool" in b, s)

# 4. auth-config public, both providers off (no creds seeded in test)
s, b = req("GET", "/api/auth-config")
d = json.loads(b)
check("auth-config false/false", s == 200 and d == {"github_enabled": False, "google_enabled": False}, d)

# 5. quota: single local-disk backend
s, b = req("GET", "/api/quota")
d = json.loads(b)
names = [x["name"] for x in d.get("backends", [])]
check("quota backends [local-disk]", s == 200 and names == ["local-disk"], names)

# 6. settings API masked, no secrets present
s, b = req("GET", "/api/settings")
d = json.loads(b)
check("settings 200 + no secret leaked", s == 200 and not d["github"]["has_secret"] and not d["google"]["has_secret"], s)

# 7. upload round-trip
payload = b"FreePool docker install.sh test file\n" * 100
sha = hashlib.sha256(payload).hexdigest()
s, b = req("POST", "/api/upload-intent", {"name": "test/hello.txt", "size": len(payload), "sha256": sha})
d = json.loads(b)
fid = d.get("file_id")
url = d.get("upload_url")
check("upload-intent ok", s == 200 and fid and url, (s, d.get("backend"), (url or "")[:60]))
# PUT direct to the presigned URL (public_endpoint http://localhost:13900)
put = urllib.request.Request(url, data=payload, method="PUT", headers={"Content-Type": "application/octet-stream"})
try:
    with urllib.request.urlopen(put) as resp:
        put_status = resp.status
except urllib.error.HTTPError as e:
    put_status = e.code
check("PUT to presigned URL 200", put_status == 200, put_status)
s, b = req("POST", "/api/complete", {"file_id": fid})
check("complete ok", s == 200, (s, b[:120]))
s, b = req("GET", "/api/download?id=" + fid)
check("download byte-identical", s == 200 and hashlib.sha256(b).hexdigest() == sha, (s, len(b)))
s, b = req("GET", "/api/files?prefix=test/")
d = json.loads(b)
check("file listed live", any(f["id"] == fid for f in d.get("files", [])), len(d.get("files", [])))

# 8. trash -> restore -> trash -> purge
s, b = req("DELETE", "/api/files/" + fid)
check("soft delete ok", s == 200, s)
s, b = req("GET", "/api/files?trash=1&prefix=test/")
d = json.loads(b)
check("file in trash", any(f["id"] == fid for f in d.get("files", [])), s)
s, b = req("POST", "/api/files/" + fid + "/restore")
check("restore ok", s == 200, s)
s, b = req("DELETE", "/api/files/" + fid)
check("soft delete again ok", s == 200, s)
s, b = req("POST", "/api/files/" + fid + "/purge")
check("purge ok", s == 200, (s, b[:120]))
s, b = req("GET", "/api/files?trash=1&prefix=test/")
d = json.loads(b)
check("trash empty after purge", d.get("files", []) == [], len(d.get("files", [])))

# 9. reconcile clean
s, b = req("POST", "/api/reconcile")
d = json.loads(b) if b else {}
check("reconcile 200", s == 200, (s, json.dumps(d)[:200]))

# 10. audit has entries
s, b = req("GET", "/api/audit?limit=5")
d = json.loads(b)
check("audit 200 + entries", s == 200 and len(d.get("entries", d.get("audit", []))) > 0, s)

print()
print("PASSED %d, FAILED %d" % (len(passed), len(failed)))
if failed:
    print("FAILED:", failed)
    sys.exit(1)
