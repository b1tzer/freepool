# FreePool — Go 版

Python 原型 `../freepool.py` 的 Go 重写，同接口、同数据库结构、同业务取舍。2026-12-14 起，Go 是主实现，Python 原型只留作对照。

## 为什么是 Go

- 单个静态二进制，`CGO_ENABLED=0` 交叉编译到 titan（ARM）直接跑，不用在服务器上装运行时和依赖。
- 并发和常驻服务比标准库 `http.server` 的 Python 原型稳得多。
- 纯 Go SQLite 驱动（modernc.org/sqlite），不用 cgo，交叉编译不折腾。

## 结构

- `main.go` — 配置（全走环境变量）、启动、路由
- `sigv4.go` — SigV4 预签名和签名请求。注意里面写明的两个 U3 实测教训：预签名 SignedHeaders 只能是客户端实际会发的头（PUT 是 `content-type;host`，GET 是 `host`）；签名请求要发一个中性 User-Agent，Cloudflare 会拦 Python/Go 默认 UA（1010）。
- `store.go` — SQLite 元数据、85% 停写、best-fit 选盘
- `handlers.go` — 全部 API
- `nodes.go` — GET /api/nodes：服务端逐个调 pool-agent 的 `GET /health`（无认证、无密钥），汇总三块本地盘的在线状态
- `ui.go` + `ui/index.html` — 管理界面（中文），`go:embed` 编进二进制，`/` 直接输出；登录 token 存浏览器 localStorage，上传走预签名直传
- `sigv4_test.go`、`store_test.go`、`nodes_test.go` — AWS 官方示例签名、预签名结构、分层放置和 85% 停写、节点状态解析、文件列表/回收站

## 构建

```sh
export PATH=$HOME/local/go/bin:$PATH   # Go 1.24 在 ~/local/go
go test -timeout 120s ./...
go build -o freepool .
GOARCH=arm64 CGO_ENABLED=0 go build -o freepool-arm64 .  # titan 用
```

## 运行（titan 实测过）

```sh
# /root/freepool-test/ 里已有 U3 的 backends.json 和 u3.env（600）
set -a; source /root/freepool-test/u3.env; set +a
FREEPOOL_TOKEN=<token> FREEPOOL_VERIFY=1 FREEPOOL_PORT=8080 \
  FREEPOOL_CONFIG=/root/freepool-test/backends.json \
  FREEPOOL_DB=/root/freepool-test/freepool.db \
  ./freepool-arm64
```

只听 127.0.0.1，前面用 titan 现成的 nginx 反代 + HTTPS。

## API

和 Python 版一致：`GET /api/health`、`GET /api/quota`、`GET /api/files`、`GET /api/download?id=`（302 到预签名 GET）、`POST /api/upload-intent`（带 sha256 时去重）、`POST /api/complete`（VERIFY=1 时 HEAD 核对大小）、`POST /api/multipart/start`、`DELETE /api/files/<id>`（软删除）、`POST /api/files/<id>/restore`、`POST /api/reconcile`（过期意图标记、回收站候选列出，不自动删桶）。

## 实测

2026-12-14 在 titan 上拿 U3 真桶跑通：intent → PUT 直传 → complete（VERIFY=1）→ 302 下载，内容逐字节一致；软删除、恢复、对账都正常。测试文件已清掉，桶回到 0 对象。

已知坑（已修进代码，别改回去）：

- `MaxOpenConns(1)` 时，查 backends 的 rows 游标还没关就再查用量会死锁。`pickBackend` 和 `quota` 都是先把 backends 全读出来、关掉游标，再逐个算用量。
- 下载时跟随 302 不能把 freepool 的 Bearer token 带给 U3，否则 U3 会因同时出现两种认证方式报 AccessDenied。
- U3 正确端点是 `https://u3.altare.global`、区域 `auto`。文档示例的 `u3-asia.altare.global` 在 titan 上 DNS 解析失败。
