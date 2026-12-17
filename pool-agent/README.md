# pool-agent

Minimal S3-compatible object store for one local disk, backing FreePool.
See the top-level [README](../README.md) for the full picture.

One object key = one whole file under the pool dir (atomic temp file +
fsync + rename). ETag and Content-Type live in xattrs. Implements the S3
subset FreePool needs: PUT/GET/HEAD/DELETE + full multipart upload +
ListObjectsV2 (1.1.0, so FreePool's reconcile can enumerate objects and
find orphans).

## Docker

镜像 `ghcr.io/b1tzer/pool-agent`，多阶段构建（`golang:1.26-alpine` → `alpine:3.22`），非 root（uid 10001），数据目录 `/data`，HEALTHCHECK 调 `/health`。构建：`docker build -t pool-agent .`。注意：ETag/Content-Type 存在文件 xattr 里，数据卷的文件系统必须支持 user.* xattr（Docker 默认的 overlayfs 卷可以；备份迁移时 `cp`/`rsync` 要带 xattr，否则丢 ETag）。

```sh
go test ./...
go build -o pool-agent .
GOARCH=arm64 CGO_ENABLED=0 go build -o pool-agent-arm64 .

POOL_ADDR=:3900 POOL_DIR=/srv/pool POOL_BUCKET=pool \
  POOL_ACCESS_KEY=... POOL_SECRET_KEY=... POOL_CAPACITY_BYTES=64424509440 \
  ./pool-agent
```
