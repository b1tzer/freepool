# pool-agent

Minimal S3-compatible object store for one local disk, backing FreePool.
See the top-level [README](../README.md) for the full picture.

One object key = one whole file under the pool dir (atomic temp file +
fsync + rename). ETag and Content-Type live in xattrs. Implements the S3
subset FreePool needs: PUT/GET/HEAD/DELETE + full multipart upload
(List returns 501 by design — FreePool lists from its SQLite metadata).

```sh
go test ./...
go build -o pool-agent .
GOARCH=arm64 CGO_ENABLED=0 go build -o pool-agent-arm64 .

POOL_ADDR=:3900 POOL_DIR=/srv/pool POOL_BUCKET=pool \
  POOL_ACCESS_KEY=... POOL_SECRET_KEY=... POOL_CAPACITY_BYTES=64424509440 \
  ./pool-agent
```
