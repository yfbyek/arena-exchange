# syntax=docker/dockerfile:1
# API image (cmd/exchange + cmd/recon), built in two stages. Used by `make demo` (deploy/docker-compose.yml).
# 接口镜像（cmd/exchange 和 cmd/recon），分两个阶段构建。`make demo` 用它（见 deploy/docker-compose.yml）。
#
# Stage 1 has the whole Go toolchain (~300 MB); stage 2 keeps only the two static binaries on a small Alpine,
# so the image that runs is a few tens of MB and has no compiler in it.
# 第一阶段带完整的 Go 工具链（约 300 MB）；第二阶段只把两个静态二进制放到小小的 Alpine 上，
# 所以真正运行的镜像只有几十 MB，里面也没有编译器。

# ── Stage 1: build 构建 ──
# The tag must be at least go.mod's `go` line (1.26.5); 1.26 is the newest 1.26.x patch.
# 标签不能低于 go.mod 的 go 版本（1.26.5）；1.26 指向最新的 1.26.x 补丁版本。
FROM golang:1.26-alpine AS build
WORKDIR /src

# Copy only go.mod/go.sum first: this layer (the module download) is reused until the deps change,
# like copying package.json before `npm ci` in a Node Dockerfile.
# 先只复制 go.mod/go.sum：依赖不变时这一层（下载模块）直接复用，和 Node 的 Dockerfile 先复制 package.json 再 npm ci 一样。
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
# CGO_ENABLED=0 → a static binary with no libc dependency, so it runs on any base image.
# -trimpath drops local paths from the binary; -s -w drop debug symbols (smaller image).
# CGO_ENABLED=0 → 静态二进制，不依赖 libc，放在哪个基础镜像上都能跑。-trimpath 去掉本机路径，-s -w 去掉调试符号（镜像更小）。
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/exchange ./cmd/exchange && \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/recon ./cmd/recon

# ── Stage 2: run 运行 ──
# Alpine instead of distroless/scratch: its busybox `wget` lets compose run a healthcheck.
# 用 Alpine 而不是 distroless/scratch：它自带 busybox 的 wget，compose 才能做健康检查。
FROM alpine:3
# A fixed non-root user: if the process is ever compromised it is not root in the container.
# 固定的非 root 用户：就算进程被攻破，它在容器里也不是 root。
RUN adduser -D -H -u 10001 arena
COPY --from=build /out/exchange /out/recon /usr/local/bin/
USER arena
# Inside a container the API must listen on every interface (the default is loopback only), or the web
# container and the published port can't reach it. The DSN and ADMIN_KEY come from compose.
# 容器里接口必须听所有网卡（默认只听回环），否则 web 容器和映射出去的端口都连不上。DSN 和 ADMIN_KEY 由 compose 传入。
ENV HTTP_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["exchange"]
