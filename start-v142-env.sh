#!/bin/bash
# Test environment for FreePool v0.14.2 local verification.
# Two scratch pool-agent nodes + one freepool on a test port.
# Nothing here touches the live site, live DB or Komodo.
set -e
cd "$(dirname "$0")"

# Fresh state on every run. NOTE: the SQLite WAL must go too —
# removing only freepool.db resurrects the old database from
# freepool.db-wal (and a new secret key cannot decrypt the old
# stored credentials, which fails every S3 PUT with 403).
rm -rf /home/hatch/v130-test/pool-src /home/hatch/v130-test/pool-s3 /tmp/v130/freepool.db* /tmp/v130/audit.log /tmp/v130/secret.key
mkdir -p /home/hatch/v130-test/pool-src /home/hatch/v130-test/pool-s3 /tmp/v130/run

# Build the binaries (current source; the UI bundle is embedded).
(cd freepool && ~/local/go/bin/go build -trimpath -ldflags "-s -w -X main.Version=v0.14.2" -o /tmp/v130/freepool .)
(cd pool-agent && ~/local/go/bin/go build -o /tmp/v130/pool-agent .)

# Kill leftovers from a previous run by PID file (never pkill -f on
# a pattern that also matches this shell's own command line).
for f in /tmp/v130/run/*.pid; do
  [ -f "$f" ] || continue
  kill "$(cat "$f")" 2>/dev/null || true
done
sleep 1
for i in $(seq 1 20); do
  if ! (curl -sf http://127.0.0.1:3901/health >/dev/null 2>&1 || curl -sf http://127.0.0.1:3903/health >/dev/null 2>&1 || curl -sf http://127.0.0.1:18080/api/health >/dev/null 2>&1); then
    break
  fi
  sleep 0.5
done

# src-disk: the seeded backend (1 GiB). s3test node: a pool-agent
# with bucket "s3test", the S3 stand-in (1 GiB). The S3 backend is
# added via the API by the verify script (the real user flow).
POOL_ADDR=:3901 POOL_DIR=/home/hatch/v130-test/pool-src POOL_BUCKET=pool \
  POOL_MIN_FREE_BYTES=1048576 POOL_ACCESS_KEY=ak-src POOL_SECRET_KEY=sk-src POOL_CAPACITY_BYTES=1073741824 \
  /tmp/v130/pool-agent > /tmp/v130/run/pool-src.log 2>&1 &
echo $! > /tmp/v130/run/pool-src.pid
POOL_ADDR=:3903 POOL_DIR=/home/hatch/v130-test/pool-s3 POOL_BUCKET=s3test \
  POOL_MIN_FREE_BYTES=1048576 POOL_ACCESS_KEY=ak-s3 POOL_SECRET_KEY=sk-s3 POOL_CAPACITY_BYTES=1073741824 \
  /tmp/v130/pool-agent > /tmp/v130/run/pool-s3.log 2>&1 &
echo $! > /tmp/v130/run/pool-s3.pid

# Seed file: only src-disk. Everything else is added via the API.
cat > /tmp/v130/backends.json <<'EOF'
{"backends": [{"name": "src-disk", "endpoint": "http://127.0.0.1:3901", "bucket": "pool", "region": "pool", "capacity_bytes": 1073741824, "public_endpoint": "http://127.0.0.1:3901"}]}
EOF

sleep 1
for p in 3901 3903; do
  curl -sf "http://127.0.0.1:$p/health" >/dev/null || { echo "pool-agent on $p did not come up"; exit 1; }
done

# freepool on 18080 with a scratch SQLite DB.
FREEPOOL_TOKEN=test-token-130 FREEPOOL_PORT=18080 \
  FREEPOOL_STORE=sqlite FREEPOOL_DB=/tmp/v130/freepool.db \
  FREEPOOL_CONFIG=/tmp/v130/backends.json \
  FREEPOOL_SECRET_KEY_FILE=/tmp/v130/secret.key \
  FREEPOOL_AUDIT_FILE=/tmp/v130/audit.log \
  FREEPOOL_SRC_DISK_KEY=ak-src FREEPOOL_SRC_DISK_SECRET=sk-src \
  /tmp/v130/freepool > /tmp/v130/run/freepool.log 2>&1 &
echo $! > /tmp/v130/run/freepool.pid

sleep 1
curl -sf http://127.0.0.1:18080/api/health >/dev/null || { echo "freepool did not come up"; exit 1; }
echo "v130 test env up: freepool :18080, pool-agents :3901/:3903"
