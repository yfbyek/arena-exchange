# 00 · Tools you need 你需要的工具

git & gh · Docker & docker-compose · make · Go modules & toolchain

> **Who this is for 写给谁：** you already know JavaScript/TypeScript and Node.js well. Each tool below is introduced by its closest Node.js-world equivalent first, then by what is different. Files named here (`deploy/docker-compose.yml`, `Makefile`, `migrations/001_init.sql`, `.gitignore`) are **created in lane 0**; the snippets show their intended content per [TECH-SPEC](../TECH-SPEC.md) §4 and §11.
>
> 你已经熟悉 JavaScript/TypeScript 和 Node.js。下面每个工具都先拿 Node.js 世界里最接近的东西来类比，再讲不同点。文中提到的文件（`deploy/docker-compose.yml`、`Makefile`、`migrations/001_init.sql`、`.gitignore`）**在 lane 0 创建**；这里的代码片段是按 [TECH-SPEC](../TECH-SPEC.md) 第 4 节和第 11 节写的预期内容。

## Versions on this machine 本机版本

| Tool | Version | Check with 检查命令 |
|---|---|---|
| Go | 1.26 (go1.26.5 darwin/arm64) | `go version` |
| Node.js | 24 | `node -v` |
| pnpm | 11 | `pnpm -v` |
| Docker (+ Compose v5) | 29 | `docker version`, `docker compose version` |
| make | GNU Make 3.81 (the old one macOS ships) | `make --version` |
| k6 | v2.3.0 | `k6 version` |
| gh | 2.97 | `gh --version` |

Port **3306** on this Mac is already taken by a MySQL server installed directly on the host (`mysqld`, not Docker). That is why our compose file publishes the container's MySQL on host port **3307**. Every DSN in this project therefore says `127.0.0.1:3307`.

本机的 **3306** 端口已经被一个直接装在宿主机上的 MySQL（`mysqld`，不是 Docker 里的）占用了。所以我们的 compose 文件把容器里的 MySQL 映射到宿主机的 **3307** 端口。这个项目里所有数据库连接串都写 `127.0.0.1:3307`。

---

## 1. git & gh 版本控制和 GitHub 命令行

### 1.1 What a commit is 提交是什么

A commit is a **snapshot of the whole project** at one moment, plus a message, an author, and a pointer to its parent commit. It is not a diff, although git shows it as one. The closest Node analogy is a published package version: immutable, identified by a hash instead of `1.2.3`, and you can always go back to it. A branch is just a movable label pointing at one commit.

一个提交（commit）是项目在某一时刻的**完整快照**，再加上说明、作者，以及指向上一个提交的指针。它不是差异（diff），只是 git 展示时显示成差异。最接近的 Node 类比是发布出去的包版本：不可修改，用哈希值而不是 `1.2.3` 来标识，随时能回到那个版本。分支（branch）只是一个指向某个提交、可以移动的标签。

### 1.2 The 10 commands this project uses 本项目用到的 10 个命令

```bash
git init                       # turn the current folder into a repo (creates .git/)
git status                     # what changed, what is staged
git add Makefile pkg/money     # stage specific paths for the next commit
git commit -m "lane 0: money type and Makefile"   # save the staged snapshot
git log --oneline -10          # last 10 commits, one line each
git diff                       # unstaged changes; `git diff --staged` = what will be committed
git branch -M main             # rename the current branch to main
git remote add origin git@github.com:<you>/arena-exchange.git   # name the GitHub URL "origin"
git push -u origin main        # upload commits; -u remembers origin/main for later pushes
gh repo create arena-exchange --public --source=. --remote=origin --push   # create on GitHub + push
```

The workflow is "edit → `git status` → `git diff` → `git add` → `git commit`". Read `git diff --staged` before every commit: it is exactly what goes into history. In this project, lanes commit locally; **nothing is pushed until you have reviewed every diff**, and then `gh repo create … --push` creates the public repo and pushes in one step (it replaces the `remote add` + `push` pair).

日常流程是「改代码 → `git status` → `git diff` → `git add` → `git commit`」。每次提交前读一遍 `git diff --staged`：它就是将要写进历史的内容。在这个项目里，各条线只在本地提交；**你审完所有改动之前什么都不推**，审完后用 `gh repo create … --push` 一步完成建公开仓库和推送（它代替了 `remote add` 加 `push` 两步）。

### 1.3 `.gitignore`, and why `.env` never goes in 为什么 `.env` 永远不提交

`.gitignore` lists paths git should pretend do not exist. You already know `node_modules/` belongs there; the Go side adds build output and local secrets.

`.gitignore` 列出 git 应当当作不存在的路径。你已经知道 `node_modules/` 要放进去；Go 这边再加上编译产物和本地密钥。

```gitignore
# .gitignore (created in lane 0)
.env                    # real secrets: DB password, ADMIN_KEY
bin/                    # go build output
*.reference.go.txt      # reference solutions for the two functions you write yourself
web/node_modules/
web/.next/
loadtest/*.json         # raw k6 exports
.DS_Store
```

`.env` holds real values (`DB_DSN`, `TEST_DB_DSN`, `HTTP_ADDR`, `ADMIN_KEY`). We commit `.env.example` with the same keys and fake values, so a stranger knows what to set. The rule is strict because **git never forgets**: if a secret is committed once, deleting it in the next commit leaves it in history, and the repo will be public. If that happens, rotate the secret; don't just delete the file.

`.env` 里是真实值（`DB_DSN`、`TEST_DB_DSN`、`HTTP_ADDR`、`ADMIN_KEY`）。我们提交的是 `.env.example`，键相同、值是假的，让别人知道要配什么。这条规矩很严，因为 **git 不会忘记**：密钥只要提交过一次，下一个提交里删掉它，历史里仍然有，而这个仓库是公开的。万一发生了，要换掉这个密钥，而不是只删文件。

---

## 2. Docker & docker-compose 容器

### 2.1 Image, container, volume, port mapping 镜像、容器、数据卷、端口映射

| Docker | Node.js analogy 类比 | In this project 本项目 |
|---|---|---|
| **Image** 镜像 | a built, read-only app bundle (like a published package tarball) | `mysql:8.0`, already cached on this Mac |
| **Container** 容器 | a running process started from that bundle | the MySQL server we start with `make up` |
| **Volume** 数据卷 | a folder outside the process that survives restarts (like a DB file on disk) | `mysql-data`, where MySQL keeps its tables |
| **Port mapping** 端口映射 | a proxy from `localhost:X` to the port the process listens on | host `3307` → container `3306` |

An image is a frozen filesystem plus a start command; a container is one running instance of it, with its own writable layer that is thrown away when the container is removed. That is why databases need a **volume**: without one, `docker compose down` would delete every table. On macOS, Docker Desktop runs containers inside a small Linux VM, so a published port goes Mac → VM → container, and disk I/O is slower than on a Linux server (remember this for chapter 06).

镜像是一个冻结的文件系统加一条启动命令；容器是它的一个运行实例，有自己可写的一层，容器被删除时这一层也跟着丢掉。所以数据库需要**数据卷**：没有它，`docker compose down` 会把所有表都删掉。在 macOS 上，Docker Desktop 把容器跑在一个小 Linux 虚拟机里，所以映射的端口路径是 Mac → 虚拟机 → 容器，磁盘读写也比 Linux 服务器慢（第 06 章会用到这一点）。

### 2.2 Reading the compose file line by line 逐行读 compose 文件

docker-compose is to containers what a `package.json` + `concurrently` setup is to scripts: one YAML file that declares which containers to run and how, started with one command.

docker-compose 之于容器，就像 `package.json` 加 `concurrently` 之于脚本：用一个 YAML 文件声明要跑哪些容器、怎么跑，一条命令全部启动。

```yaml
# deploy/docker-compose.yml (created in lane 0)
name: arena-exchange                 # project name; prefixes the volume name
services:
  mysql:                             # service name, used by `docker compose exec mysql`
    image: mysql:8.0                 # cached locally, so no download
    environment:
      MYSQL_ROOT_PASSWORD: root      # dev-only password; never use in production
      MYSQL_DATABASE: arena          # created on FIRST start only (arena_test is made by make migrate)
    ports:
      - "3307:3306"                  # HOST:CONTAINER. 3306 on the Mac is taken by a host mysqld
    volumes:
      - mysql-data:/var/lib/mysql    # named volume: tables survive `down` and restarts
    healthcheck:                     # lets `up --wait` block until MySQL accepts TCP connections
      test: ["CMD", "mysqladmin", "ping", "-h", "127.0.0.1", "-uroot", "-proot"]
      interval: 2s
      retries: 30
volumes:
  mysql-data:                        # declares the named volume used above
```

Read `ports` as **HOST:CONTAINER**: inside the container MySQL still listens on its normal port 3306; Docker forwards the Mac's 3307 to it. The two `MYSQL_*` variables are read by the image's startup script **only when the data directory is empty**, i.e. the very first start. If you later change `MYSQL_ROOT_PASSWORD`, nothing happens until the volume is deleted. The healthcheck matters because "container started" is not "database ready": MySQL needs several seconds to initialise, and `make migrate` run too early fails with "Can't connect".

`ports` 要读成 **宿主机:容器**：容器里的 MySQL 仍然监听它正常的 3306 端口，Docker 把 Mac 的 3307 转发过去。两个 `MYSQL_*` 变量只在**数据目录为空**时（也就是第一次启动）被镜像的启动脚本读取。之后再改 `MYSQL_ROOT_PASSWORD`，在删掉数据卷之前不会有任何效果。健康检查很重要，因为「容器启动了」不等于「数据库就绪了」：MySQL 初始化要好几秒，太早跑 `make migrate` 会报「连不上」。

**Gotcha 坑：** with the `mysql` command-line client, `-h localhost` does **not** mean TCP; it means the local Unix socket, which belongs to the host mysqld on 3306, so `-P 3307` is silently ignored and you land in the wrong server. Always write `-h 127.0.0.1 -P 3307` from the Mac. Go's DSN `tcp(127.0.0.1:3307)` is always TCP.

**坑：** 用 `mysql` 命令行客户端时，`-h localhost` **不是** TCP，而是本机 Unix socket，那个 socket 属于 3306 上的宿主机 mysqld，于是 `-P 3307` 被悄悄忽略，你连进了错误的数据库。从 Mac 上连一律写 `-h 127.0.0.1 -P 3307`。Go 的连接串 `tcp(127.0.0.1:3307)` 永远走 TCP。

### 2.3 Commands 命令

```bash
C="docker compose -f deploy/docker-compose.yml"   # shorthand used below; make up wraps this
$C up -d --wait          # start in the background (-d) and wait for the healthcheck
$C ps                    # list containers, state and health, port mapping
$C logs -f mysql         # follow MySQL's log (Ctrl-C stops following, not MySQL)
$C exec -it mysql mysql -uroot -proot arena   # open a mysql shell INSIDE the container
$C down                  # stop and remove containers; the volume (your data) is kept
$C down -v               # stop, remove containers AND volumes: every table and row is deleted
```

`exec -it` runs a second process inside the already-running container (`-i` keeps stdin open, `-t` gives you a terminal); it is like opening a REPL inside a running Node process. `down` is safe: containers are disposable, the volume stays. `down -v` is the dangerous one: it deletes `mysql-data`, so all balances, orders and the seed journal are gone, and the next `up` re-initialises an empty server. Use it on purpose when you want a clean slate (then run `make migrate` again); never type it by habit.

`exec -it` 在已经运行的容器里再启动一个进程（`-i` 保持标准输入打开，`-t` 分配终端），就像在一个正在跑的 Node 进程里打开 REPL。`down` 是安全的：容器本来就是用完即弃的，数据卷保留。`down -v` 才危险：它删除 `mysql-data`，所有余额、订单和初始化的发行 journal 都没了，下次 `up` 会重新初始化一个空库。想要干净重来时才故意用它（之后重新 `make migrate`），不要顺手敲。

---

## 3. make 构建命令

### 3.1 What a Makefile is 什么是 Makefile

A `Makefile` is this project's `"scripts"` section of `package.json`: `make test` is our `npm run test`. make is older and more general (it was built to rebuild files only when their inputs change), but we use it only as a named-command runner, because Go has no `package.json` to hold scripts.

`Makefile` 就是这个项目里 `package.json` 的 `"scripts"` 部分：`make test` 相当于 `npm run test`。make 更古老、更通用（它本来是为「输入变了才重新生成文件」设计的），但我们只把它当作带名字的命令集合来用，因为 Go 没有 `package.json` 来放脚本。

### 3.2 Syntax and gotchas 语法和坑

```makefile
# Makefile (created in lane 0) — targets from TECH-SPEC §11
-include .env                       # load DB_DSN, ADMIN_KEY ... if .env exists
export                              # pass those variables to every command below

COMPOSE = docker compose -f deploy/docker-compose.yml
MYSQL   = $(COMPOSE) exec -T mysql mysql -uroot -proot

.PHONY: up down migrate run web test lint recon loadtest

up:                                 # target name, then a colon
	$(COMPOSE) up -d --wait

down:
	$(COMPOSE) down

migrate:                            # create arena_test, then apply the schema to both DBs
	$(MYSQL) -e "CREATE DATABASE IF NOT EXISTS arena_test"
	$(MYSQL) arena      < migrations/001_init.sql
	$(MYSQL) arena_test < migrations/001_init.sql

run:
	go run ./cmd/exchange

web:
	cd web && pnpm dev               # one line: each recipe line runs in its own shell

test:
	go test ./... -race -count=1

lint:                               # fail if any file is not gofmt-formatted, then vet
	test -z "$$(gofmt -l .)"
	go vet ./...

recon:                              # exact command chosen in lane 0
	go run ./cmd/recon

loadtest:
	k6 run loadtest/orders.js
```

Four rules catch every beginner. (1) **Recipe lines must start with a real TAB**, not spaces; otherwise make 3.81 says `*** missing separator. Stop.` Set your editor to keep tabs in `Makefile`. (2) **`.PHONY`** tells make that `test` is a command name, not a file; without it, a folder or file called `test` would make `make test` print "is up to date" and do nothing. (3) **Each line runs in a separate shell**, so `cd web` on one line does not affect the next line; that is why `web` uses `cd web && pnpm dev`. (4) **`$` belongs to make**: `$(COMPOSE)` is a make variable, and to pass a literal `$` to the shell you write `$$`, as in `$$(gofmt -l .)`.

四条规则能挡住所有新手坑。(1) **命令行必须以真正的 TAB 开头**，不能是空格，否则 make 3.81 会报 `*** missing separator. Stop.`；把编辑器设成在 `Makefile` 里保留 tab。(2) **`.PHONY`** 告诉 make `test` 是命令名而不是文件；没有它，如果有个叫 `test` 的文件或目录，`make test` 会说「已是最新」然后什么都不做。(3) **每一行在单独的 shell 里执行**，所以上一行的 `cd web` 影响不到下一行；这就是 `web` 写成 `cd web && pnpm dev` 的原因。(4) **`$` 归 make 所有**：`$(COMPOSE)` 是 make 变量，要把字面的 `$` 传给 shell 就写 `$$`，比如 `$$(gofmt -l .)`。

### 3.3 The targets, one by one 逐个讲目标

| Target | What it does 做什么 | npm equivalent 类比 |
|---|---|---|
| `make up` | start MySQL in Docker, wait until healthy 启动 MySQL 并等它就绪 | `docker compose up` in a `predev` script |
| `make migrate` | create tables + seed in `arena` and `arena_test` 两个库都建表和种子数据 | `prisma migrate deploy` |
| `make run` | compile and run the API on `:8080` 编译并启动接口 | `npm run dev` (via `tsx`) |
| `make web` | Next.js dev server on `:3000` 前端开发服务器 | `pnpm dev` |
| `make test` | all Go tests, race detector on, no cache 所有测试、开竞态检测、不用缓存 | `npm test` |
| `make lint` | formatting check + `go vet` 格式检查和静态检查 | `prettier --check && eslint` |
| `make recon` | print the reconciliation result 打印对账结果 | a custom `npm run` script |
| `make loadtest` | run k6 against the running API 对运行中的接口压测 | `npm run bench` |

`make migrate` pipes the SQL file into the `mysql` client inside the container (`exec -T` turns off the terminal so `<` redirection works). TECH-SPEC writes it as `docker exec -i mysql …`; `$(COMPOSE) exec -T mysql` is the same thing addressed by **service** name, so it works whatever the container is called. It is not a real migration tool: it first drops and recreates `arena` and `arena_test`, so it can be re-run any time, but **every run wipes all data**. The README lists golang-migrate as a next step.

`make migrate` 把 SQL 文件通过管道喂给容器里的 `mysql` 客户端（`exec -T` 关掉终端，`<` 重定向才能用）。TECH-SPEC 写的是 `docker exec -i mysql …`；`$(COMPOSE) exec -T mysql` 是同一件事，只是按**服务名**找容器，所以容器叫什么名字都能用。它不是真正的迁移工具：它会先删掉再重建 `arena` 和 `arena_test`，所以随时可以重跑，但**每跑一次都会清空所有数据**。README 把 golang-migrate 列为下一步。

---

## 4. Go modules & toolchain Go 模块和工具链

### 4.1 go.mod and go.sum vs package.json and the lockfile 和 package.json、锁文件的对比

```go
// go.mod (created in lane 0) — one module at the repo root
module github.com/<you>/arena-exchange   // the import prefix for every package in the repo

go 1.26                                   // minimum Go version for this module

require (
	github.com/cloudwego/hertz v0.x.y      // HTTP framework (exact versions written by `go get`)
	github.com/go-sql-driver/mysql v1.x.y  // MySQL driver for database/sql
)
```

`go.mod` is `package.json` minus scripts: the module name plus the **minimum** version of each dependency. `go.sum` is like `pnpm-lock.yaml` with a twist: it stores **checksums** of every module version, so a tampered download is rejected. Go does not need a separate lock of resolved versions because it uses Minimal Version Selection: it picks the lowest version that satisfies every `require`, which is deterministic from `go.mod` alone. Commit both files. The `module` line matters every day: our own packages are imported as `github.com/<you>/arena-exchange/pkg/money`, not by relative path.

`go.mod` 就是去掉 scripts 的 `package.json`：模块名，加上每个依赖的**最低**版本。`go.sum` 像 `pnpm-lock.yaml`，但有点不同：它存的是每个模块版本的**校验和**，下载内容被篡改就会被拒绝。Go 不需要另外锁定解析出的版本，因为它用「最小版本选择」：选满足所有 `require` 的最低版本，仅凭 `go.mod` 结果就是确定的。两个文件都要提交。`module` 那一行每天都会用到：我们自己的包要写成 `github.com/<you>/arena-exchange/pkg/money` 来导入，而不是相对路径。

### 4.2 No node_modules 没有 node_modules

Go has no per-project `node_modules`. Downloaded modules go to one shared, read-only **module cache** at `~/go/pkg/mod` (check with `go env GOMODCACHE`), and every project on the machine reuses it, like pnpm's global store but without the symlinks. Hertz and the MySQL driver are already in that cache here. The output of `go build` is **one static binary** with all dependencies compiled in; production needs no `go` and no cache, just the file.

Go 没有每个项目一份的 `node_modules`。下载的模块放在一个共用的只读**模块缓存** `~/go/pkg/mod`（用 `go env GOMODCACHE` 查看），本机所有项目都复用它，像 pnpm 的全局仓库，但没有软链接。Hertz 和 MySQL 驱动已经在本机缓存里了。`go build` 的产物是**一个静态二进制文件**，所有依赖都编译进去；生产环境不需要 `go`，也不需要缓存，只要这一个文件。

### 4.3 The commands 命令

```bash
go run ./cmd/exchange            # compile to a temp dir and run (≈ tsx src/index.ts)
go build -o bin/exchange ./cmd/exchange   # produce the binary (≈ tsc + bundle, but one file)
go test ./...                    # every package; ./... means "this dir and all below"
go test ./pkg/money -run TestParse -v   # one package, tests matching a regex, verbose
go vet ./...                     # static checks for likely bugs (≈ eslint's correctness rules)
go fmt ./...                     # rewrite files in the one official style (≈ prettier --write)
go get github.com/cloudwego/hertz@latest   # add or upgrade a dependency (≈ pnpm add)
go mod tidy                      # add missing / remove unused requires, fix go.sum
```

`go mod tidy` is the one to run whenever imports change: it reads your actual `import` lines and makes `go.mod` and `go.sum` match. There is no style debate in Go: `gofmt` output is the style, which is why `make lint` fails on any unformatted file.

`go mod tidy` 是每次 import 变了都要跑的命令：它读取代码里真正的 `import` 语句，让 `go.mod` 和 `go.sum` 与之一致。Go 里没有代码风格之争：`gofmt` 的输出就是唯一风格，所以 `make lint` 遇到没格式化的文件就失败。

### 4.4 The `-race` flag 竞态检测

Node runs your JavaScript on one thread, so two callbacks never touch the same variable at the same instant. Go runs goroutines on many CPU cores **truly in parallel**, so two goroutines can read and write the same memory at once: a **data race**, which corrupts state silently. `go test -race` compiles in a detector that watches every memory access and fails the test with both stack traces when it sees a race. It makes code roughly 2–10× slower and uses more memory, so it is for tests (`make test` always uses it), never for the binary you load-test. `-count=1` disables Go's test-result cache, so tests that hit MySQL really run each time.

Node 在一个线程上跑你的 JavaScript，两个回调不会在同一瞬间碰同一个变量。Go 把 goroutine 放在多个 CPU 核上**真正并行**地跑，两个 goroutine 可能同时读写同一块内存，这就是**数据竞争**，会悄悄破坏状态。`go test -race` 会编译进一个检测器，监视每次内存访问，一旦发现竞争就让测试失败并打印双方的调用栈。它让代码大约慢 2 到 10 倍、占用更多内存，所以只用于测试（`make test` 一直带着它），绝不用在压测的二进制上。`-count=1` 关闭 Go 的测试结果缓存，访问 MySQL 的测试每次都真正执行。

### 4.5 npm → go cheat sheet 对照表

| npm / pnpm | Go | Note 说明 |
|---|---|---|
| `npm init` | `go mod init github.com/<you>/arena-exchange` | creates `go.mod` |
| `package.json` | `go.mod` | no scripts; those live in the `Makefile` |
| `package-lock.json` / `pnpm-lock.yaml` | `go.sum` | checksums |
| `node_modules/` | `~/go/pkg/mod` | shared cache, outside the repo |
| `pnpm add x` | `go get x@version` | |
| `pnpm install` | `go mod download` (or just build) | builds download what's missing |
| `pnpm prune` | `go mod tidy` | also adds missing deps |
| `tsx src/index.ts` | `go run ./cmd/exchange` | |
| `tsc` + bundler | `go build` | one static binary |
| `npm test` / jest | `go test ./...` | tests are `*_test.go` next to the code |
| `prettier --write` | `go fmt ./...` / `gofmt -w .` | one official style |
| `eslint` | `go vet ./...` | |

---

## Exercises 练习

**1. Prove the port mapping 验证端口映射.** After `make up`, connect from the Mac to the Docker MySQL, and prove you are not in the host mysqld.

**1. 验证端口映射。** `make up` 之后，从 Mac 连上 Docker 里的 MySQL，并证明你连的不是宿主机的 mysqld。

<details><summary>Answer 答案</summary>

```bash
mysql -h 127.0.0.1 -P 3307 -uroot -proot -e "SELECT @@hostname, @@version"
```
`@@hostname` prints the container ID (12 hex chars) and `@@version` starts with `8.0`. With `-h localhost` you would reach the host mysqld through its socket and see your Mac's hostname. No `mysql` client on the Mac? Use `docker compose -f deploy/docker-compose.yml exec mysql mysql -uroot -proot -e "SELECT @@hostname"` instead.

`@@hostname` 打印的是容器 ID（12 位十六进制），`@@version` 以 `8.0` 开头。用 `-h localhost` 会通过 socket 连到宿主机 mysqld，看到的是你 Mac 的主机名。Mac 上没装 `mysql` 客户端的话，改用上面的 `docker compose … exec` 命令。
</details>

**2. Break and fix the Makefile 弄坏再修好 Makefile.** Replace the TAB before `go test` with four spaces and run `make test`. Then put it back, create an empty file named `test` (`touch test`), remove `test` from `.PHONY`, and run `make test` again. What happens each time?

**2. 弄坏再修好 Makefile。** 把 `go test` 前面的 TAB 换成四个空格，跑 `make test`。改回来后，建一个叫 `test` 的空文件（`touch test`），把 `test` 从 `.PHONY` 里去掉，再跑一次 `make test`。两次分别发生什么？

<details><summary>Answer 答案</summary>

First run: `Makefile:NN: *** missing separator.  Stop.` (spaces are not a recipe). Second run: `make: 'test' is up to date.` and no tests run, because make sees a file named `test` with no prerequisites and decides there is nothing to rebuild. Restore `.PHONY` and `rm test`.

第一次：`Makefile:NN: *** missing separator.  Stop.`（空格不算命令行）。第二次：`make: 'test' is up to date.`，测试一个都没跑，因为 make 看到一个叫 `test` 的文件、没有依赖，就认为不需要重新生成。改回 `.PHONY` 并 `rm test`。
</details>

**3. Will it leak? 会泄密吗？** You run `git add .` with `.env` present. How do you check, before committing, that `.env` is not staged, and what would you do if it had already been pushed?

**3. 会泄密吗？** 你在有 `.env` 的情况下跑了 `git add .`。提交前怎么检查 `.env` 没被暂存？如果它已经被推上去了该怎么办？

<details><summary>Answer 答案</summary>

`git status` (`.env` must not appear) and `git check-ignore -v .env` (prints the `.gitignore` line that ignores it). If it was staged: `git restore --staged .env`. If it was already pushed to a public repo: treat every value in it as leaked: change `ADMIN_KEY` and the DB password, then remove the file from history. Deleting it in a new commit is not enough.

用 `git status`（不能出现 `.env`）和 `git check-ignore -v .env`（会打印忽略它的那一行 `.gitignore` 规则）。如果已经暂存了：`git restore --staged .env`。如果已经推到公开仓库：把里面每个值都当作已泄露，换掉 `ADMIN_KEY` 和数据库密码，再从历史里清除这个文件。只在新提交里删掉是不够的。
</details>

---

## Cheat sheet 速查表

| I want to… 我想… | Command 命令 |
|---|---|
| start / stop MySQL 启停数据库 | `make up` / `make down` |
| wipe all data 清空所有数据 (careful 小心) | `make migrate` (drops + recreates both DBs); `down -v` also deletes the volume |
| see if MySQL is healthy 看数据库是否就绪 | `docker compose -f deploy/docker-compose.yml ps` |
| read MySQL logs 看数据库日志 | `docker compose -f deploy/docker-compose.yml logs -f mysql` |
| SQL shell 进 SQL 命令行 | `docker compose -f deploy/docker-compose.yml exec -it mysql mysql -uroot -proot arena` |
| connect from the Mac 从 Mac 连接 | `mysql -h 127.0.0.1 -P 3307 -uroot -proot arena` (never `localhost`) |
| run API / web 启动接口 / 前端 | `make run` (:8080) / `make web` (:3000) |
| test, lint 测试、检查 | `make test` / `make lint` |
| one Go test 单个测试 | `go test ./pkg/money -run TestParse -v -count=1` |
| after changing imports 改了 import 之后 | `go mod tidy` |
| what will I commit? 要提交什么 | `git status` then `git diff --staged` |
| commit 提交 | `git add <paths> && git commit -m "…"` |
| history 历史 | `git log --oneline -10` |
| publish (after review) 审完后发布 | `gh repo create arena-exchange --public --source=. --remote=origin --push` |
