#!/usr/bin/env python3
"""Local verification for FreePool v0.8.0 (web-UI device management).

Runs against a LOCAL test instance (fresh SQLite + three scratch
pool-agent nodes), never against the live site. The environment is
started by start-v080-env.sh in this directory:

  ./start-v080-env.sh        # pool-agents on 3901/3902/3903, freepool on 18080
  python3 verify-v080-local.py --base http://127.0.0.1:18080 --token test-token-080

Checks: backends list/add/check/docker-command, S3 add against a
pool-agent-as-S3 stand-in, dead-endpoint rejection, upload ->
download byte-identical, non-empty delete refusal (409), migrate-
then-delete with a fixed destination (writes 503 while the job
runs, reads allowed), trash file migrates with deleted_at
preserved, force-delete discards the rows but leaves the remote
objects on the node, migration cancel, and the restart
seed-only-if-empty behaviour (a UI-added backend survives a restart
while backends.json's deleted seed backend does NOT come back).
"""
import argparse
import hashlib
import json
import os
import re
import sys
import time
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
            ct = resp.headers.get("Content-Type", "")
            return resp.status, ct, payload if raw else json.loads(payload or b"{}")
    except urllib.error.HTTPError as e:
        payload = e.read()
        try:
            return e.code, e.headers.get("Content-Type", ""), json.loads(payload or b"{}")
        except Exception:
            return e.code, e.headers.get("Content-Type", ""), payload


def upload(base, tok, name, data, folder_id=""):
    code, _, intent = req(base, tok, "POST", "/api/upload-intent",
                          {"name": name, "folder_id": folder_id, "size": len(data),
                           "content_type": "application/octet-stream"})
    assert code == 200 and intent.get("upload_url"), f"intent failed: {code} {intent}"
    file_id = intent["file_id"]
    put = urllib.request.Request(intent["upload_url"], data=data, method="PUT",
                                 headers={"Content-Type": "application/octet-stream",
                                          "User-Agent": "freepool-verify/1.0"})
    with urllib.request.urlopen(put, timeout=120) as resp:
        assert resp.status == 200, f"PUT failed: {resp.status}"
    code, _, d = req(base, tok, "POST", "/api/complete", {"file_id": file_id})
    assert code == 200, f"complete failed: {code} {d}"
    return file_id


def download(base, tok, file_id):
    code, _, d = req(base, tok, "GET", f"/api/download-url?id={file_id}")
    assert code == 200 and d.get("url"), f"download-url failed: {code} {d}"
    with urllib.request.urlopen(
            urllib.request.Request(d["url"], headers={"User-Agent": "freepool-verify/1.0"}),
            timeout=120) as resp:
        return resp.read()


def wait_job(base, tok, job_id, timeout=120):
    deadline = time.time() + timeout
    while time.time() < deadline:
        code, _, d = req(base, tok, "GET", f"/api/migrations/{job_id}")
        if code == 200:
            job = d.get("job", {})
            if job.get("state") != "running":
                return job
        time.sleep(0.2)
    raise AssertionError(f"job {job_id} did not finish in {timeout}s")


def backend_names(base, tok):
    code, _, d = req(base, tok, "GET", "/api/backends")
    assert code == 200, f"list backends failed: {code} {d}"
    return [b["name"] for b in d.get("backends", [])]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default="http://127.0.0.1:18080")
    ap.add_argument("--token", default="test-token-080")
    ap.add_argument("--pool-s3-dir", default="/home/hatch/v080-test/pool-s3")
    ap.add_argument("--restarted", action="store_true",
                    help="run only the restart checks (after restarting freepool)")
    args = ap.parse_args()
    base, tok = args.base, args.token

    if args.restarted:
        names = backend_names(base, tok)
        check("restart: dst-disk + s3b survive", sorted(names) == ["dst-disk", "s3b"], names)
        check("restart: deleted src-disk does NOT come back", "src-disk" not in names)
        code, _, d = req(base, tok, "GET", "/api/migrations")
        check("restart: migration history kept", code == 200 and len(d.get("jobs", [])) >= 2, d)
        print()
        if fails:
            print(f"{len(fails)} FAILURES: {fails}")
            sys.exit(1)
        print("RESTART CHECKS PASSED")
        return

    # --- 1. seeded list: one disk backend from backends.json ---
    code, _, d = req(base, tok, "GET", "/api/backends")
    check("seeded list has src-disk only", code == 200 and [b["name"] for b in d.get("backends", [])] == ["src-disk"], d)
    src = d["backends"][0] if d.get("backends") else {}
    check("src-disk kind disk + up", src.get("kind") == "disk" and src.get("is_up") is True, src)

    # --- 2. add a disk backend via the API ---
    code, _, d = req(base, tok, "POST", "/api/backends",
                     {"kind": "disk", "name": "dst-disk", "endpoint": "http://127.0.0.1:3902",
                      "capacity_bytes": 104857600})
    check("add dst-disk 201", code == 201 and d.get("docker_command"), f"{code} {d}")
    cmd = d.get("docker_command", "")
    check("docker command shape", all(s in cmd for s in [
        "ghcr.io/b1tzer/pool-agent:0.4.1", "-p 3900:3900", "-e POOL_ADDR=:3900",
        "-e POOL_DIR=/data", "-e POOL_BUCKET=pool", "-e POOL_ACCESS_KEY=",
        "-e POOL_SECRET_KEY=", "-e POOL_CAPACITY_BYTES=104857600", "-v /srv/pool:/data"]), cmd)
    code, _, d = req(base, tok, "GET", "/api/backends/dst-disk/docker-command")
    check("docker-command re-renders", code == 200 and "POOL_ACCESS_KEY=" in d.get("docker_command", ""), f"{code} {d}")
    # The real user flow: run the returned docker command on the new
    # node. Here the "node" is a local pool-agent started with the
    # GENERATED credentials from that command (the server-generated
    # key/secret are the only ones the backend will ever use).
    m_ak = re.search(r"POOL_ACCESS_KEY=([A-Za-z0-9]+)", cmd)
    m_sk = re.search(r"POOL_SECRET_KEY=([A-Za-z0-9]+)", cmd)
    check("docker command carries generated credentials", bool(m_ak) and bool(m_sk))
    import subprocess
    env = dict(os.environ,
               POOL_ADDR=":3902", POOL_DIR="/home/hatch/v080-test/pool-dst",
               POOL_BUCKET="pool", POOL_CAPACITY_BYTES="104857600",
               POOL_MIN_FREE_BYTES="1048576",
               POOL_ACCESS_KEY=m_ak.group(1), POOL_SECRET_KEY=m_sk.group(1))
    logf = open("/tmp/v080/run/pool-dst.log", "wb")
    subprocess.Popen(["/tmp/v080/pool-agent"], env=env, stdout=logf, stderr=subprocess.STDOUT)
    for _ in range(30):
        try:
            with urllib.request.urlopen("http://127.0.0.1:3902/health", timeout=5) as resp:
                if resp.status == 200:
                    break
        except Exception:
            time.sleep(0.5)
    code, _, d = req(base, tok, "POST", "/api/backends/dst-disk/check")
    check("check dst-disk reachable", code == 200 and d.get("reachable") is True, d)

    # --- 3. add an S3 backend against pool-agent-as-S3 ---
    code, _, d = req(base, tok, "POST", "/api/backends",
                     {"kind": "s3", "name": "s3test", "endpoint": "http://127.0.0.1:3903",
                      "bucket": "s3test", "region": "auto",
                      "access_key": "ak-s3", "secret": "sk-s3", "capacity_bytes": 209715200})
    check("add s3test 201", code == 201, f"{code} {d}")
    code, _, d = req(base, tok, "GET", "/api/backends")
    ups = {b["name"]: b.get("is_up") for b in d.get("backends", [])}
    check("all three backends up", ups == {"src-disk": True, "dst-disk": True, "s3test": True}, ups)

    # --- 4. dead S3 endpoint is rejected before saving ---
    code, _, d = req(base, tok, "POST", "/api/backends",
                     {"kind": "s3", "name": "dead-s3", "endpoint": "http://127.0.0.1:9",
                      "bucket": "test-bucket", "region": "auto",
                      "access_key": "ak", "secret": "sk", "capacity_bytes": 1000})
    check("dead S3 add 502", code == 502, f"{code} {d}")
    check("dead backend not saved", "dead-s3" not in backend_names(base, tok))

    # --- 5. upload a 100 MB file + a 3 MB trash file to src-disk ---
    # src-disk (200 MB) is the only backend that fits 100 MB
    # (dst-disk effective free is 85 MB), so best-fit lands it there.
    big = os.urandom(100 * 1024 * 1024)
    big_id = upload(base, tok, "big.bin", big)
    small = b"v080 trash file\n" * 200
    small_id = upload(base, tok, "trash.txt", small)
    code, _, d = req(base, tok, "GET", "/api/files?folder_id=")
    by_id = {f["id"]: f for f in d.get("files", [])}
    check("100 MB file landed on src-disk", by_id.get(big_id, {}).get("backend") == "src-disk", by_id.get(big_id))
    check("trash file landed on src-disk", by_id.get(small_id, {}).get("backend") == "src-disk", by_id.get(small_id))
    code, _, d = req(base, tok, "DELETE", f"/api/files/{small_id}")
    check("soft-delete trash file 200", code == 200, f"{code} {d}")
    code, _, d = req(base, tok, "GET", "/api/files?trash=1")
    trashed = {f["id"]: f for f in d.get("files", [])}
    deleted_at = trashed.get(small_id, {}).get("deleted_at")
    check("trash file listed with deleted_at", small_id in trashed and deleted_at is not None, trashed.get(small_id))

    # --- 6. non-empty delete without force is refused ---
    code, _, d = req(base, tok, "DELETE", "/api/backends/src-disk")
    check("non-empty delete 409", code == 409 and d.get("live_files") == 1 and d.get("trash_files") == 1,
          f"{code} {d}")

    # --- 7. migrate-then-delete src-disk -> fixed s3test ---
    code, _, d = req(base, tok, "DELETE", "/api/backends/src-disk",
                     {"migrate": {"mode": "fixed", "destination": "s3test"}})
    check("migrate-then-delete 202", code == 202 and d.get("job_id"), f"{code} {d}")
    job_id = d.get("job_id")
    # While the 100 MB copy runs: writes must 503, reads must work.
    saw_503 = False
    saw_running = False
    deadline = time.time() + 120
    while time.time() < deadline:
        code, _, d = req(base, tok, "GET", f"/api/migrations/{job_id}")
        job = d.get("job", {})
        if job.get("state") == "running":
            saw_running = True
            c2, _, _ = req(base, tok, "POST", "/api/upload-intent",
                           {"name": "frozen.txt", "size": 10, "content_type": "text/plain"})
            if c2 == 503:
                saw_503 = True
            c3, _, _ = req(base, tok, "GET", "/api/files?folder_id=")
            if c3 != 200:
                check("reads stay allowed during migration", False, f"GET /api/files = {c3}")
                break
        elif job.get("state"):
            break
        time.sleep(0.1)
    check("job was observed running", saw_running)
    check("writes 503 during migration", saw_503)
    job = wait_job(base, tok, job_id)
    check("migration job done", job.get("state") == "done", job)
    check("job moved 2 files", job.get("done_files") == 2, job)
    check("src-disk gone after migrate-then-delete", "src-disk" not in backend_names(base, tok))
    check("file downloads byte-identical from s3test",
          hashlib.sha256(download(base, tok, big_id)).hexdigest() == hashlib.sha256(big).hexdigest())
    code, _, d = req(base, tok, "GET", "/api/files?trash=1")
    trashed = {f["id"]: f for f in d.get("files", [])}
    check("trash file migrated with deleted_at preserved",
          trashed.get(small_id, {}).get("deleted_at") == deleted_at and
          trashed.get(small_id, {}).get("backend") == "s3test", trashed.get(small_id))
    # Writes work again after the job.
    code, _, d = req(base, tok, "POST", "/api/upload-intent",
                     {"name": "after.txt", "size": 10, "content_type": "text/plain"})
    check("writes work after migration", code == 200 and d.get("upload_url"), f"{code} {d}")

    # --- 8. force-delete s3test: rows discarded, objects stay on the node ---
    after_id = upload(base, tok, "on-s3test.txt", b"force-delete me\n" * 10)
    code, _, d = req(base, tok, "GET", "/api/files?folder_id=")
    by_id = {f["id"]: f for f in d.get("files", [])}
    check("small file landed on s3test (best-fit)", by_id.get(after_id, {}).get("backend") == "s3test", by_id.get(after_id))
    code, _, d = req(base, tok, "DELETE", "/api/backends/s3test", {"force": True})
    check("force-delete 200", code == 200, f"{code} {d}")
    check("force-delete response warns objects stay on the node",
          "cleanup_command" not in d and "stay in the bucket" in d.get("note", ""), d)
    check("force-delete discarded counts",
          d.get("discarded") == {"live": 2, "trash": 1, "intents": 1}, d)
    check("s3test gone", "s3test" not in backend_names(base, tok))
    code, _, d = req(base, tok, "GET", "/api/files?folder_id=")
    check("force-deleted rows gone from the list",
          after_id not in {f["id"] for f in d.get("files", [])} and
          big_id not in {f["id"] for f in d.get("files", [])})
    # The objects are still on the node's disk under /tmp/v080/pool-s3.
    leftovers = []
    for root, _, files in os.walk(args.pool_s3_dir):
        leftovers += files
    check("remote objects still on the node after force-delete", len(leftovers) >= 2, leftovers)

    # --- 9. migration cancel: dst-disk -> s3b, stop mid-job ---
    big2 = os.urandom(80 * 1024 * 1024)
    big2_id = upload(base, tok, "big2.bin", big2)
    small2_id = upload(base, tok, "small2.txt", b"cancel test\n" * 10)
    code, _, d = req(base, tok, "POST", "/api/backends",
                     {"kind": "s3", "name": "s3b", "endpoint": "http://127.0.0.1:3903",
                      "bucket": "s3test", "region": "auto",
                      "access_key": "ak-s3", "secret": "sk-s3", "capacity_bytes": 209715200})
    check("add s3b 201", code == 201, f"{code} {d}")
    code, _, d = req(base, tok, "POST", "/api/backends/dst-disk/migrate",
                     {"mode": "fixed", "destination": "s3b"})
    check("start migration 202", code == 202 and d.get("job_id"), f"{code} {d}")
    job2_id = d.get("job_id")
    code, _, d = req(base, tok, "POST", f"/api/migrations/{job2_id}/cancel")
    check("cancel 202", code == 202, f"{code} {d}")
    job2 = wait_job(base, tok, job2_id)
    check("cancelled job state", job2.get("state") == "cancelled", job2)
    check("backend survives a cancelled migration", "dst-disk" in backend_names(base, tok))
    code, _, d = req(base, tok, "GET", "/api/files?folder_id=")
    still_there = {f["id"] for f in d.get("files", [])}
    check("not everything moved after cancel (job stopped mid-flight)",
          small2_id in still_there or big2_id in still_there, job2)
    code, _, d = req(base, tok, "POST", "/api/upload-intent",
                     {"name": "after-cancel.txt", "size": 10, "content_type": "text/plain"})
    check("writes work after cancel", code == 200, f"{code} {d}")

    # --- 10. restart: UI-added backends survive, deleted seed does not return ---
    # (The restart itself is done by the operator: stop freepool, start
    # it again with the same command from start-v080-env.sh, then run:
    #   python3 verify-v080-local.py --restarted
    # which runs only the restart checks above.)
    print()
    print("RESTART STEP: stop freepool (kill the PID in /tmp/v080/run/freepool.pid),")
    print("start it again with the same command from start-v080-env.sh, then run:")
    print("  python3 verify-v080-local.py --restarted")
    print()
    if fails:
        print(f"{len(fails)} FAILURES: {fails}")
        sys.exit(1)
    print("ALL CHECKS PASSED (restart step still to run)")


if __name__ == "__main__":
    main()
