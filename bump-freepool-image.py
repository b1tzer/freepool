#!/usr/bin/env python3
"""Bump ONLY the freepool image tag in the Komodo `freepool` stack (UI Defined).

Reads the current stack via the Komodo API, replaces
ghcr.io/b1tzer/freepool:0.4.1 -> ghcr.io/b1tzer/freepool:0.5.0 in the
inline compose, and sends UpdateStack with the environment byte-for-byte
unchanged. Prints no secret values (only the tag + env key count).
Run ON titan: python3 bump-freepool-image.py <old_tag> <new_tag>
"""
import json, sys, urllib.request

BASE = "http://127.0.0.1:9120"

def creds():
    with open("/root/.komodo-muse-api-key") as f:
        d = json.load(f)
    return d["key"], d["secret"]

def call(path, body):
    key, secret = creds()
    req = urllib.request.Request(
        BASE + path,
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json",
                 "X-Api-Key": key, "X-Api-Secret": secret},
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=120) as r:
            return r.status, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"null")

def main():
    old_tag, new_tag = sys.argv[1], sys.argv[2]  # e.g. "0.5.0" "0.5.1"
    old_img = f"ghcr.io/b1tzer/freepool:{old_tag}"
    new_img = f"ghcr.io/b1tzer/freepool:{new_tag}"
    s, d = call("/read/GetStack", {"stack": "freepool"})
    assert s == 200, f"GetStack HTTP {s}: {d}"
    cfg = d["config"]
    compose = cfg.get("file_contents") or ""
    assert compose.count(old_img) == 1, f"expected exactly 1 occurrence of {old_img}, found {compose.count(old_img)}"
    assert new_img not in compose, f"{new_img} already in compose; nothing to do"
    new_compose = compose.replace(old_img, new_img)
    env = cfg.get("environment") or ""
    body = {"id": "freepool", "config": {
        "files_on_host": False,
        "run_directory": "",
        "file_paths": [],
        "file_contents": new_compose,
        "environment": env,
    }}
    s, d = call("/write/UpdateStack", body)
    print("UpdateStack HTTP", s)
    assert s == 200, f"UpdateStack failed: {json.dumps(d)[:500]}"
    cfg2 = d.get("config", {})
    print("freepool image now:", [l.strip() for l in new_compose.splitlines() if "image:" in l and "freepool" in l])
    print("pool-agent image:", [l.strip() for l in new_compose.splitlines() if "image:" in l and "pool-agent" in l])
    print("environment keys:", len([l for l in env.splitlines() if "=" in l]), "(unchanged)")
    print("files_on_host:", cfg2.get("files_on_host"))
    # UpdateStack auto-deploys; report the deploy update id.
    upd = d.get("update") or {}
    print("deploy update id:", upd.get("id") or d.get("id"))

if __name__ == "__main__":
    main()
