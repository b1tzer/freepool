#!/usr/bin/env bash
# FreePool 一键安装：检查环境 → 生成配置与密钥 → 拉起服务 → 打印访问信息。
# 用法：cp .env.example .env && ./install.sh
# （.env 不存在时脚本会先帮你复制一份；backends.json 不存在时也一样。）
set -euo pipefail
cd "$(dirname "$0")"

say() { printf '%s\n' "$*"; }

# ---------- 1. 检查 docker ----------
if ! command -v docker >/dev/null 2>&1; then
    say "没有找到 docker，请先安装 Docker（https://docs.docker.com/get-docker/），再运行 ./install.sh。"
    exit 1
fi
if ! docker compose version >/dev/null 2>&1; then
    say "没有找到 docker compose 插件（docker compose version 失败），请升级 Docker 到自带 compose 的版本，再运行 ./install.sh。"
    exit 1
fi

# ---------- 2. 生成随机串 ----------
rand_hex() { # rand_hex <字节数>
    if command -v openssl >/dev/null 2>&1; then
        openssl rand -hex "$1"
    else
        LC_ALL=C tr -dc 'a-f0-9' </dev/urandom | head -c "$(( $1 * 2 ))"
    fi
}

# ---------- 3. 准备 .env ----------
if [ ! -f .env ]; then
    cp .env.example .env
    say "已从 .env.example 生成 .env。"
fi
# 给 .env 里空着的密钥填值（已有值一律不动）。
ensure_value() { # ensure_value <KEY> <VALUE>
    local key="$1" value="$2" cur
    cur="$(grep -E "^${key}=" .env | cut -d= -f2- || true)"
    if [ -z "${cur}" ]; then
        sed -i.bak "s|^${key}=.*|${key}=${value}|" .env
        rm -f .env.bak
        say "已生成 ${key}。"
    fi
}
ensure_value FREEPOOL_TOKEN "$(rand_hex 16)"
ensure_value FREEPOOL_SECRET_KEY "$(rand_hex 32)"
ensure_value POOL_ACCESS_KEY "$(rand_hex 10)"
ensure_value POOL_SECRET_KEY "$(rand_hex 16)"

# ---------- 4. 准备 backends.json ----------
if [ ! -f backends.json ]; then
    cp backends.json.example backends.json
    say "已从 backends.json.example 生成 backends.json（单机一个本地盘后端）。"
fi
# 容器以非 root 用户运行，配置文件必须对它可读。
chmod 644 backends.json

# ---------- 5. 拉镜像（拉不到就本地构建）----------
say "正在拉取镜像（GHCR）..."
if ! docker compose pull; then
    say "从 GHCR 拉取失败，改为本地构建镜像（需要能访问 Go 模块代理）..."
    docker compose build
fi

# ---------- 6. 启动 ----------
docker compose up -d

# ---------- 7. 等健康 ----------
PORT="${FREEPOOL_HOST_PORT:-8080}"
# .env 里改过端口时用 .env 的值
if grep -qE '^FREEPOOL_HOST_PORT=' .env; then
    PORT="$(grep -E '^FREEPOOL_HOST_PORT=' .env | cut -d= -f2-)"
    [ -n "$PORT" ] || PORT=8080
fi
say "等待服务就绪..."
for _ in $(seq 1 30); do
    if curl -fsS "http://127.0.0.1:${PORT}/api/health" >/dev/null 2>&1; then
        break
    fi
    sleep 1
done
if ! curl -fsS "http://127.0.0.1:${PORT}/api/health" >/dev/null 2>&1; then
    say "服务 30 秒内没有就绪，请用 docker compose logs freepool 查看日志。"
    exit 1
fi

# ---------- 8. 打印访问信息 ----------
TOKEN="$(grep -E '^FREEPOOL_TOKEN=' .env | cut -d= -f2-)"
say ""
say "安装完成！"
say "  访问地址：http://localhost:${PORT}/"
say "  API token：${TOKEN}"
say "  ※ token 只在这里显示一次，请立刻保存到 Vaultwarden（.env 文件里也有）。"
say ""
say "常用命令："
say "  查看状态  docker compose ps"
say "  查看日志  docker compose logs -f freepool"
say "  升级      docker compose pull && docker compose up -d   （数据在 volume 里，升级不会丢）"
say "  停止      docker compose down        （不删数据）"
say "  彻底删除  docker compose down -v     （会删掉所有文件和数据，慎用）"
say ""
say "备份这几个地方就够了：freepool-data 卷（SQLite + 审计日志）、pool-data 卷（文件本身）、.env、backends.json。"
say "多节点部署、换存储、常见问题见 README 的 Docker 一节。"
