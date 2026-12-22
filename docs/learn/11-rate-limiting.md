# 11 · Rate limiting with a token bucket · 用令牌桶限流

> **Prereqs 前置：** chapter 03 (goroutines, `sync.Mutex`, `context`), chapter 04 (Hertz middleware, `c.Next`), chapter 09 §6 (who the client is: TCP peer, `TRUSTED_PROXIES`). You know Node.js; think `express-rate-limit`.
> 先读第 03 章（goroutine、`sync.Mutex`、`context`）、第 04 章（Hertz 中间件、`c.Next`）、第 09 章 §6（客户端是谁：TCP 对端、`TRUSTED_PROXIES`）。你熟悉 Node.js，可以类比 `express-rate-limit`。
>
> Design 设计: TECH-SPEC §7.4. Code 代码: `internal/api/ratelimit.go`. Interview question 面试题: "How do you stop someone spamming orders?"

---

## 1. What a rate limit is for 限流是干什么的

**EN.** Every order costs a MySQL transaction with row locks, and every registration a user row and a hashed key. One script in a tight loop could take a large share of the database and slow everyone else down. A rate limit caps how many requests one *key* (a user, or a client address) may send per unit of time and answers the rest with **429 Too Many Requests** plus `Retry-After` (seconds to wait). It is not about correctness — the ledger is already safe under any load — it is about **fairness and cost**.

**中文。** 每张订单都要一个带行锁的 MySQL 事务，每次注册都要建用户行和哈希密钥。一个死循环的脚本就能占走数据库的一大块，拖慢所有人。限流规定一个**键**（一个用户，或一个客户端地址）每单位时间最多发多少请求，多出来的回 **429 Too Many Requests** 并带 `Retry-After`（要等几秒）。它不是为了正确性——账本在任何负载下都已经是安全的——而是为了**公平和成本**。

## 2. Fixed window, sliding window, token bucket 固定窗口、滑动窗口、令牌桶

**EN.**

| Algorithm 算法 | State per key 每个键存什么 | Behaviour 表现 | Weak spot 弱点 |
|---|---|---|---|
| Fixed window 固定窗口 | a counter + window start 计数器 + 窗口起点 | "20 per calendar second" 每个自然秒 20 个 | 20 at 0.99 s + 20 at 1.01 s = 40 in 20 ms 窗口边界能放过两倍 |
| Sliding-window log 滑动窗口日志 | every request's timestamp 每个请求的时间戳 | exact: ≤ 20 in any 1 s 精确 | memory grows with the limit 内存随限额增长 |
| Sliding-window counter 滑动窗口计数 | two counters 两个计数器 | weighted estimate of the last second 加权估算 | approximate 近似 |
| **Token bucket 令牌桶** | **tokens + last time 令牌数 + 上次时间** | burst, then a steady rate 先突发，再稳定速率 | the burst is allowed on purpose 突发是故意允许的 |

The bucket holds at most `burst` tokens and refills at `rate` per second; each request takes one. It is the usual choice for APIs because people and bots are bursty (one click can send cancel + place) but must not *sustain* more than `rate`.

**中文。** 见上表。桶里最多 `burst` 个令牌，每秒补 `rate` 个；每个请求拿一个。它是接口限流的常用选择，因为人和机器人的请求本来就一阵一阵（一次点击可能同时发撤单和下单），但不能**持续**超过 `rate`。

## 3. Lazy refill: no timer per key 惰性补充：不用给每个键开定时器

**EN.** We don't add tokens with a ticker. Each call computes what *would* have been added since the last call (illustrative):

```go
elapsed := now.Sub(b.last).Seconds()
b.tokens = math.Min(burst, b.tokens+elapsed*rate) // never above burst 不会超过 burst
b.last = now
if b.tokens >= 1 { b.tokens--; return true }      // take one 拿一个
wait := (1 - b.tokens) / rate                      // seconds until the next token 还要几秒有下一个
```

Two numbers per key, O(1) per request, and the same formula gives `Retry-After` (rounded **up** to whole seconds, at least 1: HTTP has no fractions, and "0" invites an immediate retry that fails again). Tokens are a `float64` because refill comes in fractions (20/s = 0.02 per ms). Floats are fine here — this is not money.

**中文。** 我们不用定时器往桶里加令牌，而是每次调用时算出从上次到现在**本该**补多少（示意代码见上）。每个键两个数，每个请求 O(1)，同一个公式还算出 `Retry-After`（**向上**取整到整秒，至少 1：HTTP 没有小数，"0" 会招来马上重试又失败）。令牌用 `float64`，因为补充按零点几个算（每秒 20 = 每毫秒 0.02）。这里用浮点没问题——这不是钱。

## 4. Allow vs Wait 立刻拒绝还是排队等

**EN.** `golang.org/x/time/rate` offers both: `Allow()` answers now; `Wait(ctx)` blocks until a token arrives. For a server facing abuse, **Allow** is right: Wait would keep each spammer's request — a goroutine and a socket — parked on *our* server, the very resource we're protecting. With Allow they get a cheap 429 and a `Retry-After` hint. (Wait suits the opposite case: *your* client calling someone else's API politely.) We wrote the bucket ourselves rather than import `x/time/rate`: no dependency, an injectable clock for exact tests, every line explainable. `x/time/rate` would have been equally correct.

**中文。** `golang.org/x/time/rate` 两种都有：`Allow()` 立刻回答；`Wait(ctx)` 阻塞到有令牌。对一个要防滥用的服务，**Allow** 才对：Wait 会让每个刷接口的请求——一个 goroutine 加一个连接——停在**我们**的服务器上，而这正是要保护的资源。用 Allow，他们拿到一个便宜的 429 和 `Retry-After` 提示。（Wait 适合相反的场景：**你的**客户端礼貌地调用别人的接口。）桶是自己写的，没有引入 `x/time/rate`：不加依赖，可以注入时钟做精确测试，每一行都讲得清。用 `x/time/rate` 也同样正确。

## 5. Where the limiter sits, and what it protects 限流器放在哪，保护什么

**EN.** Middleware order: request ID → access log → **auth** → **rate limit** → handler. Per-user limits need the user ID, so they come after auth; they come **before** the handler, so a limited order does no idempotency lookup, no hold and no insert. That matters: had a refused request stored its `Idempotency-Key`, a retry with the same key would replay a refusal instead of placing the order (compare BUSY, where the order *is* stored as `rejected` under the key). Here the retry with the same key simply works.

Key choice: **orders per user** (the API key is the identity; IPs are shared behind NAT or our proxy, and cheap to change); place and cancel **share** one bucket. **Register per client IP** (no user yet): TCP peer only, never `X-Forwarded-For`; IPv6 by its **/64** (one host usually owns 2^64 addresses); the trusted Next proxy is exempt, so browsers registering through it have no per-client limit — in production that belongs at the edge (CDN/WAF).

**中文。** 中间件顺序：request ID → 访问日志 → **鉴权** → **限流** → 处理函数。按用户限流要用户 ID，所以在鉴权之后；在处理函数**之前**，所以被限流的下单不查幂等键、不冻结、不插入。这很重要：被拒绝的请求如果存下了幂等键，用同一个键重试就只会重放一次拒绝（对比 BUSY：那时订单**确实**以 rejected 存在这个键下）。这里用同一个键重试就直接成功。

键的选择：**下单按用户**（API key 才是身份；IP 在 NAT 或代理后面是共用的，也容易换）；下单和撤单**共用**一个桶。**注册按客户端 IP**（还没有用户）：只看 TCP 对端，从不读 `X-Forwarded-For`；IPv6 按 **/64**（一台主机通常有 2^64 个地址）；受信任的 Next 代理豁免，所以经它注册的浏览器没有按客户端的限制——生产环境应在边缘（CDN/WAF）做。

## 6. Bounded memory without a loophole 内存有界又不留漏洞

**EN.** One bucket per key means an attacker who can invent keys (many IPs) can make many buckets. Memory must stay bounded, and each easy answer to "no room left" fails:

| Easy answer 简单做法 | What goes wrong 出什么问题 |
|---|---|
| refuse every new key (fail closed) 拒绝所有新键 | one flood locks out every new honest client: global DoS 一次洪水挡住所有新客户端 |
| evict any old bucket 随便挪走旧桶 | churn keys until your own **empty** bucket is evicted, come back full: bypass 换键让自己的空桶被挪走，回来拿满桶 |
| one shared overflow bucket 一个共享溢出桶 | the attacker drains it; every newcomer starves 攻击者把它耗尽，新来的都饿死 |

What we do: a **janitor** deletes buckets idle for 10 minutes (only ones that would be full anyway — deleting hands the key a full bucket); at most 100,000 buckets, kept in an **LRU list** (`container/list` + the map: move-to-front on use, look at the back to evict, both O(1)); one IPv4 /24 or IPv6 /48 may hold at most **256** of them; when the map is full the LRU bucket is evicted **only if it would be full by now**; otherwise the key uses one of **64 overflow buckets**, chosen by a keyed hash (`hash/maphash`, random seed per process) so nobody can aim at a lane. No key ever gets more than the configured rate from its own bucket. The honest remaining cost: an attacker spread over many networks can still make **new** clients wait; existing clients keep their buckets.

**中文。** 每个键一个桶，意味着能编造键（很多 IP）的攻击者能造出很多桶。内存必须有界，而「没空位了」的简单做法都会出问题（见上表）。我们的做法：**清理 goroutine** 删闲置 10 分钟的桶（只删本来就会补满的——删掉等于给这个键一个满桶）；最多 10 万个桶，挂在 **LRU 链表**上（`container/list` 加 map：用到就移到最前，挪走时看最后一个，都是 O(1)）；一个 IPv4 /24 或 IPv6 /48 最多占 **256** 个；map 满了只有最久没用的桶**此刻本来就会补满**才挪走；否则这个键用 **64 个溢出桶**之一，用带密钥的哈希（`hash/maphash`，每个进程随机 seed）选，没人能瞄准某一条。没有任何键能从自己的桶里拿到超过设定速率的令牌。坦白的代价：分布在很多网段的攻击者仍能让**新**客户端多等一会；已有的客户端保留自己的桶。

## 7. One process only 只在单进程里

**EN.** The buckets live in this process's memory. Run three API instances behind a load balancer and each counts separately: a user may get up to 3× the limit. The usual fix is a shared store — Redis, with one atomic Lua script per request doing the same refill-and-take — or moving the limit to the API gateway. For a single-process demo, memory is the honest, simplest choice.

**中文。** 桶在本进程内存里。负载均衡后面跑三个接口实例，每个各算各的：一个用户最多能拿到 3 倍限额。常见做法是共享存储——Redis，每个请求跑一个原子 Lua 脚本做同样的「补充再拿走」——或把限流移到 API 网关。对单进程的演示，放内存是最诚实、最简单的选择。

---

## How our code does it 我们的代码怎么做

| Concept 概念 | Where 位置 |
|---|---|
| Defaults 默认值 (20/s burst 40; 5/min burst 5) | `internal/api/ratelimit.go:43` |
| Lazy refill, capped at burst 惰性补充，最多到 burst | `internal/api/ratelimit.go:154` |
| Seconds until the next token 下一个令牌还要多久 | `internal/api/ratelimit.go:162` |
| No room: network cap, evict only refilled LRU, overflow lanes 没空位时 | `internal/api/ratelimit.go:182` `bucketFor`, `:213` `overflowFor`, `:229` `fullBy` |
| Janitor, idle ≥ max(10 min, refill time) 清理 | `internal/api/ratelimit.go:121`, `:245` `evictIdle`, `:260` `Run` |
| 429 + Retry-After (ceil, ≥ 1) | `internal/api/ratelimit.go:290` `writeRateLimited` |
| Per user, after auth 按用户，在鉴权之后 | `internal/api/ratelimit.go:303` `RateLimitUser`; routes 路由 `internal/api/server.go:93`, `:95` |
| Per client IP, IPv6 /64, networks /24 and /48, trusted proxy exempt 按 IP | `internal/api/ratelimit.go:321` `RateLimitIP`, `:340` `ipKey`, `:351` `ipNetwork`; route `internal/api/server.go:81` |
| Env vars, janitors started and stopped 环境变量、清理的启停 | `cmd/exchange/main.go:86`, `:91`, `:164`, `:190`; `:228` `rateFromEnv` |
| 429 in the spec, Retry-After required 规范里的 429 | `docs/openapi.yaml:592` `RateLimited` |
| Contract test checks the header 契约测试校验响应头 | `internal/api/contract_test.go` `checkRateLimited` |
| 41st order → 429, no rows, same key works later 第 41 张单 | `internal/api/ratelimit_test.go` `TestOrderRateLimit` |
| Friendly text; 429 never auto-retried 友好文字；429 不自动重试 | `web/components/errorText.ts:11`; `web/lib/api.ts:60` `retryTransient`; `web/lib/errors.test.ts` |

---

## Exercises 练习

**1. Do the arithmetic 算一算。** Orders allow 20/s with a burst of 40. A bot sends 100 orders as fast as it can at t = 0, then one every 10 ms. How many of the first 100 succeed? After that, roughly what share succeeds, and what `Retry-After` does a refused one get?

**1.** 下单限额每秒 20、突发 40。一个机器人在 t = 0 时尽快发 100 张单，之后每 10 毫秒一张。前 100 张有几张成功？之后大约多少比例成功？被拒绝的拿到什么 `Retry-After`？

<details><summary>Answer 答案</summary>

The first 100 arrive within a few milliseconds, so about 40 succeed (the burst; a millisecond refills only 0.02 tokens). After that it sends 100/s but tokens arrive at 20/s, so about 1 in 5 succeeds — the long-run rate converges to 20/s however fast it sends. A refused request is missing less than one token, which arrives within 50 ms, so `Retry-After` is `1` (rounded up to whole seconds, minimum 1).

前 100 张在几毫秒内到达，大约 40 张成功（突发额度；一毫秒只补 0.02 个令牌）。之后它每秒发 100 张，但令牌每秒只来 20 个，所以大约五张成功一张——不管发多快，长期速率都收敛到每秒 20。被拒绝的请求差不到一个令牌，50 毫秒内就补上，所以 `Retry-After` 是 `1`（向上取整到整秒，至少 1）。
</details>

**2. Move the limiter 挪一下限流器。** A teammate moves `limitOrders` into the handler, *after* `a.Ledger.PlaceOrder(...)` ("so we only count real orders"). What breaks, and what does a client see on retry? Then they move it *before* `RequireUser` instead, keyed by the raw `X-API-Key` header. What breaks now?

**2.** 同事把 `limitOrders` 挪进处理函数，放在 `a.Ledger.PlaceOrder(...)` **之后**（「只数真正的订单」）。坏了什么？客户端重试时看到什么？然后他改成放在 `RequireUser` **之前**，按原始的 `X-API-Key` 头分桶。这次又坏了什么？

<details><summary>Answer 答案</summary>

After `PlaceOrder`: the hold and the order row are already committed when the 429 is sent, so a "refused" request actually placed an order and held funds — and a retry with the same Idempotency-Key replays it with 200, so the 429 was a lie. The limit no longer protects the database either: the expensive transaction already ran. Before `RequireUser`, keyed by the header: an attacker sends random fake keys, each a brand-new key with a full bucket, so the limit never triggers for them and the map fills with junk (squeezing new honest users into the overflow lanes). Keying by the authenticated user ID after auth means only real accounts get buckets, and a made-up key gets 401 first.

放在 `PlaceOrder` 之后：发 429 时冻结和订单行已经提交了，「被拒绝」的请求其实下了单、冻了钱——用同一个幂等键重试还会拿到 200 的重放，那个 429 是假的。限流也不再保护数据库：贵的事务已经跑完。放在 `RequireUser` 之前、按请求头分桶：攻击者发随机假密钥，每个都是带满桶的新键，限流永远不触发，map 还被垃圾填满（把新来的正常用户挤进溢出通道）。在鉴权之后按已认证的用户 ID 分桶，只有真实账号才有桶，编造的密钥先拿到 401。
</details>

---

## Cheat sheet 速查表

| I want to… 我想… | Do this 这样做 |
|---|---|
| see 40 accepted, then 429 看到 40 次成功后 429 | register + faucet, then 45 × `curl -s -o /dev/null -w '%{http_code}\n' -H "X-API-Key: $K" -H "Idempotency-Key: k$i" -H 'Content-Type: application/json' -d '{"side":"buy","price":"1000.00","qty":"0.0100"}' http://127.0.0.1:8080/v1/orders` |
| see Retry-After 看 Retry-After | add `-D -` to that curl 在上面的 curl 加 `-D -` |
| change the limits 改限额 | `ORDER_RATE_PER_SEC=50 ORDER_BURST=100 REGISTER_RATE_PER_MIN=10 make run` |
| load-test without the limiter in the way 压测时不被限流挡住 | `ORDER_RATE_PER_SEC=100000 ORDER_BURST=100000 REGISTER_BURST=1000 HTTP_ADDR=:18090 ./bin/exchange` |
| run the limiter tests 跑限流测试 | `go test ./internal/api -run 'Limiter\|RateLimit\|IPKey\|IPNetwork' -count=1` |
