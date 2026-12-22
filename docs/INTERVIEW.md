# Interview prep — Arena Exchange
# 面试准备 — Arena Exchange

A one-sitting prep sheet: read it top to bottom before an interview. Every number here comes from
[bench-k6.txt](bench-k6.txt), [bench-engine.txt](bench-engine.txt), the [README](../README.md) or the
[TECH-SPEC](TECH-SPEC.md); section numbers (§) point into the TECH-SPEC.
一次读完的面试准备稿。所有数字都来自压测原始输出、README 或技术方案；§ 指技术方案的章节。

**Ground rule: be exact about authorship.** The code was written with an AI coding assistant, under my
direction and review (the README says so). Talk about the *decisions*: what I asked for, what I rejected, what
I measured, and what I'd change. Section 8 has the exact words.
**底线：如实说明代码是谁写的。** 代码是 AI 编程助手在我的指挥和审查下写的（README 写明了）。讲**决策**：我要求了什么、否决了什么、
测了什么、会怎么改。第 8 节有原话。

---

## 1. The pitch 项目介绍

### 30 seconds 30 秒版

> "Arena Exchange is a small play-money crypto exchange: one market, BTC-USDT, limit orders. I built it in
> two days with an AI coding assistant, to show a money system that stays correct under concurrency. Every
> balance change is one MySQL transaction in a double-entry ledger, a single goroutine does the matching, and a
> reconciliation job proves the books balance after every load test. Load testing showed settlement was the
> bottleneck; batching it took it from about 10 to about 250 trades a second."

> 「Arena Exchange 是一个用模拟资金的小型加密货币交易所：一个交易对、只有限价单。我用两天、借助 AI 编程助手做的，目的是展示一个在并发下
> 依然正确的资金系统。每次余额变动都是复式账本里的一个 MySQL 事务，撮合由一个 goroutine 完成，每次压测后对账都证明账是平的。压测显示
> 结算是瓶颈，改成批量后从每秒约 10 笔提升到约 250 笔。」

### 2 minutes 2 分钟版

> "The goal was a system I could explain line by line, so it's one Go process with clear packages: a Hertz
> HTTP API, a ledger package that is the only code allowed to touch a balance, a matching engine, and a
> settler. MySQL 8 is the only store, and there's a Next.js trading page on top.
>
> When you place an order, the API first holds your funds in one MySQL transaction — a conditional UPDATE, so
> two requests can't both spend the same money — and writes the order and an outbox row in the same
> transaction. Then it hands the order to the engine over a channel. The engine is one goroutine that owns the
> order book, so there are no locks in matching. Trades come out on one ordered channel to a settler, which
> writes them to the ledger. Retries are safe because every operation has a namespaced idempotency key behind
> a UNIQUE index.
>
> The interesting part was load testing. With k6 at 200 virtual users, 76% of orders got 503 BUSY. The settler
> was committing one transaction per trade and only managed about 10 trades a second under load. The fix was
> to drain whatever events are queued, up to 256, and settle them in one transaction, plus client-side query
> interpolation, which halves the round trips. Result: about 250 trades a second and BUSY
> down to 12%. It wasn't free — the p95 of accepted orders went from about 210 to about 760 milliseconds,
> because rows stay locked until the batch commits — and that trade-off is written down with the numbers.
>
> Around that: the book and trades stream to the browser over Server-Sent Events, the OpenAPI spec is checked
> by a contract test, CI runs race tests against a real MySQL plus Playwright browser tests, and `make demo`
> starts everything in Docker."

> 「目标是一个能逐行讲清楚的系统，所以它是一个 Go 进程、包边界清楚：Hertz 接口、唯一能改余额的账本包、撮合引擎和结算。只用 MySQL 8 存储，
> 上面是 Next.js 交易页面。
> 下单时，接口先在一个 MySQL 事务里冻结资金——条件更新，两个请求不可能花同一笔钱——同一个事务里写订单和 outbox。然后通过通道交给引擎。
> 引擎是一个独占订单簿的 goroutine，所以撮合不用锁。成交经一条有序通道交给结算写进账本。每个操作都有带命名空间的幂等键和唯一索引，所以重试是安全的。
> 有意思的是压测：200 个虚拟用户下 76% 的订单得到 503 BUSY。结算每笔成交一个事务，负载下每秒只有约 10 笔。修复是把已排队的事件（最多 256 个）
> 一次取出、一个事务结算，再加上客户端插值让往返减半。结果约每秒 250 笔，BUSY 降到 12%。代价是被接受订单的 p95 从约 210 毫秒升到约 760 毫秒，
> 因为行锁要到批次提交才释放——这个取舍我连同数字一起写下来了。
> 另外：订单簿和成交用 SSE 推到浏览器，OpenAPI 有契约测试，CI 对真实 MySQL 跑竞态测试和 Playwright 浏览器测试，`make demo` 一条命令用 Docker 起全套。」

---

## 2. One order, click to settled trade, in 6 steps 一张订单从点击到结算的 6 步

Use the README diagram; point at ①–④ as you talk. 对着 README 的架构图讲，边讲边指 ①–④。

1. **Browser → API.** The page calls `/api/orders`; Next.js rewrites it to the Go API's `/v1/orders`
   (no CORS). It sends `X-API-Key` and a fresh `Idempotency-Key` (`crypto.randomUUID()`) per click
   (`web/lib/api.ts`).
   浏览器调 `/api/orders`，Next 转发到 Go 的 `/v1/orders`；每次点击带一个新的幂等键。
2. **API middleware and validation.** request-id → access log (keys redacted, no bodies on `/auth/*`) →
   auth (only the SHA-256 of a key is stored) → rate limit (token bucket per API key, §5 below) → handler.
   The handler parses decimal strings into `int64` and checks tick, lot and bounds (`internal/api/handlers.go`).
   中间件依次是请求 ID、脱敏日志、鉴权、限流，然后处理函数把字符串解析成整数并校验档位、手数、范围。
3. **Hold the funds — ① in the diagram.** `ledger.PlaceOrder` runs one transaction: insert the journal with
   key `order:<user>:<key>` (a 1062 means "already done" → return the original order), conditional
   `UPDATE balances … WHERE available >= ?` (0 rows → `INSUFFICIENT_FUNDS`), entries summing to zero, the
   order row, an outbox row, COMMIT (§3.4). The handler uses a context detached from the client, so a hang-up
   can't interrupt it mid-COMMIT.
   一个事务里：写带幂等键的 journal、条件更新冻结、写分录、订单和 outbox、提交。用和客户端断开解耦的 ctx。
4. **Hand-off to the engine — ②.** A non-blocking send of `PlaceCmd` on the command channel. If the channel is
   full, the engine never saw the order, so the API releases the hold at once (order `rejected`) and answers
   503 `BUSY` (§8). Otherwise it answers 201 — it does not wait for matching.
   非阻塞地把命令发给引擎；通道满就立刻解冻并返回 503，否则返回 201，不等撮合。
5. **Match — ③.** The engine goroutine matches by price, then order ID (IDs are time-ordered, so a restart
   rebuilds the same queue). Each fill is a `TradeEvent` at the maker's price; a leftover rests via
   `Book.rest`. Trades and cancels go out on **one** channel, so they reach the settler in the order they
   happened (§5.3, §6.2).
   引擎按价格、再按订单号撮合，按 maker 价成交；成交和撤单走同一条通道，顺序不会乱。
6. **Settle — ④.** The settler drains up to 256 queued events and applies them in one transaction
   (`SettleBatch`): lock all balance rows in ascending account id, then order rows in ascending id, then apply
   each event with its own `trade:<id>` journal. Cancels are answered only after COMMIT. The SSE hub sees the
   new trade row within 200 ms and pushes it to every browser; recon can then prove the books balance (§6.4,
   §7.2, §3.7).
   结算一次取最多 256 个事件、一个事务提交，按全局顺序加锁，每个事件有自己的幂等键；提交后才回复撤单；SSE 在 200 ms 内推送新成交。

---

## 3. Trade-offs I made 我做的取舍

For each: what I chose, why, and what I'd do at scale. 每条：选了什么、为什么、规模大了怎么做。

**1. Single-writer engine instead of locks.** One goroutine owns the book; commands come in on a channel.
No mutex, no data race, deterministic replays, easy tests (same idea as LMAX). Measured ~2.0M orders/s through
the channels, ~2.8M/s calling the matcher directly (bench-engine.txt), so the engine is not the bottleneck.
*At scale:* one engine per market (shard by symbol); a hot single market scales up, not out.
单写者引擎：一个 goroutine 独占订单簿，不用锁、结果确定。经通道每秒约 200 万单，不是瓶颈。规模大了按交易对分片。

**2. MySQL only — no Kafka, no Redis.** One source of truth, ACID for every money move, and recovery reads
open orders back from MySQL. The outbox row is already written in every money transaction, so adding Kafka
later is a relay, with no change to money code (§3 Why). *At scale:* outbox relay to Kafka for downstream
consumers; Redis only for caches and shared rate limits, never for balances.
只用 MySQL：一个可信来源、每次资金变动都有事务。outbox 已经在写，以后加 Kafka 只是加中继。

**3. Batch settlement: throughput over tail latency.** Group commit took settlement from ~10 to ~250
trades/s under load and BUSY from 76% to 12%, but accepted-order p95 rose from 212 to 758 ms, because a
batch holds its row locks until COMMIT. MaxBatch 256 was measured (64 gave 52% BUSY), not guessed. No timer:
a lone event goes straight through, so quiet periods pay no extra latency (§6.4). *At scale:* multi-row
INSERTs inside a batch, then settle per account shard with several settlers.
批量结算：用尾延迟换吞吐。256 是实测出来的；不用定时器，空闲时不加延迟。下一步是批内多行 INSERT、按账户分片并行结算。

**4. SSE instead of WebSocket.** Market data flows one way. SSE is plain HTTP, passes the Next proxy
unchanged, and `EventSource` reconnects by itself. One hub polls once per 200 ms for everybody and encodes
each change once; slow clients are dropped, never waited for (§7.2). *At scale:* the same fan-out behind a
pub/sub, or WebSocket when the client also needs to send (e.g. order entry over the socket).
SSE 而不是 WebSocket：数据单向，SSE 是普通 HTTP、自动重连。一个 hub 服务所有人。

**5. No WAL; recover from MySQL.** On restart the book is rebuilt from open orders in MySQL. A trade matched
but not yet settled at a crash "never happened": no money moved, but a user may have seen it (§9). Batching
makes that window up to 256 trades. *At scale:* a write-ahead log of engine input, replayed on start.
不写 WAL，从 MySQL 恢复：崩溃时已撮合未结算的成交等于没发生，钱是对的但用户可能看到过。以后加引擎输入的 WAL。

**6. In-memory rate limiter, single instance.** A token bucket per API key on `POST`/`DELETE /v1/orders`
(20/s, burst 40) and per TCP-peer IP on `POST /v1/auth/register` (5/min, burst 5), kept in a map with idle
eviction. Simple and fast, but each instance would have its own counts. *At scale:* a shared store (Redis)
or limits at the edge (reverse proxy / CDN).
内存限流、单实例：简单快速，但多实例时各算各的。规模大了放 Redis 或放到边缘。

---

## 4. The hardest bugs and risks, and how they were caught 最难的 bug 和风险，以及怎么发现的

1. **Deadlocks from lock order.** Settlement touches up to 5 balance rows and 2 order rows, cancels touch an
   account and an order. If two transactions lock the same rows in different orders, InnoDB kills one (1213).
   Fix: one global order — accounts ascending, then orders ascending — in `SettleTrade`, `ReleaseHold` and
   `lockBatch` (`internal/ledger/batch.go`); `retryOnDeadlock` (`internal/ledger/tx.go`) retries once for
   the rare `PlaceOrder` case (commit `9d681a5`). Guarded by `TestReconCleanAfterBurst` (8 goroutines placing and settling) and
   `TestSettleBatchWithConcurrentOrders`.
   加锁顺序导致死锁：统一先账户后订单、都按 id 升序；下单偶发死锁重试一次。由并发测试证明。
2. **ReleaseHold must release at the limit price.** A buy holds `limit × qty`; a fill at a better price uses
   `limit × lots` of the hold and refunds the difference. So a cancel must release `limit × remaining lots`,
   not the trade price. `ReleaseHold` cross-checks that amount against the order's `held_remaining` and refuses
   if they differ rather than move the wrong money (`internal/ledger/release.go`,
   `TestReleaseAfterPartialFillAtBetterPrice`).
   解冻必须按限价算，而不是成交价；并和订单剩余冻结额交叉核对，不一致就拒绝。
3. **Telling duplicate keys apart (MySQL 1062).** A 1062 on the journal key means "replay, return the original";
   on `uq_client` it is `CLIENT_ORDER_ID_TAKEN`; on `PRIMARY` it's a real bug. `duplicateKeyName` reads the
   index name from the **end** of the error message, because the value part is user input
   (`internal/ledger/tx.go`, commit `1f0fd3e`). A replayed `trade:<id>` with different contents is
   `ErrTradeMismatch`, not a silent success.
   区分 1062 撞的是哪个唯一索引；从消息末尾读索引名，因为前面的值是用户输入。
4. **`[]byte` into a JSON column fails under `InterpolateParams` (error 3144).** Turning on client-side
   interpolation made `[]byte` arguments go out as `_binary'…'`, which MySQL refuses for a JSON column. The
   outbox payload is now sent as a string, and the test DB uses the same driver mode so tests catch such
   differences (commit `4afb3ed`).
   开启客户端插值后 `[]byte` 变成二进制字符串，JSON 列拒收；改成传字符串，测试库用同样的驱动设置。
5. **`X-Forwarded-For` forged through Next.** The first version read XFF when the TCP peer was a trusted
   proxy (commit `0dde99c`). A header dump
   showed Next 16.5.3 passes the browser's own `X-Forwarded-For` through unchanged and appends nothing, so the
   right-most hop is browser-controlled. Fix: never read XFF; limit by TCP peer; `TRUSTED_PROXIES` only exempts
   a proxy from the per-IP cap; an unparsable peer goes into one capped `unknown` bucket (fails closed)
   (`internal/api/proxies.go`, §7.2, commit `0704cd7`).
   第一版在对端是受信任代理时读 XFF，抓包证明 Next 原样转发浏览器的值。改为只按 TCP 对端算，失败时收紧。
6. **Client disconnect mid-COMMIT.** `SenseClientDisconnection` cancels the request context when a client
   hangs up. If that happens during COMMIT, the driver can report an error for a transaction that **did**
   commit: funds held, order never sent to the engine. Fix: the hold + submit run on
   `context.WithoutCancel(ctx)` with a 5 s timeout; a retry with the same Idempotency-Key replays the result
   (`internal/api/handlers.go`).
   客户端断开会取消 ctx，若恰在 COMMIT 时可能"报错但其实已提交"；冻结和提交改用不随客户端取消的 ctx。
7. **CI: "skipped" looked like "green".** Tests skip themselves when MySQL is unreachable — friendly on a
   laptop, but in CI it would pass without testing anything. The CI job fails if any test printed
   `--- SKIP` (`.github/workflows/ci.yml`).
   测试在没有 MySQL 时会跳过，CI 里这会变成假绿；CI 发现任何跳过就失败。

---

## 5. Top 20 questions 最可能被问的 20 个问题

1. **How do you prevent double-spend?** One conditional `UPDATE … SET available = available - ? WHERE
   available >= ?`: the check and the debit happen in one row-locked statement, no read-then-write gap. 100
   concurrent holds of 1 on a balance of 50 → exactly 50 succeed (`TestConcurrentHolds`).
   条件更新，检查和扣款在一条加行锁的语句里。
2. **A client retries a POST — do they buy twice?** No. The journal's `idempotency_key` is UNIQUE and
   namespaced (`order:<user>:<key>`); a repeat returns the original order with 200, even with a different body.
   不会：带命名空间的唯一幂等键，重复返回原订单。
3. **Why integers, not floats or decimals?** Floats can't represent 0.1. Amounts are `int64` in the smallest
   unit; price is a multiple of the tick and qty of the lot, so `quote = ticks × lots` is exact and can't
   overflow (naive `price × qty` would). JSON carries decimal strings (§2).
   浮点不精确；档数乘手数精确且不溢出；JSON 用字符串。
4. **Where does money come from in double-entry?** A `genesis` system account, the only one allowed below
   zero; its negative balance equals all money in the system (§3.1).
   创世账户，唯一可为负的账户。
5. **Why no locks in the matching engine?** One goroutine owns the book (single writer); everyone else sends
   commands on a channel and waits on a reply channel.
   单写者 goroutine。
6. **What if it crashes mid-trade?** MySQL is the source of truth. The order is still open with its hold and
   rematches after restart; that unsettled trade "never happened". Money stays correct; a WAL would close the
   visibility gap (§9).
   数据库是唯一可信来源；钱不会错；WAL 是下一步。
7. **How do you know the books balance?** Recon runs five checks in one read-only snapshot: entries = balances
   per account and bucket; Σ entries = 0 per asset; held = what open orders hold; every entry's account exists
   with the same asset; every journal balances on its own (§3.7).
   五项对账在同一个快照里跑。
8. **How do you avoid deadlocks?** Everyone locks in one global order: accounts ascending, then orders
   ascending; a batch locks its whole set up front; a rare 1213 is retried once.
   全局加锁顺序；批次预先加锁；偶发死锁重试一次。
9. **How did you find the bottleneck?** The trades table grew slowly while the event channel stayed full, so
   the single settler was it. Timing single statements showed round trips (two per statement with server-side
   prepare) mattered more than fsync, and an "interpolation only" control run (≈13 trades/s) proved the
   per-transaction lock wait was the main cost, which only batching removes (§6.4).
   成交表增长慢、事件通道一直满 → 结算；单条计时和对照实验定位到按事务的锁等待。
10. **Does batching break ordering or idempotency?** No: one goroutine applies the drained slice in channel
    order, and every event keeps its own journal key, so a duplicate or a replayed batch is a no-op.
    不会：顺序执行，每个事件保留自己的键。
11. **One bad trade in a batch of 256?** The batch rolls back, nobody is answered, and the same events are
    re-applied one per transaction: good ones commit, the bad one retries with backoff and alerts
    (`SETTLER_STUCK`), later ones wait. Nothing skipped. Simpler than SAVEPOINTs, and only paid when
    something is already wrong.
    整批回滚后逐个重做；坏事件照旧重试报警，不跳过。
12. **Why not flush batches on a timer?** A timer adds latency when traffic is low and buys nothing when high:
    under load the channel is already full, so a non-blocking drain gets full batches for free.
    定时器低流量时白加延迟；高流量时通道本来就满。
13. **Why SSE?** One-way data, plain HTTP through the proxy, built-in reconnect. 1,000 viewers still cost five
    snapshots a second in total. Limits: 1,000 streams, 5 per TCP peer, 10 s write deadline, 30 min lifetime.
    单向、普通 HTTP、自动重连；一千人看也只是每秒 5 次快照。
14. **How do you know the docs match the code?** The contract test validates every response against
    `openapi.yaml` and checks routes ↔ spec both ways; the web's TypeScript types are generated from the same
    file and CI fails if they're stale (§7.3).
    契约测试校验真实响应；前端类型由同一份规范生成。
15. **How does rate limiting work, and why there?** A token bucket per API key on `POST`/`DELETE /v1/orders`
    (default 20/s, burst 40) and per TCP-peer IP on register (5/min, burst 5). Over the limit → 429
    `RATE_LIMITED` with `Retry-After`. It runs **before** any DB work or idempotency handling, so a flood
    costs no transactions and a rejected request leaves no idempotency record — retrying after `Retry-After`
    is safe.
    令牌桶；超限返回 429 和 Retry-After；在任何数据库操作和幂等处理之前拒绝。
16. **Why per key for orders but per IP for register?** Orders are authenticated, so the key is the real
    identity and one user behind a NAT doesn't starve another. Register has no identity yet, so the TCP peer
    is the only thing a client can't fake; `X-Forwarded-For` is never trusted (Next passes it through);
    trusted proxies are exempt.
    下单有身份按 key；注册没身份只能按 TCP 对端；从不信任 XFF。
17. **Would the limiter work with three API instances?** Not as one limit: each keeps its own in-memory
    map, so the effective limit becomes 3×. Use a shared store (Redis, an atomic script) or limit at the
    edge. Idle buckets are evicted so the map can't grow forever.
    不行，各算各的；需要 Redis 之类的共享存储或在边缘限流。
18. **What does CI check?** gofmt, vet, `go test -race` against a real MySQL 8.0 service (any skipped test
    fails the job), `scripts/e2e.sh`, web lint, unit tests, build, generated types up to date, a Playwright
    job against the real API, and both Docker images that `make demo` uses.
    格式、vet、真实 MySQL 上的竞态测试（跳过即失败）、e2e、前端 lint/测试/构建、类型是否过期、Playwright、镜像构建。
19. **How is the frontend tested?** Vitest for the pure helpers in `web/lib` (format, validate, depth, ticks);
    Playwright against the real Go API and MySQL — hold then cancel, form validation, two users crossing with
    click-to-fill, a 375 px layout. Locators use roles and labels, so a restyle doesn't break them.
    Vitest 测纯函数；Playwright 对真实接口跑；按角色和标签定位。
20. **Why one process instead of microservices?** Two days, and correctness first. Packages have clear
    boundaries (the ledger is the only balance writer, the engine has no I/O), so each could become a service;
    the outbox is already the seam for events.
    两天工期、正确性优先；包边界清楚，以后可以拆。

---

## 6. If they ask you to whiteboard 如果让你白板写代码

Say the invariant first, then write the code, then name the test you'd write.
先说不变量，再写代码，最后说要写什么测试。

**A. A token bucket.** Invariant: tokens never exceed `burst`; refill is `elapsed × rate`.
不变量：令牌不超过 burst；按经过的时间补充。

```go
type bucket struct {
	tokens float64
	last   time.Time
}

type Limiter struct {
	mu          sync.Mutex
	rate, burst float64 // tokens per second, bucket size
	buckets     map[string]*bucket
}

// Allow takes one token for key; if none is left it returns how long until one is.
func (l *Limiter) Allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, last: now} // a new client starts full
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second)) // → Retry-After
}
```
Then mention: pass `now` in so tests need no sleeps; a background sweep deletes buckets idle long enough to
be full again; one mutex is fine at this scale (shard the map if it gets hot).
提到：把 now 作为参数，测试不用 sleep；后台清理空闲的桶；一把锁够用，热了再分片。

**B. `rest()`: insert a resting order.** Invariant: bids high → low, asks low → high; within a level, orders
by ID (= time). 不变量：买档从高到低、卖档从低到高；同档按订单号。

```go
func (b *Book) rest(o *Order) {
	levels := b.levels(o.Side) // *[]*Level
	// first level that is "not better" than o.Price (false…true, as sort.Search needs)
	i := sort.Search(len(*levels), func(i int) bool {
		if o.Side == Buy {
			return (*levels)[i].Price <= o.Price
		}
		return (*levels)[i].Price >= o.Price
	})
	if i == len(*levels) || (*levels)[i].Price != o.Price {
		*levels = slices.Insert(*levels, i, &Level{Price: o.Price})
	}
	lvl := (*levels)[i]
	j := sort.Search(len(lvl.Orders), func(j int) bool { return lvl.Orders[j].ID > o.ID })
	lvl.Orders = slices.Insert(lvl.Orders, j, o) // usually j == len: an append
	b.byID[o.ID] = o                              // O(1) lookup for cancel
}
```
The real one is `internal/engine/book.go`. Tests: price priority, time priority, a late smaller ID goes in
front, property test "book never crossed". Complexity: O(log n) search + O(n) insert; fine for one pair,
a B-tree if a benchmark says so.
测试：价格优先、时间优先、晚到的小号排前面、订单簿永不交叉。

**C. An idempotent "place order" handler.** Invariant: one key → at most one hold, ever.
不变量：一个键最多冻结一次。

```go
func placeOrder(ctx context.Context, db *sql.DB, user int64, key string, in Order) (Order, bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Order{}, false, err
	}
	defer tx.Rollback()
	idem := fmt.Sprintf("order:%d:%s", user, key) // namespaced: users can't collide
	res, err := tx.ExecContext(ctx, `INSERT INTO journals (idempotency_key, …) VALUES (?, …)`, idem)
	if isDuplicate(err) { // MySQL 1062 on the journal key: already done
		o, err := loadOrderByIdemKey(ctx, db, idem)
		return o, true, err // replay → 200 with the ORIGINAL order
	}
	if err != nil {
		return Order{}, false, err
	}
	jid, _ := res.LastInsertId()
	r, err := tx.ExecContext(ctx, `UPDATE balances SET available = available - ?, held = held + ?
		WHERE account_id = ? AND available >= ?`, amt, amt, acct, amt)
	if err != nil {
		return Order{}, false, err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return Order{}, false, ErrInsufficientFunds // rollback undoes the journal too
	}
	// INSERT entries (sum to 0), INSERT orders, INSERT outbox — same tx
	return o, false, tx.Commit()
}
```
Points to say: the UNIQUE index, not a SELECT, is what makes it race-free; the journal is first so a
duplicate stops before touching money; a failed hold rolls the key back so a corrected retry can succeed.
要点：靠唯一索引而不是先查再插才没有竞态；journal 放第一步；冻结失败会连键一起回滚。

---

## 7. What I would do next 下一步

1. Multi-row INSERTs for entries inside a batch, then settlement sharded by account (heavy crossing flow
   needs ~390 trades/s; the settler does ~240 in load). 批内多行插入，再按账户分片结算。
2. A write-ahead log of engine input, so a trade seen in the book survives a crash. 引擎输入 WAL。
3. An outbox relay to Kafka for downstream consumers (notifications, analytics). outbox 中继到 Kafka。
4. Private push (my orders, my balances) on the stream, replacing the 1 s polls. 私有推送。
5. Shared rate limits (Redis) once there is more than one API instance; per-user limits at the edge.
   多实例共享限流，边缘按用户限流。
6. One engine goroutine per market when there's a second pair; market/IOC/post-only orders.
   多交易对分片引擎；更多订单类型。
7. A migration tool (golang-migrate) instead of drop-and-recreate. 迁移工具。

---

## 8. "Did you write this yourself?" 「这是你自己写的吗？」

Answer plainly, then move to what you own. 直接回答，然后转到你负责的部分。

> "I wrote it with an AI coding assistant, and the README says so. My part was the direction and the
> judgement: I set the scope and the requirements, decided the architecture with it — single-writer engine,
> MySQL-only ledger, idempotency keys, a global lock order — reviewed every change, and ran the load tests
> that exposed the settlement bottleneck. I can explain every line and why it's there, and I'm happy to walk
> through any file you pick."

> 「我是借助 AI 编程助手写的，README 里写明了。我负责方向和判断：定范围和需求，和它一起定下架构——单写者引擎、只用 MySQL 的账本、幂等键、
> 全局加锁顺序——审查每一处改动，并跑了暴露结算瓶颈的压测。每一行为什么这样写我都能讲清楚，您可以随便挑一个文件，我来讲。」

Before the interview, change these sentences to match exactly what *you* did (e.g. which documents you
wrote, which review findings you raised). Only say what you can back up.
面试前把这几句改成你自己真实做过的事（比如哪些文档是你写的、哪些审查意见是你提的）。只说你能证明的。

Don'ts 不要: don't say "I wrote it all by hand"; don't play the AI part down and get caught out later;
don't claim numbers you can't point to in `docs/bench-k6.txt`.
不要说「全是我手写的」；不要淡化 AI 的部分、之后被问穿；不要说出在 bench-k6.txt 里找不到出处的数字。

If they push ("so what can *you* do?"): offer to live-code one of section 6, or to change something small
on the spot (e.g. add a field to an endpoint end to end: spec → handler → contract test → generated type).
如果追问「那你自己能做什么」：主动提出现场写第 6 节的题，或者现场做一个小改动（规范 → 处理函数 → 契约测试 → 生成类型）。
