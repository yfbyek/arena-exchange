# 09 · Live data with SSE, and OpenAPI as the contract · 用 SSE 推实时数据，用 OpenAPI 当约定

> **Prereqs 前置：** chapter 03 (goroutines, channels, `select`, `context`), chapter 04 (Hertz handlers), chapter 05 (TanStack Query cache). You know Node.js and the browser.
> 先读第 03 章（goroutine、通道、`select`、`context`）、第 04 章（Hertz 处理函数）、第 05 章（TanStack Query 缓存）。你熟悉 Node.js 和浏览器。
>
> Versions 版本: Go 1.26, Hertz v0.10, kin-openapi v0.154.0, openapi-typescript 7.13.0, Next.js 16.5.3. Design 设计: TECH-SPEC §7.2 (stream 推送) and §7.3 (OpenAPI).

---

# Part A — Server-Sent Events 第一部分：SSE

## 1. Polling vs SSE vs WebSocket 轮询、SSE、WebSocket 怎么选

**EN.** Three ways to keep a page fresh:

| | Polling 轮询 | SSE | WebSocket |
|---|---|---|---|
| Direction 方向 | client asks again and again 客户端反复问 | server → client only 只有服务器到客户端 | both ways 双向 |
| Protocol 协议 | plain HTTP | plain HTTP, one long response 一个很长的响应 | HTTP upgrade, then its own frames 升级后用自己的帧 |
| Browser API | `fetch` + `setInterval` | `EventSource` (reconnects by itself 自动重连) | `WebSocket` (you write reconnects 重连自己写) |
| Cost with N viewers N 人观看的成本 | N requests per interval 每个周期 N 个请求 | N open connections, data only on change 只在变化时发 | same as SSE 同 SSE |
| Through proxies 过代理 | always 都行 | yes, if they don't buffer 只要不缓冲 | needs upgrade support 需要支持升级 |

Our data flows one way (book and trades → browser; orders still go through normal `POST`s), so SSE gives us push without a new protocol. Node analogy: SSE is a response you keep calling `res.write()` on and never `res.end()`.

**中文。** 让页面保持新鲜有三种办法（见上表）。我们的数据是单向的（订单簿和成交 → 浏览器；下单仍然走普通 POST），所以 SSE 不用引入新协议就能推送。Node 类比：SSE 就是一个不停 `res.write()`、永远不 `res.end()` 的响应。

## 2. The wire format 线上格式

**EN.** `Content-Type: text/event-stream`, then text blocks separated by a blank line. `event:` names the event, `data:` carries the payload (one line for us, because `json.Marshal` never emits a newline), `retry:` tells the browser how many milliseconds to wait before reconnecting, and a line starting with `:` is a comment the browser ignores (our heartbeat, so idle proxies don't close the connection).

**中文。** 先是 `Content-Type: text/event-stream`，然后是用空行分隔的文本块。`event:` 是事件名，`data:` 是内容（我们只有一行，因为 `json.Marshal` 不会输出换行），`retry:` 告诉浏览器断线后等多少毫秒重连，以 `:` 开头的行是浏览器会忽略的注释（我们的心跳，免得空闲的代理把连接关掉）。

```
retry: 1000

event: book
data: {"bids":[],"asks":[["49000.00","0.1000"]]}

event: trades
data: {"trades":[{"id":"125703142162432","price":"49000.00","qty":"0.1000","time":"2026-12-22T04:47:23.697816Z"}]}

: ping
```

## 3. `EventSource` in the browser 浏览器里的 EventSource

**EN.** `new EventSource(url)` opens the request; `onopen` fires when the headers arrive; `addEventListener("book", e => …)` receives events named `book` (`e.data` is the string after `data:`); `onerror` fires when the connection drops — and then the browser **reconnects by itself** after `retry` ms. It gives up only if the server answers with a non-200 status or the wrong content type (our 503 BUSY), or you call `close()`. That is why the page keeps a slower poll as a fallback.

**中文。** `new EventSource(url)` 发起请求；收到响应头时触发 `onopen`；`addEventListener("book", e => …)` 接收名为 `book` 的事件（`e.data` 是 `data:` 后面的字符串）；连接断开时触发 `onerror`——然后浏览器会在 `retry` 毫秒后**自己重连**。只有服务器回了非 200 或错误的内容类型（比如我们的 503 BUSY），或者你调用了 `close()`，它才放弃。所以页面仍然保留较慢的轮询作为后备。

## 4. Fan-out with one goroutine and channels 一个 goroutine 加通道做分发

**EN.** In Node you would keep one `EventEmitter` and call `emitter.on("book", send)` per client. In Go we keep a map of clients, each with a **buffered channel**. One hub goroutine does the work for everybody: every 200 ms it asks the engine for one snapshot and MySQL for new trades; if something changed it encodes the frame **once** and offers the same bytes to every client's channel. Each client's handler goroutine reads its own channel and writes to its own socket. 1,000 viewers cost 5 snapshots a second, not 5,000.

**中文。** Node 里会用一个 `EventEmitter`，每个客户端 `emitter.on("book", send)`。Go 里我们维护一个客户端 map，每个客户端有一条**带缓冲的通道**。一个 hub goroutine 替所有人干活：每 200 毫秒向引擎要一次快照、向 MySQL 查新成交；有变化就把帧**只编码一次**，把同一份字节交给每个客户端的通道。每个客户端的处理函数 goroutine 读自己的通道，写自己的连接。1,000 人观看每秒也只要 5 次快照，而不是 5,000 次。

```go
// The core of broadcast: never wait. 广播的核心：绝不等待。
select {
case s.frames <- frame: // there was room 有空位
default:                // buffer full: this client is too slow 缓冲满了：这个客户端太慢
	h.drop(s)
}
```

## 5. Slow consumers 慢消费者

**EN.** What if a phone on a bad network can't keep up? Three options: (1) **block** the hub until it reads — one slow client freezes everyone; (2) **skip** frames for it — its trade list silently has holes; (3) **disconnect** it — it reconnects and receives the full current state. We choose (3). Two details make it safe: a dropped client's slot keeps counting against the limits until its handler really returns, and every socket write has a 10 s deadline, so a client that never reads cannot pin a goroutine forever.

**中文。** 网络差的手机跟不上怎么办？三个选择：(1) **阻塞** hub 等它读——一个慢客户端冻住所有人；(2) 给它**跳帧**——它的成交列表悄悄缺一段；(3) **断开**它——它会重连并拿到完整的当前状态。我们选 (3)。两个细节让它安全：被断开的客户端在它的处理函数真正返回之前仍然计入限制；每次写连接都有 10 秒截止时间，从不读取的客户端占不住 goroutine。

## 6. A public stream needs limits 公开的推送需要限制

**EN.** Anyone can open the stream (it is public market data, like `GET /book`), and each stream holds a goroutine and a socket for a long time. So: 1,000 streams in total, 5 per IP, a 30 min lifetime (EventSource reconnects), and Hertz's `SenseClientDisconnection` cancels the handler's `ctx` the moment the client hangs up.

"Per IP" means the **TCP peer** — the one address nobody can fake. We never read `X-Forwarded-For`. Reading it from the right is only safe if the proxy in front *appends* the real address, and we checked that our Next.js rewrite doesn't: a request sent with `X-Forwarded-For: 6.6.6.6` reached the API with exactly `6.6.6.6`. Behind Next every user has Next's address, so proxies listed in `TRUSTED_PROXIES` skip the per-IP cap (the global cap still applies), and real per-user limits belong at the edge (reverse proxy / CDN). If the peer can't be parsed, it lands in one shared, capped `unknown` bucket: a limit should **fail closed**, never fall open.

**中文。** 任何人都能打开推送（它是公开行情，和 `GET /book` 一样），每条推送都会长时间占着一个 goroutine 和一个连接。所以：总共 1,000 条、每 IP 5 条、最长 30 分钟（EventSource 会重连），并且 Hertz 的 `SenseClientDisconnection` 在客户端挂断的那一刻取消处理函数的 `ctx`。

「每 IP」指 **TCP 对端**——唯一伪造不了的地址。我们从不读 `X-Forwarded-For`。从右往左读它只有在前面的代理会*追加*真实地址时才安全，而我们核实过 Next.js 的 rewrite 不会：带 `X-Forwarded-For: 6.6.6.6` 的请求到接口时还是原原本本的 `6.6.6.6`。在 Next 后面所有用户的地址都是 Next 的地址，所以 `TRUSTED_PROXIES` 里的代理跳过每 IP 限制（总数限制照样生效），真正按用户的限制应放在边缘（反向代理 / CDN）。对端解析不了时归入一个共享、受限的 `unknown` 桶：限制应该**出错时收紧**，绝不能出错时放开。

---

# Part B — OpenAPI as the contract 第二部分：OpenAPI 当约定

## 7. Single source of truth 唯一来源

**EN.** The API's shape lives in exactly one file, `docs/openapi.yaml`. Everything else is derived from it or checked against it: the interactive docs page (`/docs`) renders it, the Go contract test validates real responses against it, and the TypeScript types are generated from it. If three places each described the API, you would never know which one is right; with one source, a change is made once and every mismatch becomes a red test or a compile error.

**中文。** 接口的形状只写在一个文件里：`docs/openapi.yaml`。其他东西要么从它推导，要么拿它核对：交互式文档页（`/docs`）渲染它，Go 契约测试拿它校验真实响应，TypeScript 类型由它生成。三处如果各写各的，你永远不知道哪个是对的；只有一个来源时，改一次就行，任何不一致都会变成红色的测试或编译错误。

## 8. Contract testing 契约测试

**EN.** A unit test checks "my handler returns what I expect". A contract test checks "my handler returns what I **promised** in the spec". kin-openapi's `openapi3filter.ValidateResponse` takes a status, headers and body and answers: is this status listed for this operation? does the Content-Type match? does the body fit the schema? With `additionalProperties: false` an extra field fails; with `required` a missing one fails; with `Error.code` narrowed per response (an `allOf` in the spec), a 409 carrying `UNAUTHORIZED` fails. We also compare the server's route table with the spec in both directions, so an endpoint can't be added without documenting it. In Node the same idea is Jest + `jest-openapi`, or Pact for consumer-driven contracts.

**中文。** 单元测试检查「处理函数返回了我预期的东西」，契约测试检查「处理函数返回了我在规范里**承诺**的东西」。kin-openapi 的 `openapi3filter.ValidateResponse` 拿到状态码、响应头和响应体后回答：这个状态码在这个操作里写了吗？Content-Type 对吗？响应体符合结构吗？有 `additionalProperties: false` 时多一个字段就失败；有 `required` 时少一个就失败；`Error.code` 按响应收窄后（规范里的 `allOf`），409 里出现 `UNAUTHORIZED` 就失败。我们还把服务器的路由表和规范双向对比，不写文档就加不了接口。Node 里同样的思路是 Jest + `jest-openapi`，或者消费者驱动的 Pact。

## 9. Generating types 生成类型

**EN.** `openapi-typescript` turns the YAML into a `.ts` file of types only (`components["schemas"]["Order"]` …). We commit the generated file, `web/lib/types.ts` just re-exports names from it, and CI re-runs the generator and fails on `git diff`. So "I renamed a field in the spec" immediately becomes a TypeScript error at every line that used the old name. `--array-length` turns `minItems: 2, maxItems: 2` into the tuple `[string, string]` that a book level needs.

**中文。** `openapi-typescript` 把 YAML 变成一个只有类型的 `.ts` 文件（`components["schemas"]["Order"]` 等）。生成的文件提交进仓库，`web/lib/types.ts` 只是把里面的名字再导出，CI 重新生成并在 `git diff` 有变化时失败。于是「我在规范里改了一个字段名」会立刻在每一行用到旧名字的地方变成 TypeScript 错误。`--array-length` 把 `minItems: 2, maxItems: 2` 变成订单簿每一档需要的元组 `[string, string]`。

---

## How our code does it 我们的代码怎么做

| Concept 概念 | Where 位置 |
|---|---|
| One frame, encoded once 只编码一次 | `internal/api/hub.go:111` `sseFrame` |
| Subscribe: state + channel under one lock 同一把锁里拿状态和通道 | `internal/api/hub.go:125`; global cap 总数 `:131`, fail closed 收紧 `:137`, per-IP cap 每 IP `:140` |
| Slot given back only when the handler leaves 处理函数离开才归还名额 | `internal/api/hub.go:159` `Unsubscribe` |
| Non-blocking broadcast, drop slow clients 不阻塞广播，断开慢客户端 | `internal/api/hub.go:191`, the `default:` at `:195` |
| Poll loop; closes every client on shutdown 轮询循环；关闭时关掉所有客户端 | `internal/api/hub.go:205` `Run` |
| Send only on change 只在变化时发 | `internal/api/hub.go:266` `bytes.Equal` |
| New trades since last tick, oldest first 上次以来的新成交，最早的在前 | `internal/api/hub.go:279`, `internal/ledger/market.go:39` `TradesAfter` |
| Writing SSE with Hertz 用 Hertz 写 SSE | `internal/api/stream.go:64-65` `NewChunkedBodyWriter` + `HijackWriter` |
| Write deadline, disconnect, lifetime 写截止、断开、寿命 | `internal/api/stream.go:73`, `:111`, `:113` |
| Who the client is: TCP peer only 客户端是谁：只看 TCP 对端 | `internal/api/stream.go:41`, `:124` `remoteIP`; `internal/api/proxies.go:82` `classify` |
| Shutdown hook stops the hub 关闭钩子停 hub | `cmd/exchange/main.go:140` |
| EventSource → TanStack cache | `web/lib/stream.ts:81`, `:87-92` |
| Connection state shared by components 组件共享的连接状态 | `web/lib/stream.ts:42` `useSyncExternalStore` |
| Merge trades by id 按 id 合并成交 | `web/lib/stream.ts:55` `mergeTrades` |
| Slow polling while streaming 推送时慢轮询 | `web/lib/queries.ts:22` |
| Spec validates itself (examples too) 规范自检（包括示例） | `internal/api/contract_test.go:60` `doc.Validate` |
| Undocumented status = failure 没写的状态码算失败 | `internal/api/contract_test.go:83` `IncludeResponseStatus` |
| Routes ↔ spec, both ways 路由和规范双向核对 | `internal/api/contract_test.go:125` and `:207` |
| Codes narrowed per response 按响应收窄错误码 | `docs/openapi.yaml:493` (`allOf`) |
| Type generation 类型生成 | `web/package.json:10` `gen:api` |

---

## Exercises 练习

**1. Why `id > lastID`, oldest first? 为什么用 `id > lastID` 且最早的在前？** `TradesAfter` reads at most 100 trades per tick. What would go wrong if it read the newest 100 instead (`ORDER BY id DESC LIMIT 100`) and 250 trades settled within one tick?

**1.** `TradesAfter` 每个周期最多读 100 条。如果改成读最新的 100 条（`ORDER BY id DESC LIMIT 100`），一个周期里结算了 250 条，会出什么问题？

<details><summary>Answer 答案</summary>

The hub would send the newest 100 and set `lastID` to the newest one, so the 150 older trades would never be sent: a silent gap. Reading oldest first, the first tick sends trades 1–100 and sets `lastID` to the 100th, and the next tick continues from there; nothing is skipped, only delayed by a tick or two. (It relies on trade IDs growing in commit order, which holds because one settler commits in engine order.)

hub 会发出最新的 100 条并把 `lastID` 设成最新的那条，较早的 150 条就永远不会发出：悄悄缺了一段。按最早在前读，第一个周期发第 1–100 条并把 `lastID` 设成第 100 条，下一个周期从那里接着读；一条都不会漏，只是晚一两个周期。（前提是成交号按提交顺序递增；只有一个结算者按引擎顺序提交，所以成立。）
</details>

**2. The 6th tab 第 6 个标签页。** Locally (`make run` + `pnpm dev`, `TRUSTED_PROXIES` empty) you open 6 tabs of `/trade`. What does the 6th tab do, and why? A teammate suggests "just read `X-Forwarded-For` from Next, it's on loopback anyway". Why is that wrong, and what are the safe options?

**2.** 本地（`make run` + `pnpm dev`，`TRUSTED_PROXIES` 为空）打开 6 个 `/trade` 标签页。第 6 个会怎样？为什么？同事建议「直接读 Next 发来的 `X-Forwarded-For`，反正是回环地址」。为什么不对？安全的做法有哪些？

<details><summary>Answer 答案</summary>

Every tab reaches the API through the Next dev server, so the API sees 6 streams from 127.0.0.1. The 6th gets 503 BUSY, its EventSource gives up, `useStreamConnected()` stays false and the tab polls every second: it still works, just less live. Reading `X-Forwarded-For` from Next is wrong because Next passes through whatever the browser wrote and appends nothing (`curl -H 'X-Forwarded-For: 6.6.6.6'` through Next arrives as `6.6.6.6`), so any client could pick a new "IP" per request and bypass the cap. Safe options: set `TRUSTED_PROXIES=127.0.0.1,::1` on a machine where nothing else forwards outside traffic (Next is then exempt from the per-IP cap, global cap only), or, in production, put a proxy that sets the header from the real socket address (e.g. nginx `$remote_addr`) or a CDN rate limit at the edge.

每个标签页都经 Next 开发服务器访问接口，所以接口看到的是来自 127.0.0.1 的 6 条推送。第 6 条拿到 503 BUSY，它的 EventSource 放弃，`useStreamConnected()` 一直是 false，这个标签页每秒轮询：仍然能用，只是没那么实时。读 Next 发来的 `X-Forwarded-For` 不对，因为 Next 原样转发浏览器写的值、自己什么都不加（经 Next 发 `curl -H 'X-Forwarded-For: 6.6.6.6'`，到接口还是 `6.6.6.6`），任何客户端每次请求都能换一个「IP」绕过限制。安全的做法：在没有别的程序转发外部流量的机器上设 `TRUSTED_PROXIES=127.0.0.1,::1`（Next 就不受每 IP 限制，只受总数限制）；生产环境在边缘放一个按真实连接地址设置这个头的代理（比如 nginx 的 `$remote_addr`）或用 CDN 限流。
</details>

**3. Break the contract on purpose 故意违反约定。** In `internal/api/handlers.go`, change the JSON tag `time` on `marketTradeJSON` to `created_at` and run `go test ./internal/api -run Contract`. What fails, and what else would you have to change to make the rename "legal"? Then undo it.

**3.** 把 `internal/api/handlers.go` 里 `marketTradeJSON` 的 JSON 标签 `time` 改成 `created_at`，跑 `go test ./internal/api -run Contract`。什么会失败？要让这次改名「合法」还得改哪些地方？最后改回来。

<details><summary>Answer 答案</summary>

`ValidateResponse` fails for `GET /v1/markets/BTC-USDT/trades`: `property "created_at" is unsupported` (`additionalProperties: false`) and `property "time" is missing` (`required`). To make it legal: change `MarketTrade` in `docs/openapi.yaml` first, then `cd web && pnpm gen:api`, then fix every TypeScript line that now errors because it reads `trade.time`; if you forget `gen:api`, CI's `git diff` step catches it. Spec first, server and client follow: that chain is the point of a single source of truth.

`GET /v1/markets/BTC-USDT/trades` 的 `ValidateResponse` 会失败：`property "created_at" is unsupported`（`additionalProperties: false`）和 `property "time" is missing`（`required`）。要让改名合法：先改 `docs/openapi.yaml` 里的 `MarketTrade`，再 `cd web && pnpm gen:api`，然后修好每一行因为读 `trade.time` 而报错的 TypeScript；忘了跑 `gen:api` 的话 CI 的 `git diff` 步骤会抓到。先改规范、服务端和前端跟着改，这条链就是「唯一来源」的意义。
</details>

---

## Cheat sheet 速查表

| I want to… 我想… | Do this 这样做 |
|---|---|
| watch the stream 看推送 | `curl -N http://127.0.0.1:8080/v1/markets/BTC-USDT/stream` |
| through the Next proxy 经 Next 代理 | `curl -N http://localhost:3000/api/markets/BTC-USDT/stream` |
| read the docs 看文档 | open http://127.0.0.1:8080/docs |
| run the contract test 跑契约测试 | `go test ./internal/api -run Contract -count=1` |
| regenerate TS types 重新生成类型 | `cd web && pnpm gen:api` |
| exempt a proxy from the per-IP cap 豁免一个代理 | `TRUSTED_PROXIES=10.0.0.5,10.1.0.0/16 make run` |
