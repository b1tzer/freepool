#!/usr/bin/env python3
"""v0.10.0 relay-upload e2e against the scratch instance (port 18080).

Proves: a device-targeted relay upload lands on the chosen backend
(disk AND s3 stand-in), the bytes on the pool-agent disk are
byte-identical, and a normal direct upload still works (best-fit).
Nothing here touches live.
"""
import hashlib
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request

BASE = "http://127.0.0.1:18080"
TOKEN = "test-token-100"
fails = []


def check(name, cond, detail=""):
    print(("PASS " if cond else "FAIL ") + name, detail if not cond else "")
    if not cond:
        fails.append(name)


def req(method, path, body=None, headers=None, raw=False):
    h = {"User-Agent": "freepool-verify/1.0", "Authorization": "Bearer " + TOKEN}
    if headers:
        h.update(headers)
    data = body if isinstance(body, bytes) else (json.dumps(body).encode() if body is not None else None)
    r = urllib.request.Request(BASE + path, data=data, method=method, headers=h)
    try:
        with urllib.request.urlopen(r, timeout=60) as resp:
            payload = resp.read()
            return resp.status, payload if raw else json.loads(payload or b"{}")
    except urllib.error.HTTPError as e:
        payload = e.read()
        try:
            return e.code, json.loads(payload or b"{}")
        except Exception:
            return e.code, payload


def main():
    # Relay upload to the disk backend (src-disk).
    data = os.urandom(12345)
    st, d = req("POST", "/api/upload-relay?backend=src-disk&name=relay-disk.bin",
                body=data, headers={"Content-Type": "application/octet-stream"})
    check("relay to src-disk 200", st == 200 and d.get("backend") == "src-disk", f"{st} {d}")
    fid = d.get("file_id", "")
    st, d2 = req("GET", f"/api/backends/src-disk/files")
    names = [f["name"] for f in d2.get("files", [])]
    check("relay file listed on src-disk", "relay-disk.bin" in names, names)
    ondisk = f"/home/hatch/v100-test/pool-src/{fid}"
    check("relay bytes on pool-agent disk identical",
          os.path.exists(ondisk) and hashlib.sha256(open(ondisk, "rb").read()).hexdigest() == hashlib.sha256(data).hexdigest(),
          ondisk)

    # Relay upload to the S3 stand-in backend (s3test).
    data2 = os.urandom(999)
    st, d = req("POST", "/api/upload-relay?backend=s3test&name=relay-s3.bin",
                body=data2, headers={"Content-Type": "application/octet-stream"})
    check("relay to s3test 200", st == 200 and d.get("backend") == "s3test", f"{st} {d}")
    fid2 = d.get("file_id", "")
    ondisk2 = f"/home/hatch/v100-test/pool-s3/{fid2}"
    check("relay bytes on s3test disk identical",
          os.path.exists(ondisk2) and hashlib.sha256(open(ondisk2, "rb").read()).hexdigest() == hashlib.sha256(data2).hexdigest(),
          ondisk2)

    # Relay errors.
    st, d = req("POST", "/api/upload-relay?backend=nope&name=x.bin",
                body=b"x", headers={"Content-Type": "application/octet-stream"})
    check("relay unknown backend rejected", st in (400, 404, 500, 507), f"{st} {d}")
    st, d = req("POST", "/api/upload-relay?backend=src-disk&name=x.bin",
                body=b"", headers={"Content-Type": "application/octet-stream"})
    check("relay empty body 411", st == 411, f"{st} {d}")

    # Normal direct upload (intent -> PUT -> complete) still works.
    direct = os.urandom(5000)
    st, intent = req("POST", "/api/upload-intent",
                     {"name": "direct.bin", "folder_id": "", "size": len(direct),
                      "content_type": "application/octet-stream"})
    check("direct intent 200", st == 200 and intent.get("upload_url"), f"{st} {intent}")
    r = urllib.request.Request(intent["upload_url"], data=direct, method="PUT",
                               headers={"Content-Type": "application/octet-stream",
                                        "User-Agent": "freepool-verify/1.0"})
    with urllib.request.urlopen(r, timeout=60) as resp:
        check("direct PUT 200", resp.status in (200, 201), resp.status)
    st, done = req("POST", "/api/complete", {"file_id": intent["file_id"]})
    check("direct complete 200", st == 200, f"{st} {done}")
    st, dl = req("GET", f"/api/download?id={intent['file_id']}", raw=True)
    check("direct download byte-identical",
          st == 200 and hashlib.sha256(dl).hexdigest() == hashlib.sha256(direct).hexdigest(), st)

    print(f"\n{len(fails)} failures: {fails}")
    sys.exit(1 if fails else 0)


main()
