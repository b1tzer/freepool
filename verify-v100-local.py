#!/usr/bin/env python3
"""Local API verification for FreePool v0.10.0 backend endpoints
(per-device files, S3 test, file rename, pinned upload-intent).

Runs against a LOCAL test instance (fresh SQLite + two scratch
pool-agent nodes), never against the live site. The environment is
started by start-v100-env.sh in this directory:

  ./start-v100-env.sh
  python3 verify-v100-local.py --base http://127.0.0.1:18080 --token test-token-100

Seeds: photo-test.jpg + notes.txt on src-disk (best-fit), then adds
an S3 backend "s3test" (pool-agent on 3903 as the S3 stand-in) via
the API and uploads s3-file.txt pinned to it. Checks the new
endpoints and the isolation between the two backends' file lists.
"""
import argparse
import hashlib
import json
import sys
import urllib.error
import urllib.request

fails = []


def check(name, cond, detail=""):
    print(("PASS" if cond else "FAIL"), name, str(detail)[:220])
    if not cond:
        fails.append(name)


def req(base, token, method, path, body=None, headers=None, raw=False):
    h = {"User-Agent": "freepool-verify/1.0"}
    if token:
        h["Authorization"] = "Bearer " + token
    if headers:
        h.update(headers)
    data = json.dumps(body).encode() if body is not None else None
    if data:
        h["Content-Type"] = "application/json"
    r = urllib.request.Request(base + path, data=data, method=method, headers=h)
    try:
        with urllib.request.urlopen(r, timeout=60) as resp:
            payload = resp.read()
            return resp.status, resp.headers.get("Content-Type", ""), payload if raw else json.loads(payload or b"{}")
    except urllib.error.HTTPError as e:
        payload = e.read()
        try:
            return e.code, e.headers.get("Content-Type", ""), json.loads(payload or b"{}")
        except Exception:
            return e.code, e.headers.get("Content-Type", ""), payload


def upload(base, token, name, data, backend=None):
    body = {"name": name, "folder_id": "", "size": len(data), "content_type": "application/octet-stream"}
    if backend:
        body["backend"] = backend
    st, _, intent = req(base, token, "POST", "/api/upload-intent", body)
    assert st == 200, f"intent {st}: {intent}"
    if intent.get("dedup"):
        return intent["file_id"], True
    r = urllib.request.Request(intent["upload_url"], data=data, method="PUT",
                               headers={"Content-Type": "application/octet-stream",
                                        "User-Agent": "freepool-verify/1.0"})
    with urllib.request.urlopen(r, timeout=60) as resp:
        assert resp.status in (200, 201), resp.status
    st, _, done = req(base, token, "POST", "/api/complete", {"file_id": intent["file_id"]})
    assert st == 200, f"complete {st}: {done}"
    return intent["file_id"], False


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default="http://127.0.0.1:18080")
    ap.add_argument("--token", default="test-token-100")
    args = ap.parse_args()
    base, token = args.base, args.token

    st, _, health = req(base, token, "GET", "/api/health")
    check("health 200", st == 200, health)

    # Seed files on src-disk (best-fit: the only backend so far).
    photo = b"\xff\xd8\xff fake jpeg " * 100
    notes = b"hello freepool v100\n" * 10
    photo_id, _ = upload(base, token, "photo-test.jpg", photo)
    notes_id, _ = upload(base, token, "notes.txt", notes)
    check("seed uploads completed", bool(photo_id and notes_id))

    # Per-device files: src-disk lists exactly the two seeded files.
    st, _, d = req(base, token, "GET", "/api/backends/src-disk/files")
    names = [f["name"] for f in d.get("files", [])]
    check("GET backend files 200 + totals", st == 200 and d.get("total_files") == 2
          and d.get("total_bytes") == len(photo) + len(notes), d)
    check("src-disk files = photo + notes", names == ["notes.txt", "photo-test.jpg"] or set(names) == {"photo-test.jpg", "notes.txt"}, names)
    check("file rows carry virtual path", all(f.get("path") for f in d.get("files", [])), d["files"][0].get("path"))

    # S3 connectivity test against the pool-agent stand-in (no preset
    # for a 127.0.0.1 endpoint; the preset branch is covered by the
    # backend unit tests).
    st, _, t = req(base, token, "POST", "/api/backends/test", {
        "endpoint": "http://127.0.0.1:3903", "bucket": "s3test", "region": "auto",
        "access_key": "ak-s3", "secret": "sk-s3"})
    check("POST /api/backends/test reachable", st == 200 and t.get("reachable") is True
          and t.get("object_count") == 0 and t.get("used_bytes") == 0, t)
    check("test: no preset for 127.0.0.1", "capacity_preset" not in t, t)
    st, _, t2 = req(base, token, "POST", "/api/backends/test", {
        "endpoint": "http://127.0.0.1:3903", "bucket": "no-such-bucket", "region": "auto",
        "access_key": "ak-s3", "secret": "sk-s3"})
    check("test: bad bucket -> reachable false + error", st == 200 and t2.get("reachable") is False
          and bool(t2.get("error")), t2)
    st, _, t3 = req(base, token, "POST", "/api/backends/test", {
        "endpoint": "http://127.0.0.1:3903", "bucket": "s3test", "region": "auto",
        "access_key": "ak-s3", "secret": ""})
    check("test: missing secret -> 400", st == 400, t3)

    # Add the S3 backend via the API (save probes the bucket).
    st, _, added = req(base, token, "POST", "/api/backends", {
        "kind": "s3", "name": "s3test", "endpoint": "http://127.0.0.1:3903",
        "bucket": "s3test", "region": "auto", "access_key": "ak-s3", "secret": "sk-s3",
        "capacity_bytes": 209715200})
    check("add S3 backend via API", st in (200, 201), added)

    # Pinned upload: s3-file.txt goes to s3test, not src-disk.
    s3data = b"s3 pinned file\n" * 20
    s3_id, _ = upload(base, token, "s3-file.txt", s3data, backend="s3test")
    st, _, d = req(base, token, "GET", "/api/backends/s3test/files")
    check("s3test files = only s3-file.txt", st == 200 and [f["name"] for f in d.get("files", [])] == ["s3-file.txt"], d)
    st, _, d = req(base, token, "GET", "/api/backends/src-disk/files")
    check("src-disk still only photo + notes", st == 200 and d.get("total_files") == 2, d)

    # S3 check now returns used space.
    st, _, c = req(base, token, "POST", "/api/backends/s3test/check", {})
    check("S3 check returns used_bytes + object_count", st == 200 and c.get("reachable") is True
          and c.get("used_bytes") == len(s3data) and c.get("object_count") == 1, c)

    # File rename (metadata only).
    st, _, rn = req(base, token, "POST", f"/api/files/{notes_id}/rename", {"name": "notes-renamed.txt"})
    check("rename file ok", st == 200 and rn.get("name") == "notes-renamed.txt", rn)
    st, _, d = req(base, token, "GET", "/api/backends/src-disk/files")
    check("renamed name shows in device list",
          "notes-renamed.txt" in [f["name"] for f in d.get("files", [])], d)
    st, _, rn2 = req(base, token, "POST", "/api/files/does-not-exist/rename", {"name": "x.txt"})
    check("rename unknown file -> 404", st == 404, rn2)
    st, _, rn3 = req(base, token, "POST", f"/api/files/{notes_id}/rename", {"name": ""})
    check("rename empty name -> 400", st == 400, rn3)

    # Pinned upload to an unknown backend is refused (backend maps
    # the lookup error to 500; the UI surfaces the server message).
    st, _, bad = req(base, token, "POST", "/api/upload-intent", {
        "name": "x.bin", "folder_id": "", "size": 3, "content_type": "application/octet-stream",
        "backend": "nope"})
    check("intent with unknown backend rejected", st in (400, 404, 500, 507), bad)

    # Download round-trip for the pinned file (byte-identical).
    st, _, dl = req(base, token, "GET", f"/api/download?id={s3_id}", raw=True)
    check("pinned file downloads byte-identical", st == 200 and hashlib.sha256(dl).hexdigest() == hashlib.sha256(s3data).hexdigest(), st)

    print(f"\n{len(fails)} failures: {fails}")
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
