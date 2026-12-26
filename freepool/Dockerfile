# FreePool — 多阶段构建：前端（node）+ Go 静态编译 + 最小 Alpine 运行时。
# 构建命令与仓库 README 一致（CGO_ENABLED=0 静态二进制）。
# 运行时只含二进制 + wget（供 HEALTHCHECK 用），不含源码与密钥。
# 前端在 node 阶段构建（npm ci + npm run build），产物 dist 由 Go
# 阶段拷入并通过 go:embed 编进二进制；本地 go build 前也要先在
# freepool/ui 里跑一次 npm run build（见 freepool/ui/README.md）。
FROM node:24-alpine AS uibuild
WORKDIR /ui
COPY ui/package.json ui/package-lock.json ./
RUN npm ci
COPY ui/ ./
RUN npm run build

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=uibuild /ui/dist ./ui/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" -o /out/freepool .

FROM alpine:3.22
RUN addgroup -S freepool && adduser -S -G freepool -u 10001 freepool \
    && mkdir -p /data /config && chown freepool:freepool /data /config
COPY --from=build /out/freepool /usr/local/bin/freepool
USER freepool
VOLUME ["/data"]
EXPOSE 8080
# /api/health 不需要认证，可直接探活。
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/api/health || exit 1
ENTRYPOINT ["/usr/local/bin/freepool"]
