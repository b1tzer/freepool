#!/bin/bash
# Test environment for FreePool v0.8.0 local verification.
# Three scratch pool-agent nodes + one freepool on a test port.
# Nothing here touches the live site, live DB or Komodo.
set -e
cd "$(dirname "$0")"

# Fresh state on every run. NOTE: the SQLite WAL must go too —
# removing only freepool.db resurrects the old database from
# freepool.db-wal (and a new secret key cannot decrypt the old
# stored credentials, which fails every S3 PUT with 403).
rm -rf /home/hatch/v080-test/pool-src /home/hatch/v080-test/pool-dst /home/hatch/v080-test/pool-s3 /tmp/v080/freepool.db* /tmp/v080/audit.log /tmp/v080/secret.key
mkdir -p /home/hatch/v080-test/pool-src /home/hatch/v080-test/pool-dst /home/hatch/v080-test/pool-s3 /tmp/v080/run

# Build the binaries (current source).
(cd freepool && ~/local/go/bin/go build -o /tmp/v080/freepool .)
(cd pool-agent && ~/local/go/bin/go build -o /tmp/v080/pool-agent .)

# Kill leftovers from a previous run, then wait until the ports are
# actually free: a new process that fails to bind exits silently
# while the old one keeps serving, which is exactly the failure
# mode that poisoned the first two runs of this script.
for pidfile in /tmp/v080/run/*.pid; do
  [ -f "$pidfile" ] && kill "$(cat "$pidfile")" 2>/dev/null || true
done
pkill -f '/tmp/v080/pool-agent' || true
pkill -f '/tmp/v080/freepool' || true
for i in $(seq 1 20); do
  if ! (curl -sf http://127.0.0.1:3901/health >/dev/null 2>&1 || curl -sf http://127.0.0.1:3903/health >/dev/null 2>&1 || curl -sf http://127.0.0.1:18080/api/health >/dev/null 2>&1); then
    break
  fi
  sleep 0.5
done

# src-disk: the seeded backend (200 MB). s3test node: a pool-agent
# with bucket "s3test", the S3 stand-in (200 MB). The dst-disk node
# is deliberately NOT started here: the verify script adds it via
# the API, extracts the generated credentials from the returned
# docker command, and starts the node with them — the real user flow.
POOL_ADDR=:3901 POOL_DIR=/home/hatch/v080-test/pool-src POOL_BUCKET=pool \
  POOL_MIN_FREE_BYTES=1048576 POOL_ACCESS_KEY=ak-src POOL_SECRET_KEY=sk-src POOL_CAPACITY_BYTES=209715200 \
  /tmp/v080/pool-agent > /tmp/v080/run/pool-src.log 2>&1 &
echo $! > /tmp/v080/run/pool-src.pid
POOL_ADDR=:3903 POOL_DIR=/home/hatch/v080-test/pool-s3 POOL_BUCKET=s3test \
  POOL_MIN_FREE_BYTES=1048576 POOL_ACCESS_KEY=ak-s3 POOL_SECRET_KEY=sk-s3 POOL_CAPACITY_BYTES=209715200 \
  /tmp/v080/pool-agent > /tmp/v080/run/pool-s3.log 2>&1 &
echo $! > /tmp/v080/run/pool-s3.pid

# Seed file: only src-disk. Everything else is added via the API.
cat > /tmp/v080/backends.json <<'EOF'
{"backends": [{"name": "src-disk", "endpoint": "http://127.0.0.1:3901", "bucket": "pool", "region": "pool", "capacity_bytes": 209715200, "public_endpoint": "http://127.0.0.1:3901"}]}
EOF

sleep 1
for p in 3901 3903; do
  curl -sf "http://127.0.0.1:$p/health" >/dev/null || { echo "pool-agent on $p did not come up"; exit 1; }
done

# freepool on 18080 with a scratch SQLite DB.
FREEPOOL_TOKEN=test-token-080 FREEPOOL_PORT=18080 FREEPOOL_HOST=127.0.0.1 \
  FREEPOOL_STORE=sqlite FREEPOOL_DB=/tmp/v080/freepool.db \
  FREEPOOL_CONFIG=/tmp/v080/backends.json \
  FREEPOOL_SECRET_KEY_FILE=/tmp/v080/secret.key \
  FREEPOOL_AUDIT_FILE=/tmp/v080/audit.log \
  FREEPOOL_SRC_DISK_KEY=ak-src FREEPOOL_SRC_DISK_SECRET=sk-src \
  /tmp/v080/freepool > /tmp/v080/run/freepool.log 2>&1 &
echo $! > /tmp/v080/run/freepool.pid

for i in $(seq 1 30); do
  if curl -sf http://127.0.0.1:18080/api/health >/dev/null 2>&1; then
    echo "freepool up on 18080 (pid $(cat /tmp/v080/run/freepool.pid))"
    echo "run: python3 verify-v080-local.py"
    exit 0
  fi
  sleep 0.5
done
echo "freepool did not come up; see /tmp/v080/run/freepool.log"
tail -20 /tmp/v080/run/freepool.log
exit 1
