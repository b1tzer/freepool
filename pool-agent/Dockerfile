# pool-agent — 多阶段构建：Go 静态编译 + 最小 Alpine 运行时。
# 构建命令与仓库 README 一致（CGO_ENABLED=0 静态二进制）。
# 运行时只含二进制 + wget（供 HEALTHCHECK 用），不含源码与密钥。
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/pool-agent .

FROM alpine:3.22
RUN addgroup -S pool && adduser -S -G pool -u 10001 pool \
    && mkdir -p /data && chown pool:pool /data
COPY --from=build /out/pool-agent /usr/local/bin/pool-agent
USER pool
VOLUME ["/data"]
EXPOSE 3900
# /health 不需要认证，可直接探活。
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:3900/health || exit 1
ENTRYPOINT ["/usr/local/bin/pool-agent"]
