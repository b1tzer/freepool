#!/usr/bin/env python3
"""Local API verification for FreePool v0.11.0 resumable multipart relay.

Runs against a LOCAL test instance (fresh SQLite + two scratch
pool-agent nodes), never against the live site. The environment is
started by start-v110-env.sh in this directory:

  ./start-v110-env.sh
  python3 verify-v110-local.py --base http://127.0.0.1:18080 --token test-token-110

Covers the new relay multipart endpoints end to end:
- 200 MB file via multipart relay to a disk backend (pinned) and to
  the S3 stand-in, byte-identical after complete.
- Simulated refresh: parts 1-3 uploaded, in-memory state dropped,
  resume re-read from the persisted progress file and continues
  from part 4 (no re-upload of parts 1-3).
- Abort removes the backend upload and expires the row.
- Wrong-ETag complete fails without publishing.
- Pending listing shows initiated + multipart rows; discard removes
  an initiated row and releases its reservation.
"""
import argparse
import hashlib
import json
import os
import random
import sys
import urllib.error
import urllib.request

fails = []
PART_SIZE = 32 * 1024 * 1024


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
        with urllib.request.urlopen(r, timeout=120) as resp:
            payload = resp.read()
            return resp.status, payload if raw else json.loads(payload or b"{}")
    except urllib.error.HTTPError as e:
        payload = e.read()
        try:
            return e.code, json.loads(payload or b"{}")
        except Exception:
            return e.code, payload


def raw_put(base, token, path, data):
    """Raw-bytes POST/PUT with a body (urllib sets Content-Length)."""
    h = {"User-Agent": "freepool-verify/1.0", "Content-Type": "application/octet-stream"}
    if token:
        h["Authorization"] = "Bearer " + token
    r = urllib.request.Request(base + path, data=data, method="POST", headers=h)
    try:
        with urllib.request.urlopen(r, timeout=180) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        payload = e.read()
        try:
            return e.code, json.loads(payload or b"{}")
        except Exception:
            return e.code, payload


def rand_bytes(n, seed):
    rnd = random.Random(seed)
    return bytes(rnd.randrange(256) for _ in range(n))


def multipart_upload(base, token, name, data, backend=None, resume_from=None, state_file=None):
    """Upload data via the relay multipart endpoints. resume_from is a
    persisted state dict {file_id, upload_id, done: [{part_number,
    etag}]} mimicking the browser's localStorage entry; when given,
    only the missing parts are uploaded. Returns (file_id, state)."""
    total_parts = (len(data) + PART_SIZE - 1) // PART_SIZE
    if resume_from is None:
        body = {"name": name, "size": len(data), "parts": total_parts,
                "content_type": "application/octet-stream"}
        if backend:
            body["backend"] = backend
        st, res = req(base, token, "POST", "/api/multipart/start", body)
        assert st == 200, f"multipart start {st}: {res}"
        state = {"file_id": res["file_id"], "upload_id": res["upload_id"],
                 "name": name, "size": len(data), "done": []}
    else:
        state = dict(resume_from)
        state["done"] = list(resume_from["done"])
    done = {d["part_number"]: d["etag"] for d in state["done"]}
    for n in range(1, total_parts + 1):
        if n in done:
            continue
        part = data[(n - 1) * PART_SIZE:n * PART_SIZE]
        st, res = raw_put(base, token,
                          f"/api/multipart/part?file_id={state['file_id']}&part_number={n}&upload_id={state['upload_id']}",
                          part)
        assert st == 200, f"part {n} {st}: {res}"
        assert res.get("etag"), f"part {n} returned no etag: {res}"
        done[n] = res["etag"]
        state["done"] = [{"part_number": k, "etag": done[k]} for k in sorted(done)]
        if state_file:
            with open(state_file, "w") as fh:
                json.dump(state, fh)
    st, res = req(base, token, "POST", "/api/multipart/complete",
                  {"file_id": state["file_id"], "upload_id": state["upload_id"],
                   "parts": state["done"]})
    assert st == 200, f"multipart complete {st}: {res}"
    return state["file_id"], state


def download(base, token, file_id):
    st, payload = req(base, token, "GET", f"/api/download?id={file_id}", raw=True)
    assert st == 200, f"download {st}: {payload[:200]}"
    return payload


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default="http://127.0.0.1:18080")
    ap.add_argument("--token", default="test-token-110")
    ap.add_argument("--workdir", default="/tmp/v110/verify")
    args = ap.parse_args()
    base, token = args.base, args.token
    os.makedirs(args.workdir, exist_ok=True)

    st, health = req(base, token, "GET", "/api/health")
    check("health 200", st == 200, health)

    # Add the S3 stand-in backend via the API (the real user flow).
    st, s3 = req(base, token, "POST", "/api/backends",
                 {"kind": "s3", "name": "s3test", "endpoint": "http://127.0.0.1:3903",
                  "bucket": "s3test", "region": "auto", "access_key": "ak-s3",
                  "secret": "sk-s3", "capacity_bytes": 1073741824})
    check("add s3test backend", st in (200, 201), f"{st} {s3}")
    st, backends = req(base, token, "GET", "/api/backends")
    names = [b["name"] for b in backends.get("backends", [])]
    check("backends src-disk + s3test", "src-disk" in names and "s3test" in names, names)

    # --- 200 MB file to the disk backend, with a simulated refresh ---
    data = rand_bytes(200 * 1024 * 1024 + 12345, 1101)
    want_sha = hashlib.sha256(data).hexdigest()
    state_file = os.path.join(args.workdir, "disk-resume.json")
    if os.path.exists(state_file):
        os.remove(state_file)
    # Phase 1: start + upload parts 1-3 only, persisting after each.
    total_parts = (len(data) + PART_SIZE - 1) // PART_SIZE
    st, res = req(base, token, "POST", "/api/multipart/start",
                  {"name": "disk-200.bin", "size": len(data), "parts": total_parts,
                   "content_type": "application/octet-stream", "backend": "src-disk"})
    check("multipart start pinned to src-disk", st == 200 and res.get("backend") == "src-disk", res)
    state = {"file_id": res["file_id"], "upload_id": res["upload_id"],
             "name": "disk-200.bin", "size": len(data), "done": []}
    for n in (1, 2, 3):
        part = data[(n - 1) * PART_SIZE:n * PART_SIZE]
        st, r = raw_put(base, token,
                        f"/api/multipart/part?file_id={state['file_id']}&part_number={n}&upload_id={state['upload_id']}",
                        part)
        assert st == 200, f"phase1 part {n} {st}: {r}"
        state["done"].append({"part_number": n, "etag": r["etag"]})
        with open(state_file, "w") as fh:
            json.dump(state, fh)
    check("phase 1: 3 parts uploaded + persisted", len(state["done"]) == 3)
    # The row is visible in pending while unfinished.
    st, pend = req(base, token, "GET", "/api/uploads/pending")
    ids = {u["id"]: u["status"] for u in pend.get("uploads", [])}
    check("pending lists unfinished multipart row", ids.get(state["file_id"]) == "multipart", ids)
    # Phase 2 (simulated refresh): drop in-memory state, re-read the
    # persisted progress, resume — parts 1-3 must NOT re-upload.
    with open(state_file) as fh:
        resumed = json.load(fh)
    fid, _ = multipart_upload(base, token, "disk-200.bin", data, resume_from=resumed,
                              state_file=state_file)
    check("resume completes after refresh", fid == state["file_id"])
    got = download(base, token, fid)
    check("disk 200 MB byte-identical", hashlib.sha256(got).hexdigest() == want_sha,
          f"got {len(got)} bytes")
    st, pend = req(base, token, "GET", "/api/uploads/pending")
    ids = [u["id"] for u in pend.get("uploads", [])]
    check("completed upload leaves pending", fid not in ids)

    # --- 200 MB file to the S3 stand-in, no interruption ---
    data2 = rand_bytes(200 * 1024 * 1024 + 777, 1102)
    want2 = hashlib.sha256(data2).hexdigest()
    fid2, _ = multipart_upload(base, token, "s3-200.bin", data2, backend="s3test")
    got2 = download(base, token, fid2)
    check("s3 200 MB byte-identical", hashlib.sha256(got2).hexdigest() == want2,
          f"got {len(got2)} bytes")
    st, files = req(base, token, "GET", "/api/backends/s3test/files")
    names2 = [f["name"] for f in files.get("files", [])]
    check("s3 backend file list holds s3-200.bin", "s3-200.bin" in names2, names2)

    # --- abort: start, one part, abort; row expired, object absent ---
    st, res = req(base, token, "POST", "/api/multipart/start",
                  {"name": "abort.bin", "size": 100 * 1024 * 1024, "parts": 4,
                   "content_type": "application/octet-stream", "backend": "src-disk"})
    assert st == 200, res
    afid, aup = res["file_id"], res["upload_id"]
    st, r = raw_put(base, token,
                    f"/api/multipart/part?file_id={afid}&part_number=1&upload_id={aup}",
                    rand_bytes(PART_SIZE, 1103))
    check("abort setup: part 1 uploaded", st == 200, r)
    st, r = req(base, token, "POST", "/api/multipart/abort",
                {"file_id": afid, "upload_id": aup})
    check("abort returns 200", st == 200, r)
    st, pend = req(base, token, "GET", "/api/uploads/pending")
    ids = [u["id"] for u in pend.get("uploads", [])]
    check("aborted upload leaves pending", afid not in ids)
    st, r = raw_put(base, token,
                    f"/api/multipart/part?file_id={afid}&part_number=2&upload_id={aup}",
                    rand_bytes(1024, 1104))
    check("part after abort fails", st in (409, 410), f"{st} {r}")

    # --- wrong ETag complete fails without publishing ---
    st, res = req(base, token, "POST", "/api/multipart/start",
                  {"name": "badetag.bin", "size": 64 * 1024 * 1024, "parts": 2,
                   "content_type": "application/octet-stream", "backend": "src-disk"})
    assert st == 200, res
    bfid, bup = res["file_id"], res["upload_id"]
    etags = []
    for n in (1, 2):
        part = rand_bytes(PART_SIZE, 1105 + n)
        st, r = raw_put(base, token,
                        f"/api/multipart/part?file_id={bfid}&part_number={n}&upload_id={bup}",
                        part)
        assert st == 200, r
        etags.append(r["etag"])
    st, r = req(base, token, "POST", "/api/multipart/complete",
                {"file_id": bfid, "upload_id": bup,
                 "parts": [{"part_number": 1, "etag": '"deadbeefdeadbeefdeadbeefdeadbeef"'},
                           {"part_number": 2, "etag": etags[1]}]})
    check("wrong-etag complete fails 502", st == 502, f"{st} {r}")
    st, pend = req(base, token, "GET", "/api/uploads/pending")
    ids = {u["id"]: u["status"] for u in pend.get("uploads", [])}
    check("wrong-etag row stays multipart", ids.get(bfid) == "multipart", ids)
    # Clean up the bad upload so it does not hold a reservation.
    st, r = req(base, token, "POST", "/api/multipart/abort",
                {"file_id": bfid, "upload_id": bup})
    check("cleanup abort bad-etag upload", st == 200, r)

    # --- stuck single-PUT intent: pending lists it, discard frees it ---
    # (500 MB here: the scratch backends are 1 GiB, so a 1.7 GB intent
    # would 507; the flow is the same as the user's stuck ISO case.)
    st, intent = req(base, token, "POST", "/api/upload-intent",
                     {"name": "stuck.iso", "folder_id": "", "size": 500_000_000,
                      "content_type": "application/octet-stream"})
    check("stuck intent created (ISO case)", st == 200, intent)
    sifid = intent["file_id"]
    st, pend = req(base, token, "GET", "/api/uploads/pending")
    ids = {u["id"]: u["status"] for u in pend.get("uploads", [])}
    check("pending lists stuck initiated row", ids.get(sifid) == "initiated", ids)
    st, quota = req(base, token, "GET", "/api/quota")
    reserved = {b["name"]: b.get("reserved_bytes", 0) for b in quota.get("backends", [])}
    check("reservation held before discard", sum(reserved.values()) >= 500_000_000, reserved)
    st, r = req(base, token, "POST", "/api/uploads/discard", {"file_id": sifid})
    check("discard stuck intent", st == 200, r)
    st, pend = req(base, token, "GET", "/api/uploads/pending")
    ids = [u["id"] for u in pend.get("uploads", [])]
    check("discarded intent leaves pending", sifid not in ids)
    st, quota = req(base, token, "GET", "/api/quota")
    reserved = {b["name"]: b.get("reserved_bytes", 0) for b in quota.get("backends", [])}
    check("reservation released after discard", reserved.get("src-disk", 0) == 0, reserved)

    print(f"\n{len(fails)} failures: {fails}" if fails else "\nALL CHECKS PASSED")
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
