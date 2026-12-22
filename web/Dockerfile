# syntax=docker/dockerfile:1
# Web image: the Next.js /trade page as a standalone Node server. Used by `make demo`.
# web 镜像：把 Next.js 的 /trade 页面打成独立的 Node 服务。`make demo` 用它。
#
# Three stages: deps (pnpm install) → build (next build) → run (only .next/standalone + static files).
# The run stage has no pnpm, no source and no devDependencies.
# 三个阶段：deps（安装依赖）→ build（next build）→ run（只要 .next/standalone 和静态文件）。运行阶段没有 pnpm、源码和开发依赖。

# Node 24 is an LTS line, the same as on the dev machine and in CI.
# Node 24 是 LTS 版本，和开发机、CI 一致。
FROM node:24-alpine AS deps
WORKDIR /app
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
# Install the exact pnpm named by package.json's "packageManager" (one source of truth), then the deps
# exactly as locked. The cache mount keeps pnpm's store between builds.
# 安装 package.json 里 packageManager 指定的那个 pnpm（版本只写一处），再按锁文件原样装依赖。缓存挂载让 pnpm 的存储在多次构建之间复用。
RUN npm install -g "$(node -p 'require("./package.json").packageManager')" && \
    pnpm config set store-dir /pnpm/store
RUN --mount=type=cache,id=pnpm-store,target=/pnpm/store pnpm install --frozen-lockfile

FROM deps AS build
COPY . .
# Next resolves rewrites() at build time into .next/routes-manifest.json, so the API address is a build
# argument, not a runtime env: "api" is the compose service name, resolved by Docker's DNS.
# Next 在构建时就把 rewrites() 算好写进 .next/routes-manifest.json，所以接口地址是构建参数，不是运行时环境变量：
# "api" 是 compose 里的服务名，由 Docker 的 DNS 解析。
ARG API_ORIGIN=http://api:8080
ENV API_ORIGIN=$API_ORIGIN NEXT_TELEMETRY_DISABLED=1
RUN pnpm build

FROM node:24-alpine AS run
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 PORT=3000 HOSTNAME=0.0.0.0
# output: "standalone" (next.config.ts) puts server.js plus only the node_modules it needs here.
# output: "standalone"（next.config.ts）会把 server.js 和它真正需要的 node_modules 放在这里。
COPY --from=build --chown=node:node /app/.next/standalone ./
COPY --from=build --chown=node:node /app/.next/static ./.next/static
# The official image already has a non-root "node" user. 官方镜像自带非 root 的 node 用户。
USER node
EXPOSE 3000
CMD ["node", "server.js"]
