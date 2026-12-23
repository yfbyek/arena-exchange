# Tech Spec — Arena Exchange (2-day build)
# 技术方案 — Arena Exchange（两天版）

Owner: Benjamin Yek · Version: v1.0 · Date: 2026-12-21 · Status: Draft for approval
Related: [PRD.md](PRD.md) (what & why) · [SPEC.md](SPEC.md) (full vision) · [GUIDE.md](GUIDE.md) (step-by-step) · [design record](superpowers/specs/2026-12-21-two-day-scope-design.md)

> Where GUIDE.md differs (`services/` paths, `go.work`, ulid, MySQL 8.4 on 3306, duplicate hold returns nil), **this doc wins**: `internal/` packages, one `go.mod`, `crypto/rand` IDs, MySQL 8.0 on 3307, a repeated order returns the original order. GUIDE 和本文不一致的地方以本文为准。

> **How to read this 怎么读：** The PRD says *what*. This doc says *how*: components, data, money math, flows, API, failure cases. Each section ends with **Why 为什么** — the part interviewers ask about.
> PRD 讲「做什么」，本文讲「怎么做」：组件、数据、金额计算、流程、接口、故障情况。每节末尾的「为什么」就是面试官会追问的地方。

---

## 1. Architecture 架构

```
 Browser (Next.js /trade: SSE stream for book + trades, polling for the rest 推送订单簿和成交，其余轮询)
        │  REST JSON + SSE  /api/* ──(Next proxy 代理)──► :8080/v1/*
        ▼
 ┌──────────────────────────── cmd/exchange (one Go process 单个 Go 进程) ───────────────────────────┐
 │                                                                                                   │
 │  internal/api (Hertz)                                                                             │
 │   request-id → log(redact) → auth → handler                                                       │
 │      │ place order: ledger.PlaceOrder (tx) ──► then send PlaceCmd                                 │
 │      │ cancel / book: send CancelCmd / SnapshotCmd (with reply chan 带回复通道)                     │
 │      ▼                                                                                            │
 │  internal/engine  ── one goroutine owns the book 一个 goroutine 独占订单簿 ──                        │
 │      │ emits Events in order 按顺序发出事件: Trade, Cancelled                                         │
 │      ▼  (one channel 一条通道)                                                                      │
 │  settler goroutine ──► ledger.SettleBatch (many events, 1 tx) · SettleTrade · ReleaseHold          │
 │                                                                                                   │
 │  internal/ledger  ── all money changes, raw SQL, one DB transaction each 所有资金变动，每次一个事务 ──   │
 └─────────────────────────────────────────────┬─────────────────────────────────────────────────────┘
                                               ▼
                                MySQL 8.0 (docker, host port 3307)
```

| Package 包 | Owns 负责 | Talks to 依赖 |
|---|---|---|
| `pkg/money` | Amount type, parse/format decimal strings 金额类型、字符串互转 | nothing 无 |
| `internal/ledger` | Every balance change; recon 所有余额变动、对账 | MySQL |
| `internal/engine` | Order book + matching. **Pure Go: no DB, no clock, no I/O** 订单簿和撮合，纯 Go | channels only 只用通道 |
| `internal/settler` | Applies engine events to the ledger, in order 按顺序把引擎事件写进账本 | engine, ledger |
| `internal/api` | HTTP routes, validation, errors 路由、校验、错误 | ledger, engine |
| `cmd/exchange` | Wiring + startup recovery 组装和启动恢复 | all 全部 |
| `web/` | Next.js page 前端页面 | HTTP API |

**Why 为什么**
- **One process, many packages 一个进程、多个包：** 2 days. Packages have clear boundaries, so each could become a service later (the README shows the SPEC's microservice diagram as "next"). 两天工期。包边界清楚，以后能拆成独立服务。
- **Engine is pure 引擎是纯函数式的：** no DB or clock inside means it's fast, deterministic, and testable without Docker. 里面没有数据库和时钟，所以快、结果确定、不用 Docker 就能测。
- **Settler is separate 结算单独一个 goroutine：** the engine never waits for MySQL; matching speed doesn't depend on disk. 引擎从不等 MySQL，撮合速度不受磁盘影响。

---

## 2. Money model 金额模型

### 2.1 Integers in the smallest unit 用最小单位的整数

| Asset | Scale 精度 | 1 unit = | Example 例子 |
|---|---|---|---|
| USDT | 6 | 1,000,000 micro-USDT | `12.5 USDT` → `12_500_000` |
| BTC | 8 | 100,000,000 sat | `0.01 BTC` → `1_000_000` |

Go type: `type Amount int64`. Never `float64`. 永远不用 float64。

### 2.2 Tick and lot 价格档位和数量手数

- **Tick 价格最小变动：** 0.01 USDT = `10_000` micro. Price must be a multiple. 价格必须是它的整数倍。
- **Lot 数量最小单位：** 0.0001 BTC = `10_000` sat. Qty must be a multiple. 数量必须是它的整数倍。
- **Bounds 上限：** price ≤ 1,000,000 USDT, qty ≤ 100 BTC. Otherwise `OUT_OF_BOUNDS`.

**Quote amount 成交金额 (USDT micro):**
```
ticks = price / 10_000          // e.g. 50,000.00 USDT → 5_000_000 ticks
lots  = qty   / 10_000          // e.g. 0.5 BTC       → 5_000 lots
quote = ticks * lots            // 25_000_000_000 micro = 25,000 USDT ✓
```
Proof it's exact 为什么正好：`price*qty/1e8 = (ticks*1e4)*(lots*1e4)/1e8 = ticks*lots`.
Max = 1e8 ticks × 1e6 lots = 1e14 < int64 max 9.2e18 → **no overflow**. 不会溢出。
(Naive `price*qty` overflows: 50,000 USDT × 2 BTC = 5e10 × 2e8 = 1e19. 直接相乘会溢出。)

### 2.3 Fee 手续费

Seller pays 10 bps (0.1%) of the quote received, rounded **down**: `fee = quote * 10 / 10_000`.
卖方按收到金额的 0.1% 付手续费，向下取整。Max `quote*10` = 1e15, safe.

### 2.4 In JSON: decimal strings 接口里用十进制字符串

`"price": "50000.00"`, `"qty": "0.5000"`, `"available": "9500.000000"`.
**Why:** JavaScript numbers are float64 — `0.1 + 0.2 = 0.30000000000000004`, and integers above 2^53 lose precision. Strings round-trip exactly. Prices formatted to tick (2 dp), quantities to lot (4 dp), balances to asset scale.
**为什么：** JS 的数字是浮点数，会丢精度；字符串能原样往返。价格保留 2 位，数量 4 位，余额按资产精度。

---

## 3. Ledger design 账本设计

### 3.1 Accounts 账户

Every user has one `main` account per asset. System accounts (owner_type `system`):
每个用户每种资产一个 main 账户。系统账户如下：

| Kind | Purpose 用途 | Can go negative? 可为负？ |
|---|---|---|
| `genesis` | Where all play money is created. 所有模拟资金的来源 | **Yes 是** |
| `faucet` | Pays out faucet claims 发水龙头 | No |
| `fee` | Collects trading fees 收手续费 | No |

**Where does money come from? 钱从哪来？** Double-entry says every journal sums to zero. So to give the faucet 1,000,000,000 USDT, *someone* must go −1,000,000,000. That's `genesis`. It's the only account allowed below zero, and its negative balance = total money in the system. This is how real ledgers model issuance.
复式记账要求每笔加起来为零。给水龙头 10 亿 USDT，就得有人变成 −10 亿，那就是创世账户。它是唯一允许为负的账户，它的负数正好等于系统里的总资金。真实账本就是这样表示「发行」的。

Seeded by the migration (one `adjust` journal): faucet +1,000,000,000 USDT / genesis −1,000,000,000 USDT; faucet +100,000 BTC / genesis −100,000 BTC.

### 3.2 Balance buckets 余额的两个桶

`available` = free to spend 可用；`held` = locked by open orders 被挂单冻结。Each entry row says which bucket it changes. 每条分录标明改的是哪个桶。

### 3.3 The four money operations 四种资金操作

Every operation = one DB transaction = one journal + entries summing to 0 **per asset** + balances updated + an outbox row.
每个操作 = 一个事务 = 一条 journal + 按资产相加为零的分录 + 更新余额 + 一条 outbox 记录。

**(a) Faucet 领水** — 10,000 USDT + 1 BTC
| account | asset | bucket | amount |
|---|---|---|---|
| faucet | USDT | available | −10,000 |
| user | USDT | available | +10,000 |
| faucet | BTC | available | −1 |
| user | BTC | available | +1 |

**(b) PlaceOrder (hold) 下单冻结** — Alice buys 0.5 BTC @ 50,000 → holds 25,000 USDT
| account | asset | bucket | amount |
|---|---|---|---|
| Alice | USDT | available | −25,000 |
| Alice | USDT | held | +25,000 |
(A sell holds the BTC qty instead. 卖单冻结的是 BTC 数量。)

**(c) SettleTrade 成交结算 — worked example 完整例子**
Bob has a resting sell 0.5 BTC @ 49,000 (maker). Alice's buy @ 50,000 (taker) matches → trades at the **maker's price**, 49,000.
Bob 挂着卖单 0.5 BTC @ 49,000（maker）。Alice 以 50,000 买入（taker），成交价按 maker 的 49,000。

```
held_used = Alice's limit × lots = 50,000 × 0.5 = 25,000 USDT   (what we locked for this fill 为这部分冻结的)
quote     = trade price × lots   = 49,000 × 0.5 = 24,500 USDT   (what she actually pays 实际支付)
refund    = held_used − quote                   =    500 USDT   (price improvement 更优价差额，退给 Alice)
fee       = quote × 0.1%                        =   24.5 USDT
seller    = quote − fee                         = 24,475.5 USDT
```
| account | asset | bucket | amount |
|---|---|---|---|
| Alice | USDT | held | −25,000 |
| Alice | USDT | available | +500 |
| Bob | USDT | available | +24,475.5 |
| fee | USDT | available | +24.5 |
| **USDT sum 合计** | | | **0 ✓** |
| Bob | BTC | held | −0.5 |
| Alice | BTC | available | +0.5 |
| **BTC sum 合计** | | | **0 ✓** |

If the buyer is the maker, trade price = buyer's limit, so refund = 0 (skip zero rows). 如果买方是 maker，成交价就是买方挂的价，退款为 0，零金额分录不写。

**(d) ReleaseHold 解冻（撤单）** — reverse of (b) for the unfilled remainder only. 只退未成交部分，和 (b) 方向相反。
Buy: `ticks(limit) × remaining_lots` USDT; sell: `remaining_qty` BTC. ← **you write this one 这个你来写**

### 3.4 How one operation runs (the 5 steps, GUIDE Step 5) 一个操作的五步

```
BEGIN
 1. INSERT journals(..., idempotency_key)      -- duplicate key (1062) → already done → return original result
                                                  唯一键冲突说明做过了，返回原结果
 2. UPDATE balances SET available = available - ?, held = held + ?
      WHERE account_id = ? AND available >= ?   -- 0 rows → INSUFFICIENT_FUNDS → ROLLBACK
                                                  条件更新，影响 0 行就是余额不足
 3. INSERT entries (...)                        -- must sum to 0 per asset 按资产合计为零
 4. INSERT orders / trades / UPDATE orders      -- business rows, same tx 业务数据同一事务
 5. INSERT outbox (...)                         -- event for later relay 事件，以后由中继发出
COMMIT
```

### 3.5 Idempotency keys 幂等键

`journals.idempotency_key` is UNIQUE. Keys are **namespaced** so two users' keys can't collide:
键带命名空间，避免不同用户的键撞车：

| Operation | Key | Repeat returns 重复时返回 |
|---|---|---|
| PlaceOrder | `order:<user_id>:<Idempotency-Key header>` | the original order (200) 原订单 |
| Faucet | `faucet:<user_id>:<YYYY-MM-DD UTC>` | `FAUCET_ALREADY_CLAIMED` (409) |
| SettleTrade | `trade:<trade_id>` | nil (already settled) if the stored trade has the same orders, qty and price; otherwise `ErrTradeMismatch` (the id was reused) 已结算返回 nil；订单、数量或价格不同则返回 `ErrTradeMismatch`（id 被重复使用） |
| ReleaseHold | `release:<order_id>` | nil (already released) 已解冻 |

Column widened to `VARCHAR(128)` (SPEC had 64; a UUID + prefix + user id can exceed it). 字段改成 128 长。

### 3.6 Locking and deadlocks 锁和死锁

- Step 2's conditional `UPDATE … WHERE available >= ?` takes a **row lock** and checks in one atomic statement — two concurrent holds can't both pass. 条件更新加行锁并在同一条语句里检查，两个并发冻结不可能都通过。
- `SettleTrade` touches up to 5 account rows. It locks them first with `SELECT … FOR UPDATE` **in ascending account_id order**. If every transaction locks in the same order, no two can wait on each other → no deadlock. 结算最多动 5 行，先按 account_id 从小到大加锁。所有事务按同一顺序加锁，就不会互相等待，不会死锁。
- `SettleTrade` then locks its two order rows (`SELECT … FROM orders WHERE id IN (?,?) ORDER BY id FOR UPDATE`) and checks the engine's trade against them: sides, users, `BuyLimitPrice` == buy order price, both open, sell price ≤ price ≤ buy price, tick/lot, qty ≤ what is left, maker/taker are the two orders. Any difference → `ErrTradeMismatch`, nothing moves; `held_used` uses the buy price read from MySQL. Lock order is always **accounts first, then orders** (ReleaseHold does the same), so a cancel and a fill of one order can't deadlock. 结算接着锁两张订单，把引擎的成交逐项和库里核对，不一致 → `ErrTradeMismatch`，不动钱；`held_used` 用库里的买单价格。加锁顺序永远是先账户后订单（解冻也一样），撤单和成交不会死锁。
- If `PlaceOrder`'s transaction still fails with a deadlock (MySQL 1213; InnoDB already rolled it back), the whole transaction is retried **once** (`retryOnDeadlock`). 下单事务如果还是死锁（1213，InnoDB 已回滚），整个事务重试一次。
- A settlement **batch** (§6.4) keeps the same order across all its events: `lockBatch` first locks every balances row of the batch in ascending account_id, then every order row in ascending id, and only then applies the events. A batch is retried once on 1213 too (`SettleBatch` → `retryOnDeadlock`). 结算**批次**（§6.4）对整批事件保持同样的顺序：`lockBatch` 先按 account_id 从小到大锁住整批的余额行，再按 id 从小到大锁订单行，然后才执行事件。批次遇到 1213 也整体重试一次。
- Isolation: MySQL default REPEATABLE READ is fine because we lock what we change. 默认隔离级别够用，因为要改的行都锁了。

### 3.7 Reconciliation 对账

`ledger.Reconcile()` (CLI `make recon`, HTTP `GET /v1/admin/reconciliation`):
1. For every account: `Σ entries(bucket=available) == balances.available` and same for `held`, counting only entries whose `asset` is the account's asset (`JOIN … ON e.account_id = a.id AND e.asset = a.asset`). 每个账户：同资产的分录合计等于余额。
2. For every asset: `Σ all entries == 0`. 每种资产：所有分录合计为零。
3. Every `held` equals what open orders should hold (Σ remaining hold of open orders per account). 冻结额等于该账户所有挂单应冻结的合计。
4. Every entry points at an account that exists, and its `asset` equals that account's asset. 每条分录指向的账户都存在，且资产和账户一致。
5. For every journal and asset: `Σ entries == 0` — each operation balances on its own, so two bad journals can't cancel out inside check 2. 每条 journal 的每种资产分录合计为零，两条坏 journal 不能在第 2 条的总数里互相抵消。

Check 3 maps order side to asset: buy orders hold USDT, sell orders hold BTC (valid because there is one pair). 第 3 条按方向对应资产：买单冻结 USDT，卖单冻结 BTC（只有一个交易对所以成立）。
All five queries run in one read-only REPEATABLE READ transaction, so they see one snapshot. 五条查询在同一个只读快照里执行。

Result: `{ "ok": true }` or `{ "ok": false, "mismatches": [...] }`.

**Two SQL traps for the ledger 账本的两个 SQL 坑：**
- MySQL's `RowsAffected` counts only rows actually *changed*; an `UPDATE` by 0 returns 0 and looks like `INSUFFICIENT_FUNDS`. So money helpers skip zero amounts before touching SQL. 金额为 0 的 UPDATE 会返回 0 行，看起来像余额不足；所以金额为 0 直接跳过。
- A single-table `UPDATE … SET a = …, b = …` assigns **left to right**, and later expressions see the new values. Write the `status = CASE …` before `filled_qty = filled_qty + ?`, or compute it from the new value deliberately. 单表 UPDATE 从左往右赋值，后面的表达式看到的是新值；status 的 CASE 要写在 filled_qty 前面。

**Why 为什么**
- **Double-entry 复式记账：** a bug can't create or destroy money silently — the sums stop being zero and recon catches it. 有 bug 时钱不会悄悄多出来或消失，合计不为零，对账会发现。
- **Conditional UPDATE over SELECT-then-UPDATE 用条件更新：** "read, check, write" in app code has a gap between read and write where another request sneaks in. One SQL statement has no gap. 先读再判断再写，中间有空隙会被别的请求钻进来；一条 SQL 没有空隙。
- **Outbox without relay 写 outbox 但不做中继：** keeps the transaction shape correct now; adding Kafka later = adding a relay, no change to money code. 现在事务结构就是对的，以后加 Kafka 只需加中继，不用改资金代码。

---

## 4. Data model 数据模型

`migrations/001_init.sql` = SPEC §6 with these changes 相对 SPEC §6 的改动:

| Table | Change 改动 | Why 原因 |
|---|---|---|
| `users` | `password_hash` NULL (no passwords in v1) | API-key-only auth 只用 API key |
| `accounts` | `owner_id BIGINT NOT NULL DEFAULT 0` (0 = system) | a UNIQUE index allows many NULLs, so NULL wouldn't stop duplicate system accounts 唯一索引允许多个 NULL，用 0 才挡得住重复的系统账户 |
| `accounts` | `kind` adds `genesis` | money issuance (§3.1) |
| `balances` | add `allow_negative BOOL NOT NULL DEFAULT FALSE`; `CHECK (held >= 0 AND (available >= 0 OR allow_negative))` | only genesis may go negative 只有创世账户可为负 |
| `journals` | `idempotency_key VARCHAR(128)` | §3.5 |
| `orders` | add `held_remaining BIGINT NOT NULL` (what this order still holds) | release + recon check 3 easy 撤单和对账第 3 条直接用 |
| `outbox` | `event_id CHAR(26)` = random base32 from `crypto/rand` | no ulid dependency 不加依赖 |
| `trades` | add `buyer_user_id`, `seller_user_id`, `fee` | "my trades" query 查我的成交 |

Seed (same file): assets USDT(6), BTC(8); system accounts genesis/faucet/fee × USDT/BTC; the issuance journal (§3.1).
Applied by `make migrate`: `DROP DATABASE IF EXISTS` + `CREATE DATABASE` for `arena` and `arena_test`, then `docker compose exec -T mysql mysql -uroot -proot <db> < migrations/001_init.sql` into each. Re-runnable, and it **wipes all data** each time 可重复执行，但每次都会清空数据. (No migration tool for 2 days — README notes golang-migrate as next.) 两天里不引入迁移工具，直接用 mysql 命令执行。

---

## 5. Matching engine 撮合引擎

### 5.1 Data structures 数据结构
```go
type Order struct { ID int64; UserID int64; Side Side; Price, Remaining int64; LimitTicks int64 }
type Level struct { Price int64; Orders []*Order }  // sorted by order ID within a price 同价按订单号排序（订单号即时间）
type Book  struct {
    Bids []*Level   // sorted high → low 从高到低
    Asks []*Level   // sorted low → high 从低到高
    byID map[int64]*Order  // for O(1) cancel lookup 撤单时快速查找
}
```
**Priority 优先级 = (price, order ID).** Order IDs are time-ordered (snowflake-style), so ID = time. Using ID rather than arrival time makes live matching and restart-rebuild produce the **same** queue order.
价格优先，同价按订单号。订单号随时间递增，所以订单号就代表时间。用订单号而不是到达时间，实时撮合和重启重建出来的队列顺序才一致。

### 5.2 Commands in, events out 命令进、事件出
```go
// in 输入 (one channel 一条通道, engine reads one at a time 逐个处理)
PlaceCmd{Order}  ·  CancelCmd{OrderID, UserID, Reply chan CancelResult}  ·  SnapshotCmd{Depth, Reply chan BookView}
// out 输出 (one ordered channel → settler 一条有序通道给结算)
TradeEvent{TradeID, MakerID, TakerID, BuyerID, SellerID, Price, Qty, BuyLimitTicks}
CancelledEvent{OrderID, UserID, Side, RemainingQty, LimitPrice, Reason, Reply chan CancelResult}  // the engine copies CancelCmd.Reply here; the settler answers it exactly once, after ReleaseHold succeeds 引擎把 CancelCmd 的回复通道转交过来，结算成功后只回复一次
// every reply channel has buffer 1 so the replier never blocks 回复通道缓冲都是 1，回复方永远不会被卡住
```

### 5.3 Matching algorithm 撮合算法
```
on PlaceCmd(taker):
  opposite = taker is buy ? Asks : Bids
  while taker.Remaining > 0 and opposite not empty and crosses(taker, best level):
      maker = best level's first order
      if maker.UserID == taker.UserID:        // self-trade prevention 防自成交
          emit CancelledEvent(taker remainder); return
      qty = min(taker.Remaining, maker.Remaining)
      emit TradeEvent(price = maker.Price, qty)
      reduce both; remove maker if 0; remove level if empty
  if taker.Remaining > 0: book.rest(taker)    // ← you write rest() 这个你来写
crosses: buy crosses if taker.Price >= ask.Price; sell if taker.Price <= bid.Price
```

### 5.4 Restart recovery 重启恢复
On startup, before HTTP opens: load `orders WHERE status IN ('new','partially_filled') ORDER BY id`, `rest()` each with `Remaining = qty − filled_qty`. No matching during load (they were already non-crossing).
Also call `ids.EnsureAbove(ledger.MaxID())` first, so new order and trade IDs are always above every stored one even if the clock went backwards. A PRIMARY-key clash in `PlaceOrder` is a real error, not `CLIENT_ORDER_ID_TAKEN`.
启动时、开放接口之前，从库里按订单号加载未完成的订单放回订单簿。加载时不撮合，因为它们本来就不交叉。
还要先调 `ids.EnsureAbove(ledger.MaxID())`，即使时钟回拨，新的订单号和成交号也一定比库里的都大。`PlaceOrder` 撞主键是真正的错误，不是 `CLIENT_ORDER_ID_TAKEN`。

**Why 为什么**
- **Single writer 单一写者：** one goroutine owns the book → no mutex, no data race, deterministic. Same idea as LMAX. 一个 goroutine 独占订单簿，不用锁，没有数据竞争，结果确定。
- **Sorted slices 排序切片：** simple and fast enough for one pair; a Go benchmark decides if we need a B-tree later. 一个交易对够快；以后用基准测试决定要不要换 B 树。
- **DB as recovery source instead of WAL 用数据库代替 WAL 恢复：** the DB already has every accepted order. Trade-off in §9. 数据库已经有所有订单，取舍见第 9 节。

---

## 6. Order lifecycle 订单生命周期

### 6.1 Place 下单
```
Client ──POST /v1/orders (Idempotency-Key)──► API
API: validate tick/lot/bounds → new order ID
API ──► ledger.PlaceOrder: [journal · hold · entries · INSERT orders(status=new) · outbox]  COMMIT
API ──PlaceCmd──► engine ──TradeEvent(s)──► settler ──► ledger.SettleTrade (1 tx) or SettleBatch (1 tx for many, §6.4)
API ◄── 201 {order}  (returns after commit + send; doesn't wait for matching 不等撮合结果)
```

### 6.2 Cancel 撤单
```
Client ──DELETE /v1/orders/{id}──► API ──CancelCmd──► engine
engine: not in book → reply NOT_FOUND / NOT_OPEN
engine: remove from book ──CancelledEvent──► settler (same channel as trades, so all earlier trades settle first 和成交同一条通道，之前的成交一定先结算)
settler ──► ledger.ReleaseHold [release remainder · status=cancelled]  COMMIT ──reply──► API ──► 200
```

### 6.3 Status machine 状态机
```
new ──fill──► partially_filled ──fill──► filled
 │                 │
 └──cancel / STP───┴──► cancelled
```
SettleTrade locks both order rows and refuses a fill for an order that is not open with `TRADE_MISMATCH` (no money moves); its `CASE WHEN status='cancelled' THEN 'cancelled' …` stays as a last safety net so a late fill never "un-cancels". 结算先锁住两张订单，订单不是挂单状态就以 `TRADE_MISMATCH` 拒绝（不动钱）；`CASE` 保持 cancelled 只是最后一道保险。

**Why the single event channel 为什么只用一条事件通道：** if cancel and trades travelled separately, a cancel could release funds before an earlier trade consumed them → stuck or double-spent holds. One ordered channel = the settler sees events exactly in the order the engine produced them.
如果撤单和成交走两条通道，撤单可能比前面的成交先结算，冻结金额就会算错。一条有序通道保证结算看到的顺序和引擎产生的顺序完全一致。

### 6.4 Settlement in batches (group commit) 批量结算（组提交）

**Problem 问题.** The settler used to commit one MySQL transaction per event. Under the k6 crossing load it settled ~10 trades/s while k6 ran and ~120–140 trades/s once the load stopped; the 4096-event channel filled, the engine blocked, its command channel filled, and 73% of `POST /v1/orders` got 503 `BUSY` (docs/bench-k6.txt, 2026-12-21). Money stayed correct; throughput did not.
以前结算 goroutine 每个事件提交一个事务。k6 交叉压测运行时每秒只结算约 10 笔，压测停止后约 120–140 笔，事件通道满、引擎阻塞、命令通道满，73% 的下单请求得到 503 `BUSY`。钱是对的，吞吐量不够。

**Design 设计** (`internal/settler/settler.go`, `internal/ledger/batch.go`):
```
loop:
  ev = <-events                                   block until there is work 阻塞等到有事做
  batch = [ev] + events ALREADY queued, ≤ MaxBatch (256)   non-blocking drain, no timer 不阻塞地取，不用定时器
  1 event   → SettleTrade / ReleaseHold, own tx (unchanged path 原路径不变)
  many      → SettleBatch, ONE tx:
                BEGIN
                lockBatch: balances rows ↑account_id, then order rows ↑id     (§3.6 global order)
                for each event, in order: settleTradeTx / releaseHoldTx   (own journal + key each)
                COMMIT                                                    one log flush for all 整批只刷一次盘
              → answer every CancelledEvent.Reply, in event order        after COMMIT only 只在提交后
  batch error → whole tx rolled back, nobody answered → apply the same events one per tx (old path)
```

| Rule 规则 | How it holds 怎么保证 |
|---|---|
| **Order 顺序** | One goroutine, one channel; `drain` appends in channel order and the loop applies the slice in order. No timer: the settler never holds an event back to wait for company, so batching adds no delay and can't reorder. 一个 goroutine、一条通道；按通道顺序追加、按切片顺序执行；不用定时器，不会为了凑批扣住事件。 |
| **Idempotency 幂等** | Still per event, not per batch: each trade has its own `trade:<id>` journal, each release its own `release:<order_id>`. A duplicate inside the same batch hits the batch's own uncommitted journal row (1062 inside one tx) and is a no-op; `sameAsStored` reads through the tx so it sees that row. Replaying a whole batch after a crash moves nothing twice — and if COMMIT succeeded but its answer was lost (connection dropped), the one-by-one fallback just finds every key used and answers the cancels. 仍按事件：每笔成交、每次解冻各自一条 journal 和键。同一批次里的重复撞上本事务未提交的 journal 行（1062），是空操作；`sameAsStored` 通过 tx 读，看得见那一行。崩溃后重放整批也不会重复动钱；如果 COMMIT 其实成功了但回复丢了（连接断开），退回逐个时会发现每个键都已用过，直接回复撤单。 |
| **Lock order 加锁顺序** | `lockBatch` locks the union of the batch's rows up front in the §3.6 order and hands the looked-up account ids to the events (`batchLocks`), which then don't query or lock them again. While applying, the batch only re-reads rows it holds and inserts new rows, so it has nothing to wait for halfway: no cycle with `PlaceOrder` (1 balances row), `Faucet` (ascending), API `ReleaseHold` (account → order). `SettleBatch` retries once on 1213. 先按 §3.6 顺序锁住整批要用的行，把查到的账户 id 交给各事件复用，不再查、不再锁；执行时只读自己已持有的行并插入新行，中途没有要等的锁，所以和下单、领水、接口解冻都形成不了环。 |
| **Error isolation 错误隔离** | All or nothing. A business error in one event (`ErrTradeMismatch`, `ErrOrderNotOpen`, …) or any DB error rolls the whole batch back and returns `batch op i of n: <err>` (still `errors.Is`-able). The settler logs one WARN and applies the same events **one per transaction** with the old `applyWithRetry`: the good events before the bad one commit, the bad one gets exactly today's handling (backoff, never skipped, `SETTLER_STUCK` from attempt 10), the events after it wait behind it. 要么全成要么全不成。任何错误回滚整批；结算记一条 WARN，然后把这些事件逐个、一个事务一个地用原来的 `applyWithRetry` 执行：坏事件前面的提交，坏事件得到和现在完全一样的处理，后面的排队等。 |
| **Reply after commit 提交后才回复** | Replies are sent only after `SettleBatch` returned nil (= COMMIT succeeded), once each. A failed batch answers nobody; the one-by-one path answers each cancel after its own commit. Tests check a reply never arrives before MySQL shows the order cancelled. 只有 `SettleBatch` 返回 nil（提交成功）后才回复，每个只回一次；失败的批次不回复任何人，逐个路径在各自提交后回复。 |

**Why fallback, not SAVEPOINT 为什么用退回逐个，而不是 SAVEPOINT.** With `SAVEPOINT` per event we could roll back just the bad event and commit the rest — but the rest *after* it must not be applied anyway (never skip, never reorder), and the bad event must be retried with backoff and alerting, which is exactly what the one-by-one path already does. Fallback reuses that proven path and adds no new SQL; its cost (re-running the good prefix one by one) is paid only when something is already wrong, which is rare. SAVEPOINT 能只回滚坏事件、提交其余的——但坏事件**后面**的本来就不能先执行（不跳过、不乱序），坏事件本身要退避重试并报警，这正是逐个路径已有的行为。退回逐个复用了已被测试证明的路径，不加新 SQL；代价（把前面好的再逐个跑一遍）只在已经出问题时才付，很少发生。

**What actually costs time 时间真正花在哪** (measured on the dev machine, docker MySQL, one connection 开发机实测):

| | time 耗时 |
|---|---|
| one round trip (`SELECT 1`) 一次往返 | ~85 µs |
| a statement with `?` args, server-side prepared (driver default) 带参数语句（驱动默认服务端预处理） | ~180 µs (PREPARE + EXECUTE) |
| same, `InterpolateParams=true` 开启客户端插值 | ~85 µs |
| COMMIT with `innodb_flush_log_at_trx_commit=1` (fsync) 提交（刷盘） | ~1.2 ms |

A trade was ~26 statements ≈ 4.7 ms + 1.3 ms commit, so on an idle database batching the commit alone removes only ~20%. **Under load the picture is different**: the old settler settled only ~10 trades/s while k6 ran (not its idle ~130), because each one-trade transaction waited for row locks and MySQL time behind ~1,100 req/s of holds and BUSY-releases on the same users' rows. That wait is paid per *transaction*, so batching is what fixes it (k6: interpolation alone ≈ 13 trades/s, batching alone ≈ 126/s). On top of that, (1) `InterpolateParams` in `openDB` — one round trip per statement instead of two, for every query in the process — and (2) `batchLocks` — inside a batch the 4 account lookups and 5 re-locks per trade are answered from memory (~26 → ~17 statements) — bring it to ≈ 233–253 trades/s in load. Full numbers: docs/bench-k6.txt (2026-12-22) and the README.
一笔成交约 26 条语句 ≈ 4.7 ms，加 1.3 ms 提交，所以在空闲的数据库上只合并提交只省约 20%。**负载下情况不同**：k6 运行时旧结算每秒只结算约 10 笔（不是空闲时的约 130），因为每个单笔事务都要排在同一批用户行上每秒约 1,100 个冻结和 BUSY 解冻后面等锁、等 MySQL。这个等待按**事务**付，所以真正解决它的是批量（k6：只开插值约 13 笔/秒，只批量约 126 笔/秒）。再加上 (1) `openDB` 里的 `InterpolateParams`（整个进程每条语句一次往返而不是两次）和 (2) `batchLocks`（批次里每笔成交的 4 次账户查询和 5 次重复加锁直接从内存回答，约 26 → 17 条语句），负载下达到约 233–253 笔/秒。完整数字见 docs/bench-k6.txt（2026-12-22）和 README。

**MaxBatch = 256, and its cost 批次上限及其代价.** Every row a batch touches stays locked until its COMMIT, so a `PlaceOrder` for one of those users waits for the whole batch: bigger batches mean higher API latency. Smaller is not simply better, though: each batch first acquires its locks one by one behind in-flight `PlaceOrder`s, a roughly fixed wait per batch. Measured under CROSS=1: MaxBatch 64 → 52% BUSY, ~140 trades/s under load; 256 → 13% BUSY, ~250 trades/s (trial runs, 2026-12-22). 256 is the measured better point, not a law. Final runs: accepted-order p95 went from ~220 ms to ~770 ms — the price of the locks. 256 是实测较好的点，不是定律。正式运行里被接受订单的 p95 从约 220 ms 升到约 770 ms，这是锁的代价。
批次碰过的每一行都要到提交才放锁，这些用户的下单要等整批做完：批次越大，接口延迟越高。但也不是越小越好：每批先要在进行中的下单后面逐个拿锁，这是每批大致固定的等待。CROSS=1 实测：64 → 52% BUSY、负载下约 140 笔/秒；256 → 13% BUSY、约 250 笔/秒（2026-12-22 试跑）。256 是实测较好的点，不是定律。

**Crash 崩溃.** A batch commits all or nothing, so a crash before COMMIT loses the whole batch's settlement (up to 256 trades) instead of one — still money-correct (§9: the orders are still open with their holds and rematch after restart), but more of the trades a user may have seen can disappear. 批次要么全提交要么全不提交，提交前崩溃会丢掉整批（最多 256 笔）的结算而不是一笔——钱仍然是对的（§9：订单仍是挂单且冻结在，重启后重新撮合），只是用户看到过的成交可能消失得更多。

**Why 为什么**
- **Group commit 组提交：** the classic fix for "one durable commit per tiny write" — Kafka producers batch, databases group-commit their logs. We do it at the application level because only the settler knows which events may share a transaction. 「每个小写入一次持久提交」的经典解法；只有结算 goroutine 知道哪些事件可以共用一个事务，所以在应用层做。
- **Measure before you believe 先测再信：** the first version (group commit only) gained far less than expected in a trial; timing single statements showed round trips, not fsync, were the cost; and an "interpolation only" control run showed that under load the per-transaction lock wait matters most, which only batching removes. 第一版（只合并提交）试跑收益低于预期；单条语句计时表明成本在往返而不在刷盘；「只开插值」的对照运行又表明负载下最大的是按事务付的锁等待，只有批量能去掉。

---

## 7. API 接口

### 7.1 Endpoints and errors 接口和错误

Base `http://localhost:8080/v1`. Auth header `X-API-Key` (except register, the three market routes, docs and the root-level `/healthz`). Mutations need `Idempotency-Key` where noted.

| Method | Path | Body / query | 200/201 response |
|---|---|---|---|
| POST | `/auth/register` | `{"email":"a@x.io"}` | **201** `{"user_id":"1","api_key":"ak_…"}` (shown once 只显示一次) |
| POST | `/faucet` | — (no Idempotency-Key: the daily key is built server-side 不需要幂等键，服务端按日期生成) | **200** `{"balances":[…]}` |
| GET | `/balances` | — | `[{"asset":"USDT","available":"10000.000000","held":"0.000000"}, …]` |
| POST | `/orders` | `{"side":"buy","price":"50000.00","qty":"0.5000","client_order_id":"opt"}` + `Idempotency-Key` | `{"id":"…","status":"new",…}` |
| DELETE | `/orders/{id}` | — | `{"id":"…","status":"cancelled"}` |
| GET | `/orders?status=open` | optional `limit` 1..200: the newest that match `status`; no default, without it all matching orders 可选 `limit` 1..200：取符合 `status` 的最新几张；没有默认值，不带则返回全部符合的订单 | `[order…]` |
| GET | `/trades/mine?limit=50` | — | `[{"id","side","price","qty","fee","created_at"}…]` |
| GET | `/markets/BTC-USDT/book?depth=10` | — | `{"bids":[["50000.00","0.5000"]],"asks":[…]}` |
| GET | `/markets/BTC-USDT/trades?limit=50` | public, limit 1..100 公开 | `{"trades":[{"id","price","qty","time"}…]}` newest first, settled only 最新在前，只含已结算 |
| GET | `/markets/BTC-USDT/stream` | public, Server-Sent Events (§7.2) 公开，SSE | `text/event-stream`: `book` and `trades` events + `: ping` |
| GET | `/admin/reconciliation` | header `X-Admin-Key` | `{"ok":true,"mismatches":[]}` |
| GET | `/docs` | — | `openapi.yaml` (hand-written; e2e polls it e2e 用它) |
| GET | `/docs`, `/openapi.yaml` **at the root** 根路径 | — | interactive docs page (Scalar) and the raw spec (§7.3) 交互式文档页和原始规范 |
| GET | `/healthz` **at the root** 根路径 | — | `{"status":"ok"}`; **503** `DB_UNAVAILABLE` when the database ping fails or takes longer than 1 s (the compose healthcheck polls it) 数据库 ping 失败或超过 1 秒回 503；compose 健康检查用它 |

IDs are returned as **strings** (int64 > 2^53 breaks JS). ID 用字符串返回，int64 太大 JS 会丢精度。

**Order object 订单对象:** `{"id","side","price","qty","filled_qty","status","client_order_id","created_at"}` (created_at RFC 3339 UTC). **Book 订单簿:** best price first — bids high→low, asks low→high 最优价在前. `docs/openapi.yaml` is the source of truth for field names 字段名以 openapi.yaml 为准.

**Errors 错误** — always `{"error":{"code","message","request_id"}}`:

| Code | HTTP | When 何时 |
|---|---|---|
| `INVALID_REQUEST` | 400 | bad JSON / missing field / bad side / Idempotency-Key or client_order_id over 64 bytes (ledger: `ErrInvalidOrder`) 格式错、缺字段、方向不对、幂等键或 client_order_id 超过 64 字节 |
| `MISSING_IDEMPOTENCY_KEY` | 400 | header missing 缺幂等键 |
| `INVALID_TICK` / `INVALID_LOT` | 400 | not a multiple of tick/lot 不是档位或手数的整数倍 |
| `OUT_OF_BOUNDS` | 400 | price/qty ≤ 0 or above max 超出范围 |
| `UNAUTHORIZED` | 401 | bad/missing API key 或 admin key |
| `ORDER_NOT_FOUND` | 404 | not yours or doesn't exist 不存在或不是你的 |
| `EMAIL_TAKEN` / `FAUCET_ALREADY_CLAIMED` / `ORDER_NOT_OPEN` / `CLIENT_ORDER_ID_TAKEN` | 409 | conflict 冲突（`CLIENT_ORDER_ID_TAKEN`: same client_order_id with a different Idempotency-Key 同一 client_order_id 配了不同幂等键） |
| `INSUFFICIENT_FUNDS` | 422 | not enough available 可用余额不足 |
| `RATE_LIMITED` | 429 | too many orders/cancels for this user, or registrations from this client IP (§7.4); header `Retry-After` (whole seconds ≥ 1) 请求太频繁，带 Retry-After |
| `BUSY` | 503 | engine queue full, retry later (§8); for the stream: a stream limit is reached (§7.2) 引擎队列满，稍后重试；推送：达到连接上限 |
| `DB_UNAVAILABLE` | 503 | `GET /healthz`: the database ping failed or took longer than 1 s (cause logged with request_id) 健康检查：数据库 ping 失败或超过 1 秒，原因按 request_id 查日志 |
| `TIMEOUT` | 504 | engine/settler didn't answer in time (cancel 5s, book 2s) 超时 |
| `INTERNAL` | 500 | anything else (logged with request_id) 其他，按 request_id 查日志 |

Middleware order 中间件顺序: request ID → access log (redacts `X-API-Key`, `X-Admin-Key`; no bodies on `/auth/*`) → auth → rate limit (§7.4, on the order and register routes) → handler.

### 7.2 Market stream (SSE) 行情推送

`GET /v1/markets/BTC-USDT/stream` pushes the book and new trades to the browser instead of every tab polling
every second. Code: `internal/api/hub.go` (fan-out), `internal/api/stream.go` (HTTP handler), `internal/api/proxies.go`
(who the client is). 把订单簿和新成交推给浏览器，而不是每个标签页每秒轮询。

```
 one hub goroutine 一个 hub goroutine                 many stream handlers 很多推送处理函数
 every 200 ms 每 200 毫秒:                             ┌─► chan (buffer 64) ─► write "event: book…" ─► browser
   SnapshotCmd{Depth:10} ──► engine                    ├─► chan ──► …
   SELECT … FROM trades WHERE id > lastID ──► MySQL    └─► chan ──► …
   changed? encode ONE frame ──► broadcast (never blocks; full buffer → drop that client)
```

- **Wire format 格式:** on connect `retry: 1000`, then the current state (`event: book` = exactly the JSON of
  `GET /book?depth=10`; `event: trades` = `{"trades":[…latest 50…]}`), then an event only when something changed, and
  `: ping` every 15 s. 连上先发 retry 和当前状态，之后只在有变化时发事件，每 15 秒一行心跳注释。
- **One poller, not N 一个轮询者，不是 N 个:** one engine snapshot and one MySQL query per tick whatever the number of viewers;
  each change is JSON-encoded once and the same bytes go to every client. The engine and settler know nothing about
  streaming (no hook in the settler). 无论多少人看，每周期一次快照、一次查询；每次变化只编码一次。引擎和结算不知道推送。
- **Only settled trades 只推已结算成交:** `id > lastID` on the trades table, oldest first, 100 per tick. Correct because trade
  IDs grow in commit order (one settler, engine order). 成交号按提交顺序递增，所以不会漏。
- **Slow clients 慢客户端:** a full per-client buffer means the client is dropped (its channel closed): never waited for (one
  slow phone must not stall everybody), never skipped (a gap in trades would be wrong). EventSource reconnects and gets the
  full state. 缓冲满了就断开：不等、不跳帧；浏览器自动重连拿完整状态。
- **Shutdown 关闭:** a stream never ends by itself and Hertz's graceful shutdown waits up to 5 s for running handlers, so
  `main` stops the hub in an `OnShutdown` hook; the hub closes every client channel and the handlers return (measured: the
  server exited 0.07 s after SIGTERM with 3 open streams). 关闭时先停 hub，所有推送立即结束。
- **Our own ~60 lines, not hertz-contrib/sse 自己写:** SSE is plain text over a chunked response; `HijackWriter` + `Flush` is all
  it needs, one dependency fewer, every byte visible. Hertz's 3-min `ReadTimeout` applies only while reading a request and
  there is no write timeout by default, so long streams are not cut (a stream stayed open > 70 min in a manual test).
- **Proxies 代理:** `Cache-Control: no-cache, no-transform` (compression must not buffer it), `X-Accel-Buffering: no`,
  `Connection: close`. Verified unbuffered through the Next dev rewrite and the standalone build (events ≤ 0.2 s after the
  order). 已验证经 Next 代理（dev 和 standalone）不被缓冲。

**Abuse limits 防滥用限制** (the stream is public and long-lived, so one client must not exhaust the server; security
review 12-22) 推送公开且长连接，一个客户端不能耗尽服务器（12-22 安全审查）:

| Limit 限制 | Value | Why 为什么 |
|---|---|---|
| total streams 总数 | 1,000 → 503 `BUSY` | each stream is a goroutine + a socket 每条一个 goroutine 加一个连接 |
| per TCP peer IP 每个 TCP 对端 IP | 5 → 503 `BUSY` (trusted proxies exempt 受信任代理豁免) | one client can't take all 1,000 一个客户端占不满 |
| slot accounting 名额计数 | from `Subscribe` until the handler returns 从订阅到处理函数返回 | a dropped client still holding its socket keeps counting 被断开但还占着连接的继续计数 |
| write deadline 写截止 | 10 s per write 每次写 | a client that never reads can't pin a handler 不读的客户端占不住处理函数 |
| lifetime 寿命 | 30 min, then EventSource reconnects 然后自动重连 | every slot is re-checked against the limits 名额定期重新过一遍限制 |
| disconnect 断开 | Hertz `SenseClientDisconnection` cancels ctx 取消 ctx | the slot is freed at once, not at the next heartbeat 名额立即归还 |

**Who is "the client IP" 客户端 IP 是谁** (`proxies.go`): always the **TCP peer**, the one address a client cannot fake.
`X-Forwarded-For` is never read, and neither is Hertz's `c.ClientIP()` (it believes forwarded headers from anyone). An
empty or unparsable peer goes into one shared `unknown` bucket that is capped like any IP: the limit fails closed, it is
never skipped by accident.
永远按 **TCP 对端**算，这是客户端唯一伪造不了的地址。从不读 X-Forwarded-For，也不用 Hertz 的 c.ClientIP()（它对谁都相信转发头）。
空的或解析不了的对端归入一个共享的 unknown 桶，和任何 IP 一样受限：限制是收紧的，不会意外被跳过。

Why not `X-Forwarded-For` from a trusted proxy? Walking it from the right is only safe when the proxy **appends** the real
socket address of its client. Evidence (12-22, Next 16.5.3, both `pnpm dev` and the standalone server, API replaced by a
header dump): a request to `/api/markets/BTC-USDT/trades` sent with `X-Forwarded-For: 6.6.6.6` reached the API with exactly
`x-forwarded-for: 6.6.6.6` plus `x-forwarded-host`; without the header, the API got no `X-Forwarded-For` at all. So Next
passes the browser's value through and appends nothing: the right-most hop is browser-controlled.
为什么受信任的代理发来的 X-Forwarded-For 也不读？从右往左读只有在代理会**追加**它客户端的真实连接地址时才安全。证据（12-22，Next 16.5.3，
`pnpm dev` 和 standalone 都测了，接口换成打印请求头的程序）：带 `X-Forwarded-For: 6.6.6.6` 请求 `/api/markets/BTC-USDT/trades`，接口收到的
正好是 `x-forwarded-for: 6.6.6.6` 加 `x-forwarded-host`；不带这个头时，接口收不到任何 X-Forwarded-For。所以 Next 原样转发浏览器写的值、什么都不追加：
最右边的地址由浏览器决定。

What `TRUSTED_PROXIES` does instead (comma-separated IPs/CIDRs, default empty): a stream whose TCP peer is listed skips the
**per-IP** cap, because every user behind that proxy has the proxy's address; the global cap, write deadline and lifetime
still apply. Compose lists the web container's fixed address 172.29.40.10 on the `edge` network, so browsers using
`make demo` are not squeezed into 5 streams in total.
TRUSTED_PROXIES 的作用（逗号分隔的 IP/CIDR，默认为空）：TCP 对端在列表里的推送跳过**每 IP** 限制，因为那个代理后面所有用户的地址都是代理的地址；
总数、写截止、寿命照样生效。compose 写的是 web 容器在 edge 网络上的固定地址 172.29.40.10，所以 `make demo` 的浏览器不会被挤在一共 5 条里。

- Trade-off 取舍: behind our Next proxy there is **no per-user limit**, only the global 1,000. In production, per-client
  limits belong at the edge (reverse proxy / CDN rate limits, or an nginx in front that sets `X-Forwarded-For` from
  `$remote_addr` and talks to the API directly). Making Next append the browser IP would need a custom server; out of scope.
  在我们的 Next 代理后面**没有按用户的限制**，只有总数 1,000。生产环境按客户端的限制应放在边缘（反向代理 / CDN 限流，或者在前面放一个按 `$remote_addr`
  设置 X-Forwarded-For 并直连接口的 nginx）。要让 Next 追加浏览器 IP 需要自定义服务器，超出范围。
- Direct clients (curl, scripts hitting the API port) are fully limited: 5 per IP, whatever headers they send.
  直连接口的客户端完全受限：每 IP 5 条，发什么头都没用。
- Loopback is **not** exempt by default, although the API binds 127.0.0.1 by default: the default must be safe for any
  `HTTP_ADDR`, and any local process could then open 1,000 streams. Locally all `pnpm dev` tabs share 127.0.0.1 → 5
  streams; extra tabs fall back to 1 s polling. Set `TRUSTED_PROXIES=127.0.0.1,::1` if you want more.
  默认不豁免回环地址，尽管接口默认只绑 127.0.0.1：默认值要对任何 HTTP_ADDR 都安全，否则本机任何进程都能开 1,000 条。本地所有 pnpm dev 标签页共用 5 条，多出的退回每秒轮询。
- The stream stays public (no API key) on purpose: it carries only public market data, like `GET /book`.
  `SenseClientDisconnection` applies to every handler (as in Go's net/http): a client that hangs up mid-order cancels the
  transaction, which rolls back, and a retry with the same Idempotency-Key is still safe.
  推送保持公开，因为只有公开行情。SenseClientDisconnection 对所有处理函数生效：下单途中断开会让事务回滚，用同一幂等键重试仍然安全。

### 7.3 OpenAPI: interactive docs, contract test, generated types 交互式文档、契约测试、生成类型

`docs/openapi.yaml` is the **single source of truth** for the API; three things keep code and spec from drifting apart.
`docs/openapi.yaml` 是接口的**唯一来源**；下面三件事保证代码和规范不会各说各话。

1. **Interactive docs 交互式文档:** `GET /docs` is `docs/openapi.html`: Scalar (pinned version, Subresource Integrity hash)
   renders `/openapi.yaml` from the same origin, so "Try it" calls this server without CORS. 固定版本加 SRI 校验，同源调用。
2. **Contract test 契约测试** (`internal/api/contract_test.go`): loads the embedded spec with kin-openapi, `doc.Validate`s it
   (bad `$ref`s, examples that don't match their schema), drives every endpoint through success and main error cases —
   including BUSY, TIMEOUT, INTERNAL and DB_UNAVAILABLE (closed DB pool) and the stream — and checks each response with
   `openapi3filter.ValidateResponse` (status must be listed, Content-Type, body schema with `additionalProperties: false`
   and `Error.code` narrowed per status). It also fails if a Hertz route is missing from the spec or a spec operation was
   never exercised. 规范自身校验；每个接口的成功和主要错误情况；每个响应按规范校验；路由和规范必须一一对应。
3. **Generated TS types 生成 TS 类型:** `cd web && pnpm gen:api` (openapi-typescript, pinned) writes `web/lib/api-types.ts`;
   `web/lib/types.ts` only re-exports names from it. CI regenerates and fails on `git diff`. 前端类型由规范生成，CI 检查是否过期。

**Why 为什么:** a hand-written spec is readable and reviewable, but it rots unless something checks it; the contract test
checks the server, generated types check the client at compile time. 手写规范好读好审，但没人检查就会过时；契约测试管服务端，生成类型在编译期管前端。

### 7.4 Rate limits 限流

How do we stop someone spamming orders? A **token bucket** per key in front of the handlers. Code:
`internal/api/ratelimit.go`. 怎么防止有人狂刷下单？在处理函数前面放每个键一个的**令牌桶**。

| Route 路由 | Key 按什么分桶 | Default 默认 | Env |
|---|---|---|---|
| `POST /v1/orders` + `DELETE /v1/orders/{id}` (one shared bucket 共用一个桶) | authenticated user ID 用户 ID | 20/s, burst 40 | `ORDER_RATE_PER_SEC`, `ORDER_BURST` |
| `POST /v1/auth/register` | TCP peer IP (IPv6: its /64), trusted proxies exempt 对端 IP，IPv6 按 /64，受信任代理豁免 | 5/min, burst 5 | `REGISTER_RATE_PER_MIN`, `REGISTER_BURST` |

`0` or unset = the default; a negative or non-integer value stops startup. Over the limit: **429 `RATE_LIMITED`** in the
normal error body plus `Retry-After` (whole seconds, rounded up, ≥ 1). 0 或不设 = 默认值；负数或非整数启动失败。超限回 429 并带 Retry-After。

- **The bucket 桶:** holds at most `burst` tokens and refills at `rate` per second, computed lazily on each call from the
  time since the last one: `tokens = min(burst, tokens + elapsed × rate)`. A request takes one token; empty → 429 with
  `Retry-After = ceil((1 − tokens) / rate)`. So a client can send `burst` requests at once, then `rate` per second.
  桶最多 burst 个令牌，每秒补 rate 个（每次调用时按时间差算），一个请求拿一个；空了就 429。
- **Allow, not Wait 用 Allow 不用 Wait:** we answer at once instead of parking the request until a token arrives; waiting
  would keep a spammer's goroutines and sockets alive on our server. 立刻回答，不让请求排队等令牌。
- **Hand-written, not `golang.org/x/time/rate` 自己写:** a few lines of arithmetic, no new dependency, an injectable clock
  for exact tests, and `Retry-After` falls out of the same formula. `x/time/rate` would be equally correct
  (`Allow()` / `Reserve().Delay()`). 几行算术，不加依赖，时钟可注入。
- **Before everything else 在一切之前:** the limiter is route middleware after auth and before the handler, so a limited
  request does no idempotency lookup, no hold and no insert; it does **not** consume its Idempotency-Key, and the same key
  works after `Retry-After`. Only the auth lookup (one indexed `SELECT`) has run. 被限流的请求不查幂等键、不冻结、不写库，
  也不占用它的幂等键；只跑过鉴权查询。
- **Per user, not per IP, for orders 下单按用户:** the API key is the identity we trust; users behind one NAT or our Next
  proxy are not lumped together, and one user can't escape the limit by changing IP. Place and cancel share a bucket so a
  place/cancel loop is limited as a whole. 按用户：同一 NAT 或代理后的用户不会被算在一起，换 IP 也逃不掉；下单撤单共用一个桶。
- **Register per client IP 注册按客户端 IP:** there is no user yet. Same peer classification as the stream cap (§7.2): the
  TCP peer, never `X-Forwarded-For`; unparsable peers share one limited bucket. IPv6 peers are keyed by their **/64**: a
  host is usually given a whole /64 (2^64 addresses), so per-address buckets would give it endless fresh ones.
  注册还没有用户，按 TCP 对端 IP；IPv6 按 /64，否则一台主机能换出无数个新桶。
- **Honest limitation 坦白的限制:** behind our Next proxy every browser has the proxy's IP, so the proxy (listed in
  `TRUSTED_PROXIES`, as compose and the Playwright config do) is exempt and browsers registering through it have **no
  per-client register limit**. Per-client limits on unauthenticated routes belong at the edge in production (reverse
  proxy / CDN / WAF). Direct clients (curl, scripts on the API port) are fully limited. 经 Next 代理注册没有按客户端的限制；
  生产环境放在边缘做。直连接口的客户端完全受限。
- **Memory 内存:** buckets live in a map behind one mutex plus an LRU list (most recently used in front). A janitor goroutine
  (started in `main`, stopped on shutdown) deletes buckets idle for 10 min, or longer if a bucket takes longer to refill.
  At most 100,000 buckets per limiter (~15 MB). The order and register limiters have separate maps and caps, so a register
  flood can't touch order buckets. 一把锁加 LRU 链表；闲置 10 分钟由清理 goroutine 删除；每个限流器最多 10 万个桶；下单和注册各自独立。
- **When there is no room 没有空位时** (security review 12-22, three rounds): the easy answers are wrong. Refusing every
  new key (fail closed) lets one source that can mint keys lock every new honest client out — a global DoS. Evicting
  any old bucket lets a client churn keys until its own **empty** bucket is evicted and come back with a full one — a
  bypass. One shared overflow bucket can be drained by one attacker. What we do:
  1. **Per-network cap 每网段上限:** in the register limiter one IPv4 /24 or IPv6 /48 holds at most 256 buckets, so a single
     source can't fill the map. 单个来源填不满 map。
  2. **Evict only refilled buckets 只挪已补满的桶:** when the map is full, the least recently used bucket is evicted only if it
     **would be full by now** (`tokens + elapsed × rate ≥ burst`); a new bucket starts full, so that grants nothing (O(1):
     only the LRU end is checked). 新桶从满开始，所以不多给令牌。
  3. **Overflow lanes 溢出通道:** otherwise the key uses one of **64 overflow buckets**, each with a single client's limit,
     picked by a keyed hash (`hash/maphash`, random seed per process) of its network (user ID for orders), so attackers
     can't aim at a lane and an honest newcomer rarely shares one with them. Existing keys keep their own buckets.
     Logged at most once a minute. 其余的键进 64 条溢出通道之一（带随机密钥的哈希选通道，每条一个客户端的限额）；已有的键不受影响。

  Nobody ever gets more than the configured rate from their own bucket (no bypass), and memory stays bounded.
  **Residual trade-off 剩下的代价:** an attacker spread over many networks can fill the map and keep the overflow lanes
  busy, so **new** clients may see 429s until the janitor frees room; clients that already have a bucket are unaffected.
  Production would add limits at the edge (CDN/WAF) and a shared store. 分布在很多网段的攻击者仍能让**新**客户端收到 429，
  直到清理腾出空位；已有桶的客户端不受影响。生产环境要在边缘加限流并用共享存储。
- **Single instance 单实例:** the buckets are in this process's memory. With N API instances behind a load balancer each
  has its own buckets, so a user could get up to N × the limit. Then the state moves to a shared store (Redis with one
  atomic Lua script per request) or the limit moves to the gateway. 多实例时用户最多拿到 N 倍；那时把状态放进 Redis 或交给网关。
- **Load tests 压测:** k6 (`loadtest/orders.js`) registers 200 users from one address and loops without pausing, so the
  benchmark server is started with the limits raised (`ORDER_RATE_PER_SEC=100000 ORDER_BURST=100000 REGISTER_BURST=1000`):
  the benchmark measures the engine and ledger, not the limiter. `make e2e` and Playwright pass with the default limits.
  压测服务端调大限额；e2e 和 Playwright 用默认限额照样通过。

---

## 8. Concurrency model 并发模型

| Goroutine | Count | Shares state via 怎么共享状态 |
|---|---|---|
| Hertz handlers | many 很多 | MySQL row locks + channels to engine 行锁 + 通道 |
| engine | 1 | owns Book; nobody else touches it 独占订单簿 |
| settler | 1 | reads engine events in order 按顺序读事件 |

Channels are buffered (e.g. 4096). If the engine command channel is full, the API returns 503 `BUSY` instead of blocking forever (backpressure). 通道满了就返回 503，而不是无限等待（背压）。
Because the hold is already committed at that point, the API immediately calls `ReleaseHold` with `Reason: "rejected"` (status → `rejected`). This is safe because a failed non-blocking send means the engine never saw the order. 此时冻结已经提交，所以接口马上以 rejected 原因解冻、订单标为 rejected；非阻塞发送失败说明引擎根本没收到这张单，所以直接解冻是安全的。
Settlement failure: retry with backoff (operations are idempotent); never skip an event. A failed batch falls back to one event per transaction first (§6.4). 结算失败就退避重试，因为操作幂等；绝不跳过事件。批次失败先退回一个事件一个事务（§6.4）。
Graceful shutdown: stop HTTP → close engine input → drain settler → close DB. 优雅关闭顺序。

---

## 9. Failure cases 故障情况

| Crash point 崩在哪 | What's in DB 库里的状态 | After restart 重启后 | Money correct? 钱对吗 |
|---|---|---|---|
| Before PlaceOrder commit 下单提交前 | nothing 无 | client retries with same key 客户端用同一键重试 | ✓ |
| After commit, before engine got it 提交后、引擎收到前 | order `new`, funds held | recovery loads it into book 恢复时放回订单簿 | ✓ |
| Engine matched, settler not yet 撮合了、还没结算 | order still open, funds held | order rebuilt and may match again; that unsettled trade "never happened" 订单重建，可能重新撮合；那笔没结算的成交等于没发生 | ✓ (no money moved 钱没动过) |
| Cancel in engine, before settler release 引擎撤了、还没解冻 | order open | order back in book; API never said "cancelled", client retries 订单回到订单簿；接口没返回成功，客户端重试 | ✓ |

**Known trade-off 已知取舍:** a trade the user may have *seen* in the book can disappear on crash. A WAL (SPEC §7) fixes this; it's in "Next steps". 用户在订单簿上看到过的成交，崩溃后可能消失。WAL 能解决，放进「下一步」。

**MySQL unreachable while the API runs 接口运行时 MySQL 连不上:** `GET /healthz` answers 503 `DB_UNAVAILABLE` (§7.1), so the compose healthcheck fails; after 30 failures in a row (`retries: 30`, `interval: 2s` in `deploy/docker-compose.yml`) the `api` container shows as unhealthy. `GET /healthz` 回 503 `DB_UNAVAILABLE`，compose 健康检查失败；连续失败 30 次（`retries: 30`、`interval: 2s`）后 `api` 容器显示为 unhealthy。

---

## 10. Frontend 前端

- Next.js (App Router) + TypeScript + TanStack Query. One route `app/trade/page.tsx`, client components. 一个路由，客户端组件。
- `next.config` rewrites `/api/:path*` → `http://localhost:8080/v1/:path*` (no CORS needed in dev). 用 rewrite 代理，开发时不用处理 CORS。
- `lib/api.ts`: one `fetch` wrapper — adds `X-API-Key` from localStorage, a fresh `crypto.randomUUID()` as `Idempotency-Key` per order submit, parses the error format. 一个 fetch 封装：加 API key、每次下单生成新的幂等键、解析错误。
- Queries poll with `refetchInterval: 1000`; mutations invalidate `balances`, `orders`, `book`. 每秒轮询；下单或撤单后刷新相关数据。
- `lib/stream.ts`: one `EventSource` per tab (mounted in `app/providers.tsx`) on `/api/markets/BTC-USDT/stream` writes
  `book` events into the `["book"]` cache and merges `trades` into `["marketTrades"]` (newest first, deduped by id, max 50).
  While connected `useBook` polls every 10 s instead of 1 s; when it drops, polling takes over. No stream in mock mode.
  每个标签页一个 EventSource，直接写 TanStack 缓存；连着时订单簿 10 秒轮询一次兜底，断开时回到每秒轮询。
- API types come from `lib/api-types.ts`, generated from `docs/openapi.yaml` (§7.3). 接口类型由规范生成。
- Amounts stay strings; the "Total" in the form is a display-only preview. 金额保持字符串；表单里的合计只做预览。
- Dark theme, CSS modules, no UI library. Banner always visible. 深色主题，不用 UI 库，提示条一直显示。
- Panels: order book (cumulative depth bars; a price is a button that fills the form, ask → Buy, bid → Sell, with side and price lifted into the page), place order (inline tick/lot/range checks; an insufficient-balance warning that doesn't block, the server decides), balances, Market Trades (`GET /markets/BTC-USDT/trades`, cached as `MarketTrade[]` under `["marketTrades"]`, green/red by tick, empty state on any error), my open orders, my trades. Results of register/faucet/place/cancel are toasts; first loads show skeletons; one column below 700 px. 面板：订单簿（累计深度条，点价格填单）、下单（行内校验，余额不足只警告）、余额、最新成交、我的挂单、我的成交；操作结果用提示条，首次加载显示骨架屏，700 px 以下一栏。
- Tests: Vitest for `lib/` helpers (`pnpm test`); Playwright against the real API + MySQL (`pnpm test:e2e`, starts both servers itself). 测试：`lib/` 用 Vitest，浏览器测试用 Playwright 对真实接口跑。

---

## 11. Local dev 本地开发

| Thing | Value |
|---|---|
| MySQL | `mysql:8.0` (cached), host **3307**, DBs `arena` + `arena_test` |
| API | `127.0.0.1:8080` (`HTTP_ADDR`; loopback only, the container uses `:8080`) · Web `:3000` |
| Env (`.env.example`) | `DB_DSN`, `TEST_DB_DSN`, `HTTP_ADDR`, `ADMIN_KEY`, `TRUSTED_PROXIES` (§7.2), `ORDER_RATE_PER_SEC`, `ORDER_BURST`, `REGISTER_RATE_PER_MIN`, `REGISTER_BURST` (§7.4) |

```makefile
make up        # start MySQL 启动 MySQL
make migrate   # create tables in arena + arena_test 建表
make run       # go run ./cmd/exchange
make web       # cd web && pnpm dev
make test      # go test ./... -race -count=1
make lint      # gofmt -l + go vet
make recon     # go run ./cmd/recon — print reconciliation 打印对账结果
make loadtest  # k6 run loadtest/orders.js
make demo      # MySQL + API + web in Docker (compose profile `full`) 一条命令跑整套
```

`make demo` builds `Dockerfile` (API) and `web/Dockerfile` (Next.js `output: "standalone"`; the `/api` rewrite
target `http://api:8080` is a build argument because Next bakes rewrites in at build time). On an empty MySQL
volume, `migrations/` is applied through `/docker-entrypoint-initdb.d`. CI (`.github/workflows/ci.yml`) runs
gofmt, vet, `go test -race`, e2e, web lint + build and the image build.
`make demo` 构建 API 和 web 两个镜像（web 的 `/api` 代理目标是构建参数，因为 Next 在构建时写死 rewrites）；空数据卷首次启动时自动建表。CI 跑格式、vet、测试、e2e、前端 lint 和构建、镜像构建。

---

## 12. Testing 测试

| Layer 层 | Tests 测试 | Needs MySQL? |
|---|---|---|
| `pkg/money` | parse/format table tests (`"1.000001"`→`1000001`, `"1.0000001"`→error) | no |
| `engine` | priority, partial fill, cancel, STP, determinism (same cmds → same trades), property test (book never crossed; filled ≤ qty) over random sequences | no |
| `ledger` | concurrent holds (50 / 100 → exactly 50), idempotent repeat, settle worked example (§3.3c) exact numbers, release, faucet once/day, **recon clean after 1,000 random trades across 100 accounts**; `SettleBatch`: mixed batch in order, duplicates inside/across batches, one bad event rolls back all, batches beside concurrent orders without deadlock | yes (`arena_test`) |
| `settler` | retry in order, cancel reply once, `SETTLER_STUCK`; batching: queued events form one batch, cap at `MaxBatch`, lone event not batched, failed batch falls back one by one, stuck event blocks the rest — with a fake ledger. Plus one run through the **real engine + MySQL**: replies only after commit, open orders == engine book, recon ok | fake: no · integration: yes |
| `api` | one happy path per endpoint + each error code + missing Idempotency-Key; **contract test** against openapi.yaml (§7.3); stream hub and handler: changes, slow client, limits, trusted proxies, disconnect, lifetime, write deadline, shutdown; rate limiter: burst, refill (fake clock), per-key isolation, idle eviction, full map (overflow, no refill by churn), IPv6 /64, 41st order → 429 with no rows or holds, register limit, trusted-proxy exemption | yes (limiter unit tests: no) |
| e2e | `scripts/e2e.sh`: register 2 users → faucet → cross orders → check balances → recon ok | yes |
| web | Vitest: format/validate/depth/tick helpers · Playwright: hold → cancel, form validation, two users crossing (click-to-fill), 375 px layout | browser tests: yes |
| load | k6 `orders.js`, 200 VUs × 60s | yes |

Ledger/API tests truncate tables between tests and skip with a clear message if MySQL is down. 测试之间清表；MySQL 没起就跳过并说明原因。

---

## 13. Interview questions this design answers 面试会问的问题

1. **"How do you prevent double-spend under concurrency?" 并发下怎么防止重复花钱？** — conditional `UPDATE … WHERE available >= ?` takes a row lock and checks atomically; proven by the 100-goroutine test. 条件更新加行锁、原子检查；用 100 个 goroutine 的测试证明。
2. **"Client retries a POST — do they buy twice?" 客户端重试会买两次吗？** — no: namespaced idempotency key, UNIQUE index, duplicate returns the original order. 不会：带命名空间的幂等键加唯一索引，重复请求返回原订单。
3. **"Why integers?" 为什么用整数？** — §2. Floats can't represent 0.1; ticks × lots is exact and can't overflow. 浮点数表示不了 0.1；档数乘手数精确且不会溢出。
4. **"Where does money come from in double-entry?" 复式记账里钱从哪来？** — the genesis account (§3.1).
5. **"Why no locks in the matching engine?" 撮合引擎为什么不用锁？** — single-writer goroutine (§5).
6. **"What if it crashes mid-trade?" 成交到一半崩了怎么办？** — §9 table; DB is the source of truth; WAL is the next step. 看第 9 节；数据库是唯一可信来源；WAL 是下一步。
7. **"How do you know the books balance?" 怎么知道账是平的？** — recon's five checks (§3.7), run after every test. 对账的五项检查，每次测试后都跑。
8. **"How do you avoid deadlocks?" 怎么避免死锁？** — lock rows in ascending account_id (§3.6). 按 account_id 从小到大加锁。
9. **"Why one process, not microservices?" 为什么不拆微服务？** — §1 Why; show the SPEC diagram as the evolution path. 看第 1 节；SPEC 里的架构图就是以后的演进方向。
10. **"Your load test showed 73% BUSY. How did you find and fix the bottleneck?" 压测 73% BUSY，你怎么找到并解决瓶颈？** — the trades table grew ~130/s while the event channel stayed full → the single settler. Group commit (§6.4) helped less than expected; timing one statement showed round trips (two per statement with server-side prepare), not fsync, dominated. Fix: batch transactions + `InterpolateParams` + reuse the batch's locked accounts. Proven with k6 before/after and recon ok. 成交表每秒只涨约 130 而事件通道一直是满的 → 单个结算 goroutine。组提交效果低于预期；单条语句计时显示成本在往返而不是刷盘。修复：批量事务 + 客户端插值 + 复用批次已锁的账户；用 k6 前后对比和对账证明。
11. **"Does batching break ordering or idempotency?" 批量会破坏顺序或幂等吗？** — no: one goroutine applies the drained slice in channel order; every event keeps its own journal key, so a duplicate inside a batch or a replayed batch is a no-op (§6.4 table). 不会：一个 goroutine 按通道顺序执行；每个事件保留自己的 journal 键，批内重复或整批重放都是空操作。
12. **"One bad trade in a batch of 256 — what happens to the other 255?" 256 个里有一个坏成交，其他 255 个怎么办？** — the batch rolls back, nothing is answered, and the same events are re-applied one per transaction: good ones commit, the bad one is retried and alerts (`SETTLER_STUCK`) as before, later ones wait. Nothing is lost or skipped. 整批回滚、不回复任何人，然后逐个事务重做：好的提交，坏的照旧重试并报警，后面的等着。没有丢失、没有跳过。
13. **"Why not flush a batch every 10 ms with a timer?" 为什么不用定时器每 10 ms 刷一批？** — a timer adds latency when traffic is low and buys nothing when it is high: under load the channel is already full, so a non-blocking drain gets full batches for free; when idle a lone event goes straight through the old path. 定时器在流量低时白白增加延迟，流量高时也没有好处：负载下通道本来就是满的，不阻塞地取就能拿到满批；空闲时单个事件直接走原路径。
14. **"Why SSE and not WebSocket or polling?" 为什么用 SSE？** — data flows one way (server → browser); SSE is plain HTTP, passes
    our Next proxy unchanged and `EventSource` reconnects by itself. WebSocket adds an upgrade and hand-written reconnects for
    no gain; polling costs N requests a second for N viewers (§7.2). 单向数据；SSE 就是普通 HTTP，自带重连。
15. **"1,000 viewers — how many engine snapshots?" 一千人看要多少次快照？** — five a second in total: one hub polls and fans out to
    buffered channels; each change is encoded once (§7.2). 总共每秒 5 次。
16. **"What happens to a slow client?" 慢客户端怎么办？** — its buffer fills and the hub drops it instead of waiting or skipping;
    EventSource reconnects with the full state. Its slot counts until its handler returns (§7.2). 断开它，浏览器重连拿完整状态。
17. **"The stream is public — can someone exhaust it?" 推送公开，会被耗尽吗？** — 1,000 total, 5 per TCP peer IP (X-Forwarded-For is
    never read: Next passes the browser's own value through), 10 s write deadline, 30 min lifetime, disconnects noticed at
    once. Honest limit: the Next proxy is exempt from the per-IP cap, so behind it only the global cap holds; per-user
    limits belong at the edge (§7.2). 有总数、每 IP（按 TCP 对端，不读转发头）、写超时、寿命限制；Next 代理被豁免每 IP 限制，按用户的限制应放在边缘。
18. **"How do you know the docs match the code?" 怎么保证文档和代码一致？** — the contract test validates every real response against
    openapi.yaml and checks routes ↔ spec both ways; frontend types are generated from the same file and CI fails if they're
    stale (§7.3). 契约测试校验真实响应；前端类型由同一份规范生成。
19. **"How do you stop someone spamming orders?" 怎么防止有人狂刷下单？** — a token bucket per user on place + cancel (20/s, burst
    40): 429 `RATE_LIMITED` with `Retry-After`, answered before the handler, so no hold, no row, no idempotency key used (§7.4).
    每个用户一个令牌桶，在处理函数之前回 429，不冻结、不写库、不占幂等键。
20. **"Token bucket vs fixed window vs sliding window?" 令牌桶、固定窗口、滑动窗口怎么选？** — a fixed window ("20 per calendar
    second") lets 2× through at a window edge (20 at 0.99 s + 20 at 1.01 s); a sliding-window log is exact but stores every
    timestamp; a sliding-window counter approximates it with two counters. A token bucket stores two numbers per key, allows a
    controlled burst, then a steady rate, and gives `Retry-After` from one formula. 固定窗口在边界能放过两倍；滑动窗口日志精确但要存
    每个时间戳；令牌桶每个键两个数，允许可控的突发，再稳定限速。
21. **"Why limit before idempotency handling?" 为什么在幂等处理之前限流？** — a limited request must have no effect: had it stored
    its key, the retry would replay a refusal instead of placing the order. Being first also makes refusing cheap: no
    transaction, no lock. 被限流的请求必须毫无影响；放在最前面拒绝也最便宜。
22. **"Why per user and not per IP?" 为什么按用户不按 IP？** — the API key is the identity; IPs are shared (NAT, our proxy) and
    cheap to change. Register has no user yet, so it is per IP (IPv6 by /64), with the proxy caveat of §7.4. API key 才是身份。
23. **"An attacker makes millions of keys — what happens to memory?" 攻击者造出几百万个键，内存怎么办？** — capped at 100,000 buckets,
    256 per /24 or /48; when full, only an already-refilled LRU bucket is evicted, else new keys share 64 hashed overflow lanes:
    bounded memory, no lockout of existing users, no free refill by churning keys; new clients can still be slowed by a
    distributed flood (§7.4). 有上限；满了只挪已补满的桶，否则新键进哈希选出的溢出通道；分布式洪水仍会拖慢新客户端。
24. **"What changes with several API instances?" 多个实例时怎么办？** — in-memory buckets would give N × the limit; move the
    bucket into Redis (one atomic Lua script per request) or into the API gateway. 内存桶会变成 N 倍；放进 Redis 或网关。
