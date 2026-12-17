#!/usr/bin/env python3
"""Live public-URL verification for files.xpro.wang after the Docker migration.
Reads the API token from /srv/freepool/freepool.env. Leaves no files behind:
the test file is purged at the end. Usage: python3 public-live-verify.py
"""
import hashlib
import json
import os
import sys
import urllib.request
import urllib.error

BASE = "https://files.xpro.wang"
ENV = "/srv/freepool/freepool.env"


def token():
    with open(ENV) as f:
        for line in f:
            if line.startswith("FREEPOOL_TOKEN="):
                return line.strip().split("=", 1)[1]
    raise SystemExit("no FREEPOOL_TOKEN in freepool.env")


TOKEN = token()
failed = []


def check(name, ok, detail=""):
    if not ok:
        failed.append(name)
    print(("PASS " if ok else "FAIL ") + name + (" | " + str(detail) if detail else ""))


def req(method, path, body=None, headers=None, follow=True):
    url = BASE + path
    data = json.dumps(body).encode() if body is not None else None
    h = {"Authorization": "Bearer " + TOKEN,
         # Cloudflare in front of files.xpro.wang blocks Python-urllib's
         # default User-Agent with 403; a browser UA passes.
         "User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"}
    if data is not None:
        h["Content-Type"] = "application/json"
    if headers:
        h.update(headers)
    r = urllib.request.Request(url, data=data, headers=h, method=method)
    if not follow:
        class NoRedir(urllib.request.HTTPRedirectHandler):
            def redirect_request(self, req, fp, code, msg, hdrs, newurl):
                return None
        opener = urllib.request.build_opener(NoRedir())
    else:
        opener = urllib.request.build_opener()
    try:
        with opener.open(r) as resp:
            return resp.status, resp.read(), resp.headers
    except urllib.error.HTTPError as e:
        return e.code, e.read(), e.headers


s, b, _ = req("GET", "/api/health")
check("public health 200", s == 200, s)

s, b, h = req("GET", "/auth/github", follow=False)
loc = h.get("Location", "")
check("github redirect to github.com", s == 302 and "github.com/login/oauth/authorize" in loc, s)
check("github redirect_uri is files.xpro.wang https callback",
      "redirect_uri=https%3A%2F%2Ffiles.xpro.wang%2Fauth%2Fgithub%2Fcallback" in loc, loc[:120])

s, b, h = req("GET", "/auth/google", follow=False)
loc = h.get("Location", "")
check("google redirect to accounts.google.com", s == 302 and "accounts.google.com" in loc, s)
check("google redirect_uri is files.xpro.wang https callback",
      "redirect_uri=https%3A%2F%2Ffiles.xpro.wang%2Fauth%2Fgoogle%2Fcallback" in loc, loc[:120])

s, b, _ = req("GET", "/")
check("login page 200", s == 200 and b"FreePool" in b, s)

payload = b"FreePool docker live-migration test\n" * 50
sha = hashlib.sha256(payload).hexdigest()
s, b, _ = req("POST", "/api/upload-intent", {"name": "live-test/docker-migration.txt", "size": len(payload), "sha256": sha})
d = json.loads(b)
fid, url, backend = d.get("file_id"), d.get("upload_url"), d.get("backend")
check("upload-intent ok", s == 200 and fid and url, (s, backend))
put = urllib.request.Request(url, data=payload, method="PUT", headers={"Content-Type": "application/octet-stream", "User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"})
try:
    with urllib.request.urlopen(put) as resp:
        put_status = resp.status
except urllib.error.HTTPError as e:
    put_status = e.code
check("PUT to presigned URL 200", put_status == 200, (put_status, backend))
s, b, _ = req("POST", "/api/complete", {"file_id": fid})
check("complete ok", s == 200, (s, b[:100]))
s, b, h = req("GET", "/api/download?id=" + fid, follow=False)
loc = h.get("Location", "")
check("download redirects to backend", s == 302 and loc.startswith("http"), (s, loc[:80]))
# Follow the 302 WITHOUT the Bearer token: urllib would otherwise forward
# FreePool's Authorization header to U3, which rejects two auth methods.
dl = urllib.request.Request(loc, method="GET", headers={"User-Agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"})
try:
    with urllib.request.urlopen(dl) as resp:
        dl_status, dl_body = resp.status, resp.read()
except urllib.error.HTTPError as e:
    dl_status, dl_body = e.code, e.read()
check("download byte-identical via public URL", dl_status == 200 and hashlib.sha256(dl_body).hexdigest() == sha, (dl_status, len(dl_body), backend))
s, b, _ = req("DELETE", "/api/files/" + fid)
check("soft delete ok", s == 200, s)
s, b, _ = req("POST", "/api/files/" + fid + "/purge")
check("purge ok", s == 200, (s, b[:100]))
s, b, _ = req("GET", "/api/files?prefix=live-test/")
check("live-test prefix empty after purge", json.loads(b).get("files", []) == [], s)
s, b, _ = req("POST", "/api/reconcile")
check("reconcile 200", s == 200, s)
s, b, _ = req("GET", "/api/files")
check("live files 0 at end", json.loads(b).get("files", []) == [], s)

print()
print("FAILED %d: %s" % (len(failed), failed) if failed else "ALL PASSED")
sys.exit(1 if failed else 0)
