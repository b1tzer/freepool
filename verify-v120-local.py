#!/usr/bin/env python3
"""API-level final-state check for FreePool v0.12.0 (scratch env).

The jsdom repro (repro-v120.js) drives the UI queue; this script only
confirms the server-side aftermath: health, backends, an empty pending
list, and the completed test files present with the right sizes.
Usage: FREEPOOL_TOKEN=test-token-120 python3 verify-v120-local.py
"""
import hashlib
import json
import os
import sys
import urllib.request

BASE = "http://127.0.0.1:18080"
TOKEN = os.environ.get("FREEPOOL_TOKEN", "test-token-120")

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
        with urllib.request.urlopen(r, timeout=30) as resp:
            return resp.status, json.loads(resp.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"null")


def main():
    st, health = req("GET", "/api/health")
    check("health 200", st == 200, health)
    st, backends = req("GET", "/api/backends")
    names = [b["name"] for b in backends.get("backends", [])]
    check("src-disk backend present", "src-disk" in names, names)
    st, pend = req("GET", "/api/uploads/pending")
    uploads = pend.get("uploads", [])
    check("pending empty", len(uploads) == 0, uploads)
    st, files = req("GET", "/api/backends/src-disk/files")
    listed = {f["name"]: f for f in files.get("files", [])}
    # Expected completed uploads from the jsdom repro (suffix varies per
    # run, so match by prefix + size class instead of exact names).
    want = {
        "q-a1-": 105 * 1024 * 1024 + 11,
        "q-a2-": 105 * 1024 * 1024 + 22,
        "q-a3-": 105 * 1024 * 1024 + 33,
        "q-a4-": 110 * 1024 * 1024 + 123,
        "q-a5-": 105 * 1024 * 1024 + 7,
        "q-resume-": 110 * 1024 * 1024 + 99,
        "q-fail-": 110 * 1024 * 1024 + 55,
        "q-dev-a-": 5000,
        "q-dev-b-": 8000,
        "q-dev-c-": 12000,
    }
    for prefix, size in want.items():
        match = [f for n, f in listed.items() if n.startswith(prefix)]
        check(f"file {prefix}* present with size {size}",
              len(match) == 1 and match[0]["size"] == size,
              [(f["name"], f["size"]) for f in match])
    # Nothing from the cancelled/discarded runs should exist as a file.
    for prefix in ("q-cancel-", "q-queue-"):
        match = [n for n in listed if n.startswith(prefix)]
        check(f"no completed file from {prefix}*", len(match) == 0, match)
    print(f"\nCHECKS: {passes} pass, {fails} fail")
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
