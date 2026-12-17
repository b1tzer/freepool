#!/usr/bin/env python3
"""Minimal Komodo Core API helper (runs ON titan, core at 127.0.0.1:9120).
Key/secret are read from /root/.komodo-muse-api-key (600, JSON {"key","secret"}).
Usage: komodo.py <list-servers|list-stacks|get-stack|create-stack|deploy-stack|get-update> [args]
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
    cmd = sys.argv[1]
    if cmd == "list-servers":
        s, d = call("/read/ListServers", {})
        print("HTTP", s)
        for sv in (d if isinstance(d, list) else []):
            print(sv.get("id"), "|", sv.get("name"), "|", sv.get("status"))
    elif cmd == "list-stacks":
        s, d = call("/read/ListStacks", {})
        print("HTTP", s)
        for st in (d if isinstance(d, list) else []):
            print(st.get("id"), "|", st.get("name"), "|", st.get("info", {}).get("server_id"), "|", st.get("info", {}).get("status"))
    elif cmd == "get-stack":
        s, d = call("/read/GetStack", {"stack": sys.argv[2]})
        print("HTTP", s)
        print(json.dumps(d, indent=1)[:4000])
    elif cmd == "create-stack":
        # create-stack <name> <server_id> <run_directory> <compose_file>
        # files live on the target host (files_on_host); no local read needed.
        name, server_id, run_dir, compose_file = sys.argv[2:6]
        body = {"name": name, "config": {
            "server_id": server_id,
            "files_on_host": True,
            "run_directory": run_dir,
            "file_paths": [compose_file.split("/")[-1]],
            "file_contents": "",
            "environment": "",
        }}
        s, d = call("/write/CreateStack", body)
        print("HTTP", s)
        print(json.dumps(d, indent=1)[:2000])
    elif cmd == "update-stack":
        # update-stack <name> <run_directory> <compose_file>
        name, run_dir, compose_file = sys.argv[2:5]
        body = {"id": name, "config": {
            "files_on_host": True,
            "run_directory": run_dir,
            "file_paths": [compose_file.split("/")[-1]],
        }}
        s, d = call("/write/UpdateStack", body)
        print("HTTP", s)
        print(json.dumps(d, indent=1)[:2000])
    elif cmd == "update-stack-ui":
        # update-stack-ui <name> <compose_file> <env_file>
        # Switches a stack to UI Defined: inline compose + environment.
        name, compose_file, env_file = sys.argv[2:5]
        with open(compose_file) as f:
            content = f.read()
        with open(env_file) as f:
            environment = f.read()
        body = {"id": name, "config": {
            "files_on_host": False,
            "run_directory": "",
            "file_paths": [],
            "file_contents": content,
            "environment": environment,
        }}
        s, d = call("/write/UpdateStack", body)
        print("HTTP", s)
        if s == 200:
            cfg = d.get("config", {})
            print("files_on_host:", cfg.get("files_on_host"),
                  "| file_contents bytes:", len(cfg.get("file_contents") or ""),
                  "| environment keys:", len([l for l in (cfg.get("environment") or "").splitlines() if "=" in l]),
                  "| run_directory:", repr(cfg.get("run_directory")))
        else:
            print(json.dumps(d, indent=1)[:2000])
        s, d = call("/execute/DeployStack", {"stack": sys.argv[2]})
        print("HTTP", s)
        print(json.dumps(d, indent=1)[:2000])
    elif cmd == "deploy-stack":
        # deploy-stack <name> [--force] — explicit deploy; UpdateStack alone
        # does NOT redeploy (the earlier auto-deploy came from the
        # DeployStack call at the end of update-stack-ui).
        body = {"stack": sys.argv[2]}
        if "--force" in sys.argv:
            body["force_recreate"] = True
        s, d = call("/execute/DeployStack", body)
        print("HTTP", s)
        print(json.dumps(d, indent=1)[:2000])
    elif cmd == "get-update":
        s, d = call("/read/GetUpdate", {"id": sys.argv[2]})
        print("HTTP", s)
        print(json.dumps(d, indent=1)[:3000])
    else:
        print("unknown command", cmd, file=sys.stderr)
        sys.exit(2)

if __name__ == "__main__":
    main()
