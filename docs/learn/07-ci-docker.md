# 07 · CI and Docker 持续集成和 Docker

GitHub Actions · multi-stage Dockerfiles · docker compose profiles, healthchecks, initdb

> **Goal 目标：** an interviewer who opens the repo sees a green CI badge, and can run the whole exchange (MySQL + Go API + Next.js page) with `make demo`. This chapter explains how both work, compared with what you already know from Node.js. The files are `.github/workflows/ci.yml`, `Dockerfile`, `web/Dockerfile`, `deploy/docker-compose.yml` and the `demo` targets in `Makefile`.
>
> 面试官打开仓库，能看到绿色的 CI 徽章，并且用 `make demo` 一条命令跑起整个交易所（MySQL + Go 接口 + Next.js 页面）。本章拿你熟悉的 Node.js 做对照，讲这两件事怎么实现。涉及的文件是 `.github/workflows/ci.yml`、`Dockerfile`、`web/Dockerfile`、`deploy/docker-compose.yml` 和 `Makefile` 里的 `demo` 命令。

---

## 1. What CI is CI 是什么

**Continuous integration** means: every push and every pull request is built and tested automatically on a clean machine, and the result is shown next to the commit. In a Node project you have probably seen a workflow that runs `npm ci && npm test` on each PR; ours does the same for Go and for the web page. The point is not the tests themselves (you can run them locally) but that they run **every time, on a machine with nothing installed**, so "works on my laptop" can't sneak in: a forgotten `gofmt`, a test that only passes because your local database has old data, a lockfile you didn't commit.

**持续集成**的意思是：每次推送、每个 PR 都会在一台干净的机器上自动构建和测试，结果显示在提交旁边。Node 项目里你多半见过在每个 PR 上跑 `npm ci && npm test` 的工作流；我们的 CI 对 Go 和网页做同样的事。重点不在测试本身（本地也能跑），而在于它们**每次都跑、在什么都没装的机器上跑**，这样「我电脑上是好的」就混不进来：忘了 `gofmt`、某个测试只因为本地库里有旧数据才通过、锁文件没提交，都会被抓住。

### 1.1 The vocabulary 术语

| GitHub Actions | What it is 是什么 | Node-world analogy Node 类比 |
|---|---|---|
| workflow | one YAML file in `.github/workflows/`; ours is `ci.yml` 一个 YAML 文件 | a `package.json` `scripts` entry that a robot runs 机器人替你跑的脚本 |
| trigger (`on:`) | which events start it: we use `push` and `pull_request` to `main` 什么事件触发 | a git hook (Husky), but on GitHub's side |
| job | a group of steps on **one fresh VM**; jobs run **in parallel** 一台全新虚拟机上的一组步骤，各 job 并行 | one terminal tab |
| step | one command (`run:`) or one reusable action (`uses:`) 一条命令或一个现成的 action | one line of a shell script |
| runner | the VM, `ubuntu-latest`: Docker, git and curl are preinstalled 虚拟机 | a CI container image |
| action | a published, versioned step, e.g. `actions/setup-go@v7` 发布出来、带版本的步骤 | an npm package you call as a step |
| service container | a Docker container started next to the job, e.g. MySQL 和 job 一起启动的容器 | `docker run mysql` before `npm test` |

`@v7` pins the action's **major** version: you get its bug fixes, but not a breaking v8 by surprise, the same idea as `^7.0.0` in `package.json`.

`@v7` 固定的是 action 的**主版本**：能拿到修复，但不会突然变成不兼容的 v8，和 `package.json` 里的 `^7.0.0` 是一个意思。

---

## 2. Our `ci.yml`, job by job 逐个 job 读 `ci.yml`

Three jobs run at the same time; the badge is green only when all three pass.

三个 job 同时跑；三个都通过，徽章才是绿的。

### 2.1 Top of the file 文件开头

```yaml
on:
  push: { branches: [main] }
  pull_request: { branches: [main] }
permissions:
  contents: read                     # the job's token can only read the repo 只读
concurrency:
  group: ci-${{ github.ref }}
  cancel-in-progress: true           # a new push cancels the old run 新推送取消旧运行
```

`permissions: contents: read` is least privilege: CI never needs to write to the repo, so a compromised step can't push code. `concurrency` saves minutes: if you push twice in a row, only the newest run matters.

`permissions: contents: read` 是最小权限：CI 从不需要写仓库，所以就算某个步骤被攻破也推不了代码。`concurrency` 省时间：连推两次时，只有最新那次有意义。

### 2.2 Job `go`: format, vet, race tests, e2e

| Step 步骤 | What it does 做什么 | Why 为什么 |
|---|---|---|
| `services: mysql` | starts `mysql:8.0` on port 3306, with a healthcheck; the job waits until it is healthy 启动 MySQL，等健康检查通过 | the Go tests talk to a **real** MySQL, like locally (TECH-SPEC §12) 测试连真实 MySQL |
| `actions/checkout@v7` | clones the commit being tested 拉代码 | the VM starts empty 虚拟机一开始是空的 |
| `actions/setup-go@v7` with `go-version-file: go.mod` | installs exactly the Go in `go.mod` (1.26.5) and caches modules + build cache by `go.sum` 装 go.mod 里的版本并缓存 | one source of truth for the version; the cache makes reruns fast 版本只写一处；缓存让重跑更快 |
| Create `arena` + `arena_test` | `docker exec` the `mysql` client **inside the service container**, `CREATE DATABASE`, then pipe in `migrations/001_init.sql` 在服务容器里执行 mysql 客户端建库建表 | same as `make migrate`, and the runner needs no MySQL client 和 `make migrate` 一样，runner 不用装客户端 |
| `gofmt` | fails if `gofmt -l .` lists any file 有没格式化的文件就失败 | formatting is not a review topic in Go: the tool decides 格式由工具决定，不在评审里争 |
| `go vet ./...` | static checks (wrong `Printf` verbs, copied locks…) 静态检查 | cheap bugs caught before tests 便宜地提前抓 bug |
| `go test ./... -race -count=1 -p 1 -v` | all tests with the race detector, no cache, one package at a time 带竞争检测、不用缓存、逐包串行 | `-p 1` because packages share `arena_test`; `-count=1` because a cached "ok" proves nothing in CI 各包共用测试库；缓存的 ok 在 CI 里不算数 |
| skip guard 跳过检查 | fails if any test printed `--- SKIP` 有测试被跳过就失败 | `internal/testdb` **skips** when MySQL is unreachable (friendly locally); in CI that would be a green badge that tested nothing 本地友好，CI 里会变成「没测也绿」 |
| `e2e` | `scripts/e2e.sh`: builds the binary, starts its own server on `127.0.0.1:18080` against `DB_DSN` (the still-empty `arena`), trades over HTTP, restarts it, checks recon 端到端 | proves the pieces work **together**, including restart recovery 证明各部分连起来也对，包括重启恢复 |

`TEST_DB_DSN` and `DB_DSN` are set once at job level (`env:`), pointing at `127.0.0.1:3306`, the service's published port. Locally the same variables point at `:3307`; the code doesn't care which.

`TEST_DB_DSN` 和 `DB_DSN` 在 job 级 `env:` 里设一次，指向服务容器映射出来的 `127.0.0.1:3306`。本地同样的变量指向 `:3307`；代码不关心是哪个。

### 2.3 Job `web`: lint and build

```yaml
- uses: pnpm/action-setup@v6
  with: { package_json_file: web/package.json }   # pnpm version from "packageManager"
- uses: actions/setup-node@v7
  with: { node-version: 24, cache: pnpm, cache-dependency-path: web/pnpm-lock.yaml }
- run: pnpm install --frozen-lockfile
- run: pnpm lint
- run: pnpm build
```

`--frozen-lockfile` is pnpm's `npm ci`: it fails instead of quietly updating `pnpm-lock.yaml`, so CI installs exactly what you committed. `pnpm build` runs the TypeScript checker too, so a type error fails CI. Order matters: pnpm must be installed before `setup-node` can cache its store.

`--frozen-lockfile` 相当于 pnpm 的 `npm ci`：锁文件对不上就失败，而不是悄悄改 `pnpm-lock.yaml`，所以 CI 装的正好是你提交的版本。`pnpm build` 也会做类型检查，类型错了 CI 就失败。顺序有讲究：先装好 pnpm，`setup-node` 才能缓存它的存储目录。

### 2.4 Job `docker`: the demo images still build

`docker compose -f deploy/docker-compose.yml --profile full build` builds both images exactly as `make demo` would, without starting or pushing anything. Without this job, a change that breaks a Dockerfile (say, a new file the build needs is in `.dockerignore`) would only be found by the next person who runs `make demo`.

这个 job 按 `make demo` 的方式构建两个镜像，但不启动也不推送。没有它的话，弄坏 Dockerfile 的改动（比如构建要用的新文件被写进了 `.dockerignore`）要等下一个跑 `make demo` 的人才会发现。

---

## 3. Multi-stage Dockerfiles 多阶段构建

### 3.1 The Node version you know 你熟悉的 Node 写法

```dockerfile
FROM node:24-alpine
WORKDIR /app
COPY package.json pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile       # cached until the lockfile changes 锁文件不变就复用
COPY . .
RUN pnpm build
CMD ["node", "dist/server.js"]
```

Two ideas carry over directly. **Layer caching:** each instruction is a cached layer; copying the dependency manifest before the source means editing code doesn't reinstall dependencies. **Order = cache hits:** put what changes least first.

有两点可以直接搬过来。**层缓存：**每条指令是一层缓存；先复制依赖清单再复制源码，改代码就不会重装依赖。**顺序决定缓存命中：**变化最少的放最前面。

The problem with the single stage: the final image still has the compiler, every devDependency and the source. **Multi-stage** builds fix that: an early stage builds, the last stage starts from a clean, small base and `COPY --from=` only the output.

单阶段的问题：最终镜像里还留着编译器、所有开发依赖和源码。**多阶段**构建解决这个问题：前面的阶段负责构建，最后一个阶段从一个干净的小基础镜像开始，只用 `COPY --from=` 拿产物。

### 3.2 Our API image (`Dockerfile`) 接口镜像

```dockerfile
FROM golang:1.26-alpine AS build
COPY go.mod go.sum ./
RUN go mod download                 # = copying package.json before `npm ci` 依赖层
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/exchange ./cmd/exchange

FROM alpine:3
RUN adduser -D -H -u 10001 arena    # non-root user 非 root 用户
COPY --from=build /out/exchange /out/recon /usr/local/bin/
USER arena
ENV HTTP_ADDR=:8080
ENTRYPOINT ["exchange"]
```

Go is where multi-stage shines, because the output is **one file**. `CGO_ENABLED=0` makes it static (no libc needed), so the runtime stage needs nothing but the binary: our API image is about **34 MB**, versus ~300 MB for the Go toolchain image. A Node app can't shrink that far because it always needs `node` and `node_modules` at runtime.

Go 最适合多阶段构建，因为产物**只有一个文件**。`CGO_ENABLED=0` 生成静态二进制（不需要 libc），运行阶段除了这个文件什么都不要：我们的接口镜像约 **34 MB**，而 Go 工具链镜像约 300 MB。Node 应用缩不到这么小，因为运行时永远需要 `node` 和 `node_modules`。

Why `alpine` and not `scratch`/distroless (which are even smaller)? Alpine has busybox `wget`, which the compose healthcheck uses. `RUN --mount=type=cache` (in the real file) keeps Go's module and build caches between builds on your machine, like a persistent `~/.npm`.

为什么用 `alpine` 而不是更小的 `scratch`/distroless？因为 Alpine 自带 busybox 的 `wget`，compose 的健康检查要用。真实文件里的 `RUN --mount=type=cache` 让 Go 的模块和编译缓存在本机多次构建之间保留，类似一直存在的 `~/.npm`。

`.dockerignore` is the `.gitignore` of the build context: `web/`, `.git`, `.env` and screenshots are never sent to the Docker daemon, so builds are faster and secrets can't end up in a layer.

`.dockerignore` 是构建上下文的 `.gitignore`：`web/`、`.git`、`.env`、截图都不会发给 Docker 守护进程，构建更快，密钥也不会进镜像层。

### 3.3 Our web image (`web/Dockerfile`) 网页镜像

Three stages: `deps` (`pnpm install`) → `build` (`pnpm build`) → `run`. `next.config.ts` sets `output: "standalone"`, so `next build` writes `.next/standalone/`: a `server.js` plus **only** the `node_modules` files the server actually imports (Next traces them). The run stage copies that and `.next/static`, and runs `node server.js` as the built-in non-root `node` user, with no pnpm and no full `node_modules`.

三个阶段：`deps`（装依赖）→ `build`（构建）→ `run`。`next.config.ts` 设了 `output: "standalone"`，所以 `next build` 会生成 `.next/standalone/`：一个 `server.js`，加上服务器**真正用到的** `node_modules` 文件（Next 自己追踪出来）。运行阶段只复制它和 `.next/static`，用镜像自带的非 root 用户 `node` 执行 `node server.js`，没有 pnpm，也没有完整的 `node_modules`。

**The trap 坑:** the browser calls `/api/...` and Next rewrites it to the Go API (learn/05 §4). Next computes `rewrites()` **during `next build`** and stores the result in `.next/routes-manifest.json`. Setting `API_ORIGIN` when the container *starts* changes nothing. So the address is a **build argument**: `ARG API_ORIGIN=http://api:8080`, and `api` is the compose service name.

**坑：**浏览器请求 `/api/...`，Next 把它转发给 Go 接口（learn/05 §4）。Next 在 **`next build` 时**就算好 `rewrites()`，写进 `.next/routes-manifest.json`。容器*启动*时再设 `API_ORIGIN` 不起作用。所以这个地址是**构建参数**：`ARG API_ORIGIN=http://api:8080`，`api` 是 compose 里的服务名。

---

## 4. Compose: services, profiles, healthchecks, initdb

### 4.1 Services and their DNS names 服务和服务名

Each entry under `services:` is one container. Compose puts them on one private network where **the service name is the hostname**. That is why the API's DSN says `tcp(mysql:3306)` (not `127.0.0.1:3307`) and the web image proxies to `http://api:8080`. `127.0.0.1` inside a container means *that container itself*.

`services:` 下每一项是一个容器。compose 把它们放进同一个私有网络，**服务名就是主机名**。所以接口的 DSN 写 `tcp(mysql:3306)`（不是 `127.0.0.1:3307`），网页镜像代理到 `http://api:8080`。容器里的 `127.0.0.1` 指的是*这个容器自己*。

### 4.2 Bind addresses: `127.0.0.1:8080` vs `:8080` 监听地址

`HTTP_ADDR` now defaults to `127.0.0.1:8080`: on your laptop the API answers only to your own machine, not to everyone on the café Wi-Fi. Inside a container that would be wrong: requests from the web container and from the published port arrive on the container's network interface, not on its loopback. So the API image sets `HTTP_ADDR=:8080` (every interface), and **compose** controls exposure instead: `"127.0.0.1:${API_PORT:-8080}:8080"` publishes it on the host's loopback only. Same idea in Node: `app.listen(8080, "127.0.0.1")` vs `app.listen(8080)`.

`HTTP_ADDR` 现在默认是 `127.0.0.1:8080`：在笔记本上接口只回应本机，咖啡馆 Wi-Fi 上的其他人连不上。在容器里这就不对了：web 容器和映射端口过来的请求都从容器的网卡进来，而不是从它的回环地址。所以接口镜像设 `HTTP_ADDR=:8080`（所有网卡），对外暴露改由 **compose** 控制：`"127.0.0.1:${API_PORT:-8080}:8080"` 只映射到宿主机的回环地址。Node 里是同一回事：`app.listen(8080, "127.0.0.1")` 对比 `app.listen(8080)`。

### 4.3 Profiles 配置组

```yaml
  api:
    profiles: [full]
  web:
    profiles: [full]
```

A service with `profiles:` is **off** unless that profile is turned on. So `make up` (`docker compose up`) still starts only `mysql`, and the daily workflow (`make run`, `make web`, `make test`) is unchanged. `make demo` runs `docker compose --profile full up -d --build --wait`. Check it yourself: `docker compose -f deploy/docker-compose.yml config --services` prints only `mysql`; add `--profile full` and it prints all three. `make down` passes the profile too, because `down` without it leaves `api`/`web` running.

带 `profiles:` 的服务默认**不启动**，除非打开这个 profile。所以 `make up` 仍然只启动 `mysql`，日常的 `make run`、`make web`、`make test` 都不变。`make demo` 执行 `docker compose --profile full up -d --build --wait`。自己验证：`docker compose -f deploy/docker-compose.yml config --services` 只打印 `mysql`；加上 `--profile full` 就打印三个。`make down` 也带上了 profile，因为不带的话 `down` 会把 `api`/`web` 留着继续跑。

### 4.4 Healthchecks and `depends_on` 健康检查和启动顺序

`depends_on: [mysql]` alone only waits until the MySQL container has **started**, not until MySQL **accepts connections** (that takes seconds, longer on first start). The API would crash on its startup ping. With a healthcheck plus `condition: service_healthy`, compose waits for the real thing:

只写 `depends_on: [mysql]` 只会等 MySQL 容器**启动**，而不是等 MySQL **能接受连接**（要几秒，第一次更久）。接口启动时的 ping 就会失败退出。有了健康检查加 `condition: service_healthy`，compose 会等到真正可用：

```
mysql  healthy (mysqladmin ping)  →  api  healthy (wget /v1/docs)  →  web  healthy (wget /trade)
```

`up --wait` then blocks until every service is healthy, so when `make demo` returns, the page really loads.

`up --wait` 会一直等到所有服务都健康，所以 `make demo` 返回时页面是真的能打开。

### 4.5 initdb: the schema on a fresh volume 新数据卷自动建表

The official MySQL image runs every `*.sql` in `/docker-entrypoint-initdb.d/` into `MYSQL_DATABASE`, **only when the data volume is empty**. We mount `../migrations` there read-only, so a fresh clone gets the `arena` schema with no `make migrate`. On your existing dev volume nothing happens (it isn't empty), and `make migrate` still drops and recreates `arena` + `arena_test` as before. During that first init MySQL listens on a socket only, so the TCP healthcheck stays red until the schema is in.

官方 MySQL 镜像会把 `/docker-entrypoint-initdb.d/` 里的所有 `*.sql` 执行进 `MYSQL_DATABASE`，**只在数据卷为空时**。我们把 `../migrations` 只读挂到那里，所以新克隆的仓库不用 `make migrate` 就有 `arena` 的表。你现有的开发数据卷上什么也不会发生（它不是空的），`make migrate` 照旧删库重建两个库。首次初始化时 MySQL 只开 socket，所以走 TCP 的健康检查在建完表之前一直是红的。

### 4.6 `${VAR:-default}`

Compose substitutes environment variables like a shell: `${WEB_PORT:-3000}` is `$WEB_PORT` if set, else `3000`. `ADMIN_KEY: ${ADMIN_KEY:-}` passes your key through **without writing one into the file**; empty means `cmd/exchange` uses its dev default and logs a warning.

compose 像 shell 一样替换环境变量：`${WEB_PORT:-3000}` 表示设了就用 `$WEB_PORT`，没设就用 `3000`。`ADMIN_KEY: ${ADMIN_KEY:-}` 把你的密钥原样传进去，**文件里不写任何密钥**；为空时 `cmd/exchange` 用开发默认值并打印警告。

---

## 5. How our code does it 我们的代码怎么做

- [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml): jobs `go` (MySQL service, schema, gofmt, vet, `-race` tests with the skip guard, e2e), `web` (pnpm from `packageManager`, Node 24, lint, build) and `docker` (builds both images). 三个 job。
- [`Dockerfile`](../../Dockerfile): API, `golang:1.26-alpine` → `alpine:3`, static `exchange` + `recon`, user `arena` (uid 10001), `HTTP_ADDR=:8080`. 接口镜像。
- [`web/Dockerfile`](../../web/Dockerfile): `deps` → `build` (`ARG API_ORIGIN=http://api:8080`) → `run` (`node server.js` as `node`). 网页镜像。
- [`web/next.config.ts`](../../web/next.config.ts): `output: "standalone"`; the `/api/:path*` rewrite reads `API_ORIGIN`. 独立输出和代理。
- [`deploy/docker-compose.yml`](../../deploy/docker-compose.yml): `mysql` (no profile, initdb mount, healthcheck), `api` and `web` (profile `full`, healthchecks, `depends_on … service_healthy`), ports from `MYSQL_PORT`/`API_PORT`/`WEB_PORT`, all on `127.0.0.1`. 三个服务。
- [`Makefile`](../../Makefile): `demo`, `demo-down`, and `down` with the profile. 一条命令。
- [`cmd/exchange/main.go`](../../cmd/exchange/main.go): `defaultAddr = "127.0.0.1:8080"`. 默认只听回环。
- [`.dockerignore`](../../.dockerignore), [`web/.dockerignore`](../../web/.dockerignore): what never enters a build context. 构建上下文排除项。

Try it 动手：

```bash
make demo                                   # first run builds the images (a few minutes) 第一次要构建几分钟
open http://localhost:3000/trade            # register, Faucet, trade 注册、领币、交易
docker compose -f deploy/docker-compose.yml --profile full exec api recon   # recon inside the container
make demo-down                              # stop (data kept) 停止（数据保留）
API_PORT=18080 WEB_PORT=13000 make demo     # if 8080/3000 are taken 端口被占时
```

---

## 6. Common mistakes 常见错误

| Mistake 错误 | Symptom 现象 | Fix 解决 |
|---|---|---|
| `127.0.0.1` inside a container meaning "the other container" | `connection refused` | use the service name (`mysql`, `api`) 用服务名 |
| API listens on `127.0.0.1` in the container | port published, still "empty reply" / connection reset | `HTTP_ADDR=:8080` in the image 镜像里听所有网卡 |
| setting `API_ORIGIN` at `docker run` time | web returns 500 on `/api/*` | it's a build arg; rebuild 构建参数，要重建 |
| `depends_on` without `condition: service_healthy` | API exits "connection refused" on first start | add a healthcheck + condition 加健康检查 |
| expecting initdb to run on an old volume | tables missing | `make migrate`, or a new volume 已有数据卷不会再跑 |
| `docker compose down -v` on the default project | your dev data is gone | `-v` deletes volumes; use it only on throwaway projects (`-p name`) 只对临时项目用 |
| CI green but tests skipped | badge lies | fail on `--- SKIP` (our guard) 跳过即失败 |

---

## Exercises 练习

**1. Break CI on purpose 故意弄坏 CI.** Which job and step fails, and with what message, if you (a) add an extra blank line inside a Go function, (b) add a dependency to `web/package.json` without running `pnpm install`, (c) stop the MySQL service?

**1. 故意弄坏 CI。** 下面三种情况分别是哪个 job 的哪一步失败、报什么：(a) 在某个 Go 函数里多加一个空行；(b) 在 `web/package.json` 里加一个依赖但不跑 `pnpm install`；(c) 停掉 MySQL 服务。

<details><summary>Answer 答案</summary>

(a) `go` → `gofmt`: it prints the file name under "Run gofmt -w on:". (b) `web` → `pnpm install --frozen-lockfile`: the lockfile doesn't match `package.json`, so install refuses instead of updating it. (c) `go` → the schema step fails first (there is no MySQL to `docker exec` into); if it somehow got past that, every DB test would be skipped and the skip guard would fail `go test`.

(a) `go` job 的 `gofmt` 步骤，在「Run gofmt -w on:」下面列出文件名。(b) `web` job 的 `pnpm install --frozen-lockfile`：锁文件和 `package.json` 对不上，拒绝安装而不是去改它。(c) `go` job 的建库步骤先失败（没有 MySQL 容器可以 `docker exec`）；就算过了这一步，数据库测试也会全部跳过，跳过检查会让 `go test` 失败。
</details>

**2. Where does the request go? 请求走到哪？** With `make demo` running, trace `GET http://localhost:3000/api/balances` from the browser to MySQL: every hop, host and port.

**2. 请求走到哪？** `make demo` 跑着时，追踪浏览器发出的 `GET http://localhost:3000/api/balances` 一路到 MySQL：每一跳的主机和端口。

<details><summary>Answer 答案</summary>

Browser → host `127.0.0.1:3000` (published) → `web` container `:3000` (`node server.js`) → rewrite (baked at build) to `http://api:8080/v1/balances` → Docker DNS resolves `api` → `api` container `:8080` (listening on every interface) → handler → `tcp(mysql:3306)` → `mysql` container. The browser never talks to the API directly, so no CORS.

浏览器 → 宿主机 `127.0.0.1:3000`（映射端口）→ `web` 容器 `:3000`（`node server.js`）→ 构建时写定的代理改写成 `http://api:8080/v1/balances` → Docker DNS 解析 `api` → `api` 容器 `:8080`（听所有网卡）→ 处理函数 → `tcp(mysql:3306)` → `mysql` 容器。浏览器从不直接访问接口，所以没有 CORS 问题。
</details>

**3. Make the image smaller or safer 更小或更安全.** Change the API's runtime stage to `gcr.io/distroless/static-debian12:nonroot`. What else in the repo must change, and what do you gain and lose?

**3. 更小或更安全。** 把接口镜像的运行阶段换成 `gcr.io/distroless/static-debian12:nonroot`。仓库里还有什么必须跟着改？得到什么，失去什么？

<details><summary>Answer 答案</summary>

Distroless has no shell, no `adduser` and no `wget`: drop the `RUN adduser` line (the `:nonroot` tag already runs as uid 65532), and the `api` healthcheck in compose can no longer use `wget`, so either remove it (and make `web` depend on `service_started`) or add a tiny health subcommand to the Go binary. You gain a smaller image with nothing an attacker could use (no shell, no package manager); you lose `docker compose exec api sh` for debugging.

distroless 里没有 shell、没有 `adduser`、也没有 `wget`：删掉 `RUN adduser`（`:nonroot` 标签本身就用 uid 65532 运行）；compose 里 `api` 的健康检查不能再用 `wget`，要么去掉它（`web` 改成依赖 `service_started`），要么给 Go 程序加一个很小的健康检查子命令。得到的是更小、攻击者无工具可用（没有 shell、没有包管理器）的镜像；失去的是用 `docker compose exec api sh` 进去排查的能力。
</details>

---

## Cheat sheet 速查表

| I want to… 我想… | Do this 这样做 |
|---|---|
| run everything 跑整套 | `make demo` → http://localhost:3000/trade |
| stop it 停止 | `make demo-down` (data kept) |
| other ports 换端口 | `MYSQL_PORT=… API_PORT=… WEB_PORT=… make demo` |
| a throwaway stack 临时的一套 | `docker compose -p mytry -f deploy/docker-compose.yml --profile full up -d --build --wait`, then `… down -v` |
| logs 看日志 | `docker compose -f deploy/docker-compose.yml --profile full logs -f api` |
| recon in the container 容器里对账 | `docker compose -f deploy/docker-compose.yml --profile full exec api recon` |
| which services start 会启动哪些服务 | `docker compose -f deploy/docker-compose.yml [--profile full] config --services` |
| check the workflow 检查工作流 | `go run github.com/rhysd/actionlint/cmd/actionlint@latest` |
| what CI runs, locally 本地跑 CI 那套 | `make lint && make test && make e2e`, `cd web && pnpm lint && pnpm build` |
