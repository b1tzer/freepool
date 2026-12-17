#!/usr/bin/env python3
"""Local verification for FreePool v0.7.0 (new React UI).

Runs against a LOCAL test instance (fresh SQLite + one pool-agent
disk backend), never against the live site:
  python3 verify-v070-local.py --base http://127.0.0.1:18080 --token test-token-070

Checks: new UI shell + assets serve, auth behaviour, quota/nodes,
upload -> download byte-identical through the API the UI calls,
folders (create/rename/move/delete), trash/restore/purge,
audit, settings round-trip, reconcile. No live settings touched.
"""
import argparse
import hashlib
import json
import re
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
        with urllib.request.urlopen(r, timeout=30) as resp:
            payload = resp.read()
            ct = resp.headers.get("Content-Type", "")
            return resp.status, ct, payload if raw else json.loads(payload or b"{}")
    except urllib.error.HTTPError as e:
        payload = e.read()
        try:
            return e.code, e.headers.get("Content-Type", ""), json.loads(payload or b"{}")
        except Exception:
            return e.code, e.headers.get("Content-Type", ""), payload


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", default="http://127.0.0.1:18080")
    ap.add_argument("--token", default="test-token-070")
    args = ap.parse_args()
    base, tok = args.base, args.token

    # --- UI shell ---
    code, ct, body = req(base, None, "GET", "/", raw=True)
    shell = body.decode("utf-8", "replace")
    check("GET / 200 html shell", code == 200 and "text/html" in ct and '<div id="root">' in shell, f"{code} {ct}")
    m_js = re.search(r'/assets/index-[^"]+\.js', shell)
    m_css = re.search(r'/assets/index-[^"]+\.css', shell)
    check("shell references hashed JS + CSS", bool(m_js) and bool(m_css), f"js={m_js.group(0) if m_js else None}")
    if m_js:
        code, ct, _ = req(base, None, "GET", m_js.group(0), raw=True)
        check("JS asset 200 javascript", code == 200 and "javascript" in ct, f"{code} {ct}")
    if m_css:
        code, ct, _ = req(base, None, "GET", m_css.group(0), raw=True)
        check("CSS asset 200 css", code == 200 and "css" in ct, f"{code} {ct}")
    code, _, _ = req(base, None, "GET", "/index.html", raw=True)
    check("GET /index.html 200", code == 200, code)
    code, _, _ = req(base, None, "GET", "/foo", raw=True)
    check("unknown path 404", code == 404, code)
    code, _, _ = req(base, None, "GET", "/assets/nope.js", raw=True)
    check("missing asset 404", code == 404, code)

    # --- auth / health ---
    code, _, d = req(base, None, "GET", "/api/health")
    check("health 200 ok", code == 200 and d.get("ok") is True, d)
    code, _, d = req(base, None, "GET", "/api/auth-config")
    check("auth-config public 200", code == 200 and "github_enabled" in d, d)
    code, _, _ = req(base, None, "GET", "/api/quota")
    check("quota without token 401", code == 401, code)
    code, _, d = req(base, tok, "GET", "/api/quota")
    check("quota with token 200", code == 200 and len(d.get("backends", [])) == 1, d)
    stop = d.get("write_stop_fraction")
    check("write_stop_fraction 0.85", stop == 0.85, stop)
    code, _, d = req(base, tok, "GET", "/api/nodes")
    check("nodes 200, 1 node up", code == 200 and len(d.get("nodes", [])) == 1 and d["nodes"][0]["is_up"], d)
    code, _, _ = req(base, tok, "GET", "/dav/")
    check("DAV disabled by default -> 404", code == 404, code)

    # --- folders ---
    code, _, d = req(base, tok, "POST", "/api/folders", {"parent_id": "", "name": "v070"})
    check("create folder 201", code == 201, d)
    fid = d.get("folder", {}).get("id", "")
    code, _, d = req(base, tok, "POST", f"/api/folders/{fid}/rename", {"name": "v070-renamed"})
    check("rename folder 200", code == 200, d)
    code, _, d = req(base, tok, "GET", "/api/files?folder_id=")
    check("root lists renamed folder", code == 200 and any(f["name"] == "v070-renamed" for f in d.get("folders", [])), d)

    # --- upload -> download (the exact flow the UI uses) ---
    data = (b"freepool v0.7.0 local check\n" * 100)
    code, _, intent = req(base, tok, "POST", "/api/upload-intent",
                          {"name": "hello.txt", "folder_id": fid, "size": len(data), "content_type": "text/plain"})
    check("upload-intent 200", code == 200 and intent.get("upload_url"), intent)
    file_id = intent.get("file_id")
    put = urllib.request.Request(intent["upload_url"], data=data, method="PUT",
                                 headers={"Content-Type": "text/plain", "User-Agent": "freepool-verify/1.0"})
    with urllib.request.urlopen(put, timeout=30) as resp:
        check("presigned PUT 200", resp.status == 200, resp.status)
    code, _, d = req(base, tok, "POST", "/api/complete", {"file_id": file_id})
    check("complete 200", code == 200, d)
    code, _, d = req(base, tok, "GET", f"/api/download-url?id={file_id}")
    check("download-url 200", code == 200 and d.get("url"), d)
    with urllib.request.urlopen(urllib.request.Request(d["url"], headers={"User-Agent": "freepool-verify/1.0"}), timeout=30) as resp:
        got = resp.read()
    check("download bytes sha256 match", hashlib.sha256(got).hexdigest() == hashlib.sha256(data).hexdigest(), len(got))
    code, _, d = req(base, tok, "GET", f"/api/files?folder_id={fid}")
    check("folder lists uploaded file", code == 200 and any(f["id"] == file_id for f in d.get("files", [])), d)

    # --- move file to root, then trash / restore / purge ---
    code, _, d = req(base, tok, "POST", f"/api/files/{file_id}/move", {"folder_id": ""})
    check("move file to root 200", code == 200, d)
    code, _, d = req(base, tok, "DELETE", f"/api/files/{file_id}")
    check("soft-delete 200", code == 200, d)
    code, _, d = req(base, tok, "GET", "/api/files?trash=1")
    check("trash lists file", code == 200 and any(f["id"] == file_id for f in d.get("files", [])), d)
    code, _, d = req(base, tok, "POST", f"/api/files/{file_id}/restore", {})
    check("restore 200", code == 200, d)
    code, _, d = req(base, tok, "DELETE", f"/api/files/{file_id}")
    check("soft-delete again 200", code == 200, d)
    code, _, d = req(base, tok, "POST", f"/api/files/{file_id}/purge", {})
    check("purge 200", code == 200, d)

    # --- folder delete -> trash, purge-all ---
    code, _, d = req(base, tok, "DELETE", f"/api/folders/{fid}")
    check("delete folder 200", code == 200, d)
    code, _, d = req(base, tok, "POST", "/api/files/purge-all", {})
    check("purge-all 200", code == 200, d)

    # --- audit ---
    code, _, d = req(base, tok, "GET", "/api/audit?limit=100")
    acts = [e.get("action") for e in d.get("entries", [])]
    check("audit has complete + purge entries", code == 200 and "complete" in acts and "purge" in acts, acts[:12])

    # --- settings round-trip (local instance only) ---
    code, _, d = req(base, tok, "GET", "/api/settings")
    check("settings GET 200", code == 200 and "webdav" in d, list(d.keys()))
    check("webdav has all keys", all(k in d["webdav"] for k in
          ["enabled", "username", "has_password", "backend", "relay_uploads",
           "max_upload_bytes", "lock_timeout_seconds", "max_depth"]), d["webdav"])
    body = {"verify_on_complete": True, "write_stop_fraction": 0.80, "trash_retention_days": 7,
            "webdav": {"enabled": False}}
    code, _, d = req(base, tok, "POST", "/api/settings", body)
    check("settings POST 200", code == 200, d)
    code, _, d = req(base, tok, "GET", "/api/settings")
    check("write_stop_fraction now 0.80", code == 200 and d.get("write_stop_fraction") == 0.80, d.get("write_stop_fraction"))
    body["write_stop_fraction"] = 0.85
    code, _, _ = req(base, tok, "POST", "/api/settings", body)
    code, _, d = req(base, tok, "GET", "/api/settings")
    check("write_stop_fraction restored 0.85", code == 200 and d.get("write_stop_fraction") == 0.85, d.get("write_stop_fraction"))

    # --- reconcile ---
    code, _, d = req(base, tok, "POST", "/api/reconcile", {})
    check("reconcile 200 clean", code == 200 and not d.get("missing") and not d.get("orphans"), d)

    print("RESULT:", "ALL PASS" if not fails else "FAILURES: " + ", ".join(fails))
    sys.exit(1 if fails else 0)


if __name__ == "__main__":
    main()
