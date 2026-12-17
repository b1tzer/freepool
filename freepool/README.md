# FreePool — Go 版

Python 原型 `../freepool.py` 的 Go 重写，同接口、同数据库结构、同业务取舍。2026-12-14 起，Go 是主实现，Python 原型只留作对照。

## 为什么是 Go

- 单个静态二进制，`CGO_ENABLED=0` 交叉编译到 titan（ARM）直接跑，不用在服务器上装运行时和依赖。
- 并发和常驻服务比标准库 `http.server` 的 Python 原型稳得多。
- 纯 Go 驱动，不用 cgo，交叉编译不折腾：SQLite（modernc.org/sqlite）、MySQL（go-sql-driver/mysql）、Postgres（lib/pq）、Redis（go-redis/v9）。

## 结构

- `main.go` — 配置（全走环境变量）、启动、路由
- `sigv4.go` — SigV4 预签名和签名请求。注意里面写明的两个 U3 实测教训：预签名 SignedHeaders 只能是客户端实际会发的头（PUT 是 `content-type;host`，GET 是 `host`）；签名请求要发一个中性 User-Agent，Cloudflare 会拦 Python/Go 默认 UA（1010）。
- `store.go` — `Store` 接口（元数据读写）+ 共享的 best-fit 选盘和 85% 停写
- `store_sql.go` — `Store` 的 SQL 实现：SQLite / MySQL / PostgreSQL（database/sql + 方言适配：占位符、`ord` 列、upsert）
- `store_redis.go` — `Store` 的 Redis 实现：键设计、Lua 原子迁移、用量计数器 + 对账自愈
- `handlers.go` — 全部 API
- `nodes.go` — GET /api/nodes：服务端逐个调 pool-agent 的 `GET /health`（无认证、无密钥），汇总三块本地盘的在线状态
- `ui.go` + `ui/index.html` — 管理界面（中文），`go:embed` 编进二进制，`/` 直接输出；登录 token 存浏览器 localStorage，上传走预签名直传
- `sigv4_test.go`、`store_test.go`、`nodes_test.go`、`store_conformance_test.go` — AWS 官方示例签名、预签名结构、分层放置和 85% 停写、节点状态解析、文件列表/回收站、以及同一套场景在 SQLite 和 Redis（miniredis）上的 conformance 测试

## 存储后端（元数据可替换）

元数据只存文件信息和 file → backend 映射，通过 `Store` 接口访问，`FREEPOOL_STORE` 选择实现（默认 `sqlite`，行为和以前完全一致）：

| `FREEPOOL_STORE` | 说明 | 连接配置 |
|---|---|---|
| `sqlite`（默认） | 单文件，零配置，个人自用首选 | `FREEPOOL_DB`（默认 `freepool.db`） |
| `mysql` | MySQL / MariaDB，database/sql + go-sql-driver | `FREEPOOL_DSN`，如 `user:pass@tcp(127.0.0.1:3306)/freepool` |
| `postgres` | PostgreSQL，database/sql + lib/pq | `FREEPOOL_DSN`，如 `postgres://user:pass@127.0.0.1:5432/freepool?sslmode=disable` |
| `redis` | Redis 协议（自建、Upstash、Redis Cloud 都行），go-redis | `FREEPOOL_DSN`，`redis://` URL 或 `host:port`（默认 `127.0.0.1:6379`） |

切换时启动即校验：`FREEPOOL_STORE` 写错、DSN 为空或连不上，启动直接报错退出，不会悄悄 fallback 到 SQLite。

方言差异只有三处：占位符（Postgres 用 `$1..$n`）、建表 DDL、upsert（SQLite `INSERT OR REPLACE`、MySQL `ON DUPLICATE KEY UPDATE`、Postgres `ON CONFLICT`）。MySQL/Postgres 的 backends 表多一列 `ord`，用来保住 backends.json 的顺序（SQLite 靠 rowid，其他库没有 rowid）。

Redis 的键（前缀 `fp:`）：`fp:backend:<name>` hash、`fp:backends` 有序列表、`fp:file:<id>` hash、`fp:files:all` / `fp:files:trash` / `fp:intents` 三个 sorted set、`fp:hash:<sha256>:<size>` 去重索引、`fp:used:<backend>` / `fp:reserved:<backend>` 计数器。状态迁移（完成、过期、软删除、恢复）都走 Lua 脚本，保证文件行和计数器原子更新；`/api/reconcile` 会全量扫描重算计数器，自愈漂移。注意一个和 SQL 的细微差别：SQL 的 reserved 是“当前仍未过期”的意图，Redis 计数器是从创建数到终态的，意图过期到下次 reconcile 之间 reserved 会偏高一点（只会保守地挡写入，不会多分配），reconcile 后即一致。

换存储的迁移：v0.1.0 没有内置 `migrate` 子命令。空库切换直接改环境变量重启就行；已有数据的实例要切换，需要把旧库的记录搬过去（两个实现是同一个 `Store` 接口，复制就是 ListBackends/ListFiles/GetFile 读出来、SaveBackends/CreateFile 写进去），否则新库是空的，旧文件会变成桶里的孤儿对象（文件本身还在，但 FreePool 看不到）。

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
