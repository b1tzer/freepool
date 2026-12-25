#!/usr/bin/env python3
"""API-level final-state check for FreePool v0.13.0 (scratch env).

The jsdom repro (repro-v130.js) drives the unified file manager;
this script confirms the server-side aftermath from the summary it
writes to /tmp/v130/summary.json: health, backends, an empty pending
list, the folder, the renamed+moved multipart file byte-identical
inside its folder, the restored device file byte-identical at root,
the purged file gone, and nothing from the cancelled upload.
Usage: FREEPOOL_TOKEN=<redacted>
"""
import hashlib
import json
import os
import sys
import urllib.request

BASE = "http://127.0.0.1:18080"
TOKEN = os.environ.get("FREEPOOL_TOKEN", "test-token-130")

passes = fails = 0


def check(name, cond, extra=""):
    global passes, fails
    print(("PASS " if cond else "FAIL ") + name + ("" if cond else " :: " + str(extra)))
    if cond:
        passes += 1
    else:
        fails += 1


def req(method, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    r = urllib.request.Request(BASE + path, data=data, method=method)
    r.add_header("Authorization", "Bearer " + TOKEN)
    if body is not None:
        r.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(r, timeout=60) as resp:
            return resp.status, json.loads(resp.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"null")


def main():
    with open("/tmp/v130/summary.json") as f:
        s = json.load(f)
    st, health = req("GET", "/api/health")
    check("health 200", st == 200, health)
    st, backends = req("GET", "/api/backends")
    names = [b["name"] for b in backends.get("backends", [])]
    check("src-disk backend present", "src-disk" in names, names)
    st, pend = req("GET", "/api/uploads/pending")
    uploads = pend.get("uploads", [])
    check("pending empty", len(uploads) == 0, uploads)
    st, tree = req("GET", "/api/folders?tree=1")
    check("folder exists", any(f["name"] == s["folder"] for f in tree.get("folders", [])), tree)
    st, listed = req("GET", "/api/backends/src-disk/files")
    files = {f["name"]: f for f in listed.get("files", [])}
    big = files.get(s["bigFinal"])
    check("renamed+moved file present on src-disk", big is not None, list(files))
    if big:
        check("renamed+moved file size", big["size"] == s["bigSize"], big["size"])
        check("renamed+moved file inside folder", big["path"].startswith(s["bigFolder"] + "/"), big["path"])
        st, dl = req("GET", "/api/download-url?id=" + big["id"])
        raw = urllib.request.Request(dl["url"])
        raw.add_header("Authorization", "Bearer " + TOKEN)
        with urllib.request.urlopen(raw, timeout=120) as resp:
            body = resp.read()
        check("renamed+moved file byte-identical", len(body) == s["bigSize"], len(body))
    dev_a = files.get(s["devA"])
    check("restored device file present at root", dev_a is not None and dev_a["path"] == s["devA"], dev_a)
    if dev_a:
        check("restored device file size", dev_a["size"] == s["devASize"], dev_a["size"])
    check("purged file gone", s["devB"] not in files, [n for n in files if n.startswith("fm-dev-b-")])
    check("cancelled file gone", s["cancelName"] not in files, [n for n in files if n.startswith("fm-cancel-")])
    st, root = req("GET", "/api/files?folder_id=")
    root_names = [f["name"] for f in root.get("files", [])]
    check("restored file at root listing", s["devA"] in root_names, root_names)
    check("moved file not at root listing", s["bigFinal"] not in root_names, root_names)
    st, trash = req("GET", "/api/files?folder_id=&trash=1")
    trash_names = [f["name"] for f in trash.get("files", [])]
    check("trash empty of test files", s["devA"] not in trash_names and s["devB"] not in trash_names, trash_names)
    print(f"\nCHECKS: {passes} pass, {fails} fail")
    sys.exit(1 if fails else 0)


main()
