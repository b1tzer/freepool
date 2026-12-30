# FreePool — Go 版

Python 原型 `../freepool.py` 的 Go 重写，同接口、同数据库结构、同业务取舍。2026-12-14 起，Go 是主实现，Python 原型只留作对照。

## 为什么是 Go

- 单个静态二进制，`CGO_ENABLED=0` 交叉编译到 titan（ARM）直接跑，不用在服务器上装运行时和依赖。
- 并发和常驻服务比标准库 `http.server` 的 Python 原型稳得多。
- 纯 Go 驱动，不用 cgo，交叉编译不折腾：SQLite（modernc.org/sqlite）、MySQL（go-sql-driver/mysql）、Postgres（lib/pq）、Redis（go-redis/v9）。

## 结构

- `main.go` — 配置（全走环境变量）、启动、路由
- `sigv4.go` — SigV4 预签名和签名请求。注意里面写明的两个 U3 实测教训：预签名 SignedHeaders 只能是客户端实际会发的头（PUT 是 `content-type;host`，GET 是 `host`）；签名请求要发一个中性 User-Agent，Cloudflare 会拦 Python/Go 默认 UA（1010）。
- `store.go` — `Store` 接口（元数据读写）+ 共享的 best-fit 选盘和停写线（默认 95%，可设 50%–100%）
- `store_sql.go` — `Store` 的 SQL 实现：SQLite / MySQL / PostgreSQL（database/sql + 方言适配：占位符、`ord` 列、upsert）
- `store_redis.go` — `Store` 的 Redis 实现：键设计、Lua 原子迁移、用量计数器 + 对账自愈
- `handlers.go` — 全部 API
- `auth.go` — OAuth 登录（GitHub / Google）、session cookie、白名单、CSRF、设置 API
- `settings.go` — 设置的缓存、校验、落盘（secret 加密存）；`crypto.go` — 主密钥、AES-256-GCM 加密、HMAC 签名
- `nodes.go` — GET /api/nodes：服务端逐个调 pool-agent 的 `GET /health`（无认证、无密钥），汇总三块本地盘的在线状态
- `ui.go` + `ui/` — 管理界面（中文，v0.7.0：Vite + React + TypeScript + Tailwind CSS + shadcn/ui；`npm run build` 出 `ui/dist`，`go:embed` 编进二进制，`/` 直接输出；本地 `go build` 前要先在 `ui/` 里跑一次构建，Dockerfile 里有 node 构建阶段）；登录支持用户名密码或 GitHub / Google OAuth，左侧导航分 存储（概览/文件/回收站）和 系统（审计日志/设置）
- `sigv4_test.go`、`store_test.go`、`nodes_test.go`、`store_conformance_test.go` — AWS 官方示例签名、预签名结构、best-fit 放置和停写线、节点状态解析、文件列表/回收站、以及同一套场景在 SQLite 和 Redis（miniredis）上的 conformance 测试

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

Redis 的键（前缀 `fp:`）：`fp:backend:<name>` hash、`fp:backends` 有序列表、`fp:file:<id>` hash、`fp:files:all` / `fp:files:trash` / `fp:intents` 三个 sorted set、`fp:hash:<sha256>:<size>` 去重索引、`fp:used:<backend>` / `fp:reserved:<backend>` 计数器、`fp:audit` 列表（审计日志，最新在前，保留最近 10000 条）+ `fp:audit:seq` 序号。状态迁移（完成、过期、软删除、恢复、purge 抢占/完成）都走 Lua 脚本，保证文件行和计数器原子更新；`/api/reconcile` 会全量扫描重算计数器，自愈漂移。注意一个和 SQL 的细微差别：SQL 的 reserved 是“当前仍未过期”的意图，Redis 计数器是从创建数到终态的，意图过期到下次 reconcile 之间 reserved 会偏高一点（只会保守地挡写入，不会多分配），reconcile 后即一致。SQL 侧的审计在 `audit_log` 表里（三个方言的 DDL 各自建表，现有库启动时自动建）。

换存储的迁移：v0.1.0 没有内置 `migrate` 子命令。空库切换直接改环境变量重启就行；已有数据的实例要切换，需要把旧库的记录搬过去（两个实现是同一个 `Store` 接口，复制就是 ListBackends/ListFiles/GetFile 读出来、SaveBackends/CreateFile 写进去），否则新库是空的，旧文件会变成桶里的孤儿对象（文件本身还在，但 FreePool 看不到）。

## 登录与设置

登录有三种，API 一律认：

- **API token**（`FREEPOOL_TOKEN`）：调接口用。
- **用户名密码**（v0.14.0）：网页登录用。没设过密码时，用户名是 `admin`、密码就是 API token；设过之后改用新密码。会话 30 天有效，只存在内存里，重启后要重新登录。
- **OAuth 登录**（GitHub / Google）：授权码流程，成功后发一个 HMAC 签名的 session cookie（HttpOnly、SameSite=Lax、HTTPS 时 Secure，7 天有效），不用 token 也能进网页。OAuth 只验证“你是谁”，能不能进由本站的白名单判断。

白名单默认只放 `b1tzer`（GitHub 用户名）和 `wk983843@gmail.com`（Google 邮箱），在设置里改，比较时忽略大小写。

### OAuth 应用（已建好）

- GitHub OAuth App「FreePool」（b1tzer 名下），回调 `https://files.xpro.wang/auth/github/callback`。
- Google OAuth 客户端「FreePool」（项目 `freepool-518011`，wk983843@gmail.com 名下，同意屏幕 External、Testing 状态、测试用户只有自己），回调 `https://files.xpro.wang/auth/google/callback`。

换域名或新建应用时，回调地址要和上面保持一致（`https://<你的域名>/auth/<github|google>/callback`），否则提供方会拒绝。

### 设置存在哪、怎么生效

设置存在元数据 store 里（SQL 是 `settings` 表，Redis 是 `fp:settings` hash），启动时读进内存缓存，请求不查库。改设置立即生效，不用重启；唯一例外是**元数据存储后端本身**（SQLite / MySQL / Postgres / Redis）的切换，改 `FREEPOOL_STORE` 后重启才行，设置界面里没有这一项。

| 设置 | 默认 | 说明 |
|---|---|---|
| GitHub / Google 登录开关、Client ID、Client Secret | 关闭、空 | Client Secret 存之前用 AES-256-GCM 加密，API 只返回“已设置 + 末 4 位”，留空表示不改 |
| 登录白名单 | `b1tzer` / `wk983843@gmail.com` | 逗号分隔；GitHub 用户名、Google 邮箱 |
| 上传完成时 HEAD 核对 | 开 | 关掉后 `/api/complete` 不校验远端大小 |
| 停写线（界面叫“保留空间”） | 95% | 0.5–1.0；回收站里的文件目前不计入已用空间；`/api/quota` 返回的 `write_stop_fraction` 和界面红线都跟着变 |
| 回收站保留天数 | 7 天 | 1–90；后台每小时清理一次，手动对账也会清理，到期的彻底删除 |

环境变量只负责**播种**：`FREEPOOL_GITHUB_CLIENT_ID` / `FREEPOOL_GITHUB_CLIENT_SECRET`、`FREEPOOL_GOOGLE_CLIENT_ID` / `FREEPOOL_GOOGLE_CLIENT_SECRET`、`FREEPOOL_ALLOWED_GITHUB_USERS` / `FREEPOOL_ALLOWED_GOOGLE_EMAILS`、`FREEPOOL_VERIFY`（播种 verify 开关），只有对应设置还是空的时候才写入，设置里一旦保存过，环境变量就不再覆盖。

### 主密钥

`FREEPOOL_SECRET_KEY`（32 字节，64 个十六进制字符或 base64）是唯一的主密钥：OAuth secret 的加密和 session cookie 的签名都从它派生（用途不同、派生出的密钥不同）。没配它时，首次启动自动生成一个 0600 的 `secret.key` 文件（Docker 里是 `/data/secret.key`，`FREEPOOL_SECRET_KEY_FILE` 可改路径），日志里只写路径、不写密钥。**丢了它，存过的 OAuth secret 解不开、所有登录会话失效**，和数据库一起备份。

### CSRF

设置保存（POST /api/settings）用双重提交 CSRF：cookie 会话要先 GET /api/csrf 拿 token、再放进 `X-CSRF-Token` 请求头；Bearer token 调用不需要（token 本身就是凭证，浏览器不会自动带它）。设置保存会写审计日志（`settings` 操作，只记改了哪些 key，不记值）。

## 构建

```sh
export PATH=$HOME/local/go/bin:$PATH   # Go 1.24 在 ~/local/go
go test -timeout 120s ./...
# 前端先构建（v0.7.0 起必需：ui.go 用 go:embed 嵌 ui/dist，dist 不存在时 go build 直接报错）：
(cd ui && npm ci && npm run build)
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

只听 127.0.0.1（`FREEPOOL_HOST` 可改，默认 127.0.0.1；Docker 里设为 0.0.0.0），前面用 titan 现成的 nginx 反代 + HTTPS。

## Docker

镜像 `ghcr.io/b1tzer/freepool`，多阶段构建（`golang:1.26-alpine` 编译静态二进制 → `alpine:3.22` 运行时），非 root（uid 10001），数据目录 `/data`（SQLite + audit.log），配置挂载 `/config/backends.json`，HEALTHCHECK 调 `/api/health`。构建：`docker build -t freepool .`。完整一键部署见根 README 的 Docker 一节和 `docker-compose.yml`。

后端地址：`backends.json` 里每个后端可以有 `public_endpoint`——预签名 URL（浏览器直传用）走它，服务端核对（HEAD/DELETE/List）走 `endpoint`。单机 compose 里 endpoint 是 `http://pool-agent:3900`，public_endpoint 是 `http://localhost:3900`。

## API

和 Python 版一致：`GET /api/health`、`GET /api/quota`（返回 `write_stop_fraction`，即当前停写线）、`GET /api/nodes`、`GET /api/files`（`?trash=1` 看回收站，`?folder_id=<id>` 看一个文件夹并返回 `folders` 聚合 + 面包屑，`?prefix=目录/` 是旧版兼容）、`GET /api/folders`（子文件夹列表，`?tree=1` 返回整棵树）、`POST /api/folders`（新建文件夹）、`POST /api/folders/<id>/rename`、`POST /api/folders/<id>/move`、`DELETE /api/folders/<id>`（递归进回收站）、`POST /api/files/<id>/move`（移动文件）、`GET /api/download?id=`（302 到预签名 GET）、`GET /api/download-url?id=`、`POST /api/upload-intent`（带 sha256 时去重，`folder_id` 指定文件夹，或旧版名字带 `/` 自动建文件夹；对象 key 是扁平的文件 id）、`POST /api/complete`（VERIFY=1 时 HEAD 核对大小；条件更新，并发完成幂等）、`POST /api/multipart/start`、`DELETE /api/files/<id>`（软删除，仅已完成文件）、`POST /api/files/<id>/restore`（文件夹已删时恢复到根目录）、`POST /api/files/<id>/purge`（彻底删除回收站文件：抢占 → 删对象 → HEAD 验 404 → 删行 + 审计；崩溃后残留的 purging 行在启动时回滚到回收站）、`POST /api/files/purge-all`（清空回收站，每次最多 200 个，返回 `remaining` + `has_more`）、`POST /api/files/restore-all`（全部恢复，每次最多 200 个，返回 `remaining` + `has_more`）、`GET /api/audit?limit=100&action=`（审计日志）、`POST /api/reconcile`（过期意图标记、HEAD 核对已完成对象、孤儿对象只上报不自动删、活文件 folder_id 指向缺失文件夹时上报 `dangling_folders`；旧字段 `trash_ready_for_physical_delete` 已取消）。

登录与设置：`GET /auth/github`、`/auth/google`（跳提供方登录）、`GET /auth/github/callback`、`/auth/google/callback`（校验 state、换 token、取身份、过白名单、发 session cookie，失败返回中文错误页）、`POST /api/logout`（清 session cookie）、`GET /api/auth-config`（公开，只返回两个登录开关）、`GET /api/csrf`（取 CSRF token）、`GET /api/settings`（secret 只返回 `has_secret` + 末 4 位）、`POST /api/settings`（保存并校验；cookie 会话要带 `X-CSRF-Token`，Bearer 免 CSRF；secret 留空表示不改）。除 `/api/health` 和 `/api/auth-config` 外，所有 `/api/*` 都要 Bearer token 或有效的 session cookie。

审计：所有变更写 `audit_log`（库）+ `FREEPOOL_AUDIT_FILE`（默认 `/srv/freepool/audit.log`，0600，JSON-lines），只记 key 名/对象 key、不记密钥值。并发：状态迁移全是条件更新（见 `store.go`），`concurrency_test.go` 覆盖 10 并发 purge 恰好 1 个赢、purge 对恢复恰好一个赢、complete 对软删除终态唯一且用量账一致。

## 文件夹（v0.5.0，元数据层）

文件夹只是元数据表里的一行（`folders` 表 / Redis `fp:folder:*`），后端上没有任何目录或占位对象。文件带 `folder_id`（空 = 根目录），名字只存 basename；虚拟路径（`照片/2026/a.jpg`）由 `folders.go` 的 `virtualPath` 沿父链拼出来，WebDAV 挂载（v0.6.0）复用同一批 helper。对象 key 从 v0.5.0 起是扁平的文件 id，改名/移动文件夹不改 key；老文件保留原来的 key，永不重写。

- 同一父文件夹下名字唯一；移进自己或子孙文件夹返回 409；改名/移动/删除都走条件更新（和 purge 抢占同一套 applied 模式），并发移动只有一个赢。
- 删文件夹：子树里的活文件先进回收站，再删文件夹行；空文件夹直接消失。文件夹本身没有回收站状态，恢复时文件夹没了就回到根目录。
- 迁移：每次打开 store 时跑一次，幂等——名字里带 `/` 的老文件拆成文件夹行 + basename，key 不动。发版前已在真实旧库的拷贝上验证过。

## WebDAV（v0.6.0，原生挂载）

挂在 freepool 二进制内部（`dav.go`），与 REST API 共用 store、审计和设置，挂载路径固定为 `/dav`（v0.6.2 起不可改），挂在现有域名上：`https://files.xpro.wang/dav/`（没有单独子域名）。设置页 WebDAV 区开关，默认关；开关即时生效。

- **认证：** HTTP Basic（设置里的用户名/密码，密码 AES-GCM 加密存储，界面掩码、留空不改），Bearer token 和 OAuth session cookie 也可。未授权返回 401 + Basic challenge。
- **方法：** OPTIONS（`DAV: 1, 2`）、PROPFIND（Depth 0/1，infinity 按 `dav_max_depth` 截到 1）、GET、HEAD、PUT、DELETE、MKCOL、MOVE、COPY、LOCK、UNLOCK、PROPPATCH。所有变更写审计（`dav-put`、`dav-delete` 等）。GET 文件夹返回纯 HTML 目录页（v0.6.3），浏览器打开 `/dav/` 能直接看到文件列表；GET 文件是下载（302 到预签名地址，Range 走中转）。
- **上传——全部服务器中转（v0.9.2 起，重定向模式已删除）：** 请求体经 FreePool 流向后端，复用 intent → PUT → complete（HEAD 核对）流程。有 Content-Length 直接流式上传；chunked/无长度先落盘到 `<db 目录>/.dav-staging`（启动时清孤儿文件），再上传。单 PUT ≤ 5 GiB（`dav_max_upload_bytes`，超了 413），停写线适用（507）。前面有 Cloudflare 代理时，Free/Pro 套餐的单个请求体上限是 100 MB，会先于这个限制生效。新建 201、覆盖 204（v0.14.6 起原地替换，旧内容不保留）。PUT 不自动建中间文件夹，父目录不存在返回 409。REST 客户端直传预签名地址后没调 `/complete` 的，下次 DAV 访问时懒完成（HEAD 核对后发布）。
- **GET：** 小于 100 MiB 的文件由服务器中转、直接返回 200（floccus 等客户端把 3xx 当错误）；更大的 302 到预签名下载地址（同 `/api/download`）；Range GET 一律走服务器中转（重定向会丢 Range 头）。所有 DAV 响应带 `Cache-Control: no-store`，302 还带 `Accept-Ranges: bytes`，否则前面的 CDN（Cloudflare）可能为 Range 请求拉取整个对象而不带 Range 头，导致 Range GET 变成 302（v0.6.1 修复）。
- **存储来源（`dav_backend`）：** 为空 = 与网页上传一样的最佳适配；填后端名（`u3` / `gaia-disk` / `titan-disk` / `sphinx-disk`）则 WebDAV 上传只进该后端，保存时校验名字存在。
- **MOVE** 只改元数据，跨后端也行。**COPY** 只限同一后端（否则 502）：U3 用 S3 CopyObject，pool-agent 用服务器中转流式复制——pool-agent 没有 CopyObject（它对 CopyObject 返回 200 但存一个空对象），所以复制完一定 HEAD 核对大小，不对就回退到中转复制。文件夹 COPY 递归。
- **LOCK：** 独占写锁，只在内存里（重启丢失），超时取 `dav_lock_timeout_seconds`（默认 3600），带 `If` 头的 LOCK 是刷新，PROPFIND 带 `lockdiscovery`。没带 token 对锁定资源 PUT/DELETE/MOVE 返回 423。
- **PROPPATCH / 死属性：** 按文件/文件夹存（`dav_props` 表 / Redis hash），逐属性回状态；live 属性（resourcetype、getcontentlength 等）受保护（403）。`allprop` 会带上死属性。
- **v1 限制：** 超过 5 GiB 没有分片中转上传，不支持 lock-null 资源，没有单独的 `dav.xpro.wang` 子域名。面向用户的 S3 兼容网关是另外的事。
- **客户端：** rclone（`rclone config create fp webdav url https://files.xpro.wang/dav/ user dav pass …`；2026-12-17 已在本地测试实例上用 rclone 1.76.1 验证：MKCOL、PUT、GET 逐字节一致（含 20 MB 文件）、MOVE、COPY、中文名、LOCK 423/204）、macOS Finder（连接服务器）、任何支持 Basic 认证的 DAV 客户端。

## 计划中的改动（未实现，待确认）

上传下载全部由服务器中转、去掉网页 5 GiB 上限、覆盖的旧内容进回收站。概要见根 README 的 “Planned changes” 一节；本文其余部分描述的都是当前行为。

## 实测

2026-12-14 在 titan 上拿 U3 真桶跑通：intent → PUT 直传 → complete（VERIFY=1）→ 302 下载，内容逐字节一致；软删除、恢复、对账都正常。测试文件已清掉，桶回到 0 对象。

已知坑（已修进代码，别改回去）：

- `MaxOpenConns(1)` 时，查 backends 的 rows 游标还没关就再查用量会死锁。`pickBackend` 和 `quota` 都是先把 backends 全读出来、关掉游标，再逐个算用量。
- 下载时跟随 302 不能把 freepool 的 Bearer token 带给 U3，否则 U3 会因同时出现两种认证方式报 AccessDenied。
- U3 正确端点是 `https://u3.altare.global`、区域 `auto`。文档示例的 `u3-asia.altare.global` 在 titan 上 DNS 解析失败。
