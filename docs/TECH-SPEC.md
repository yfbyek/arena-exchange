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
 Browser (Next.js /trade, polls every 1s 每秒轮询)
        │  REST JSON  /api/* ──(Next dev proxy 开发代理)──► :8080/v1/*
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
 │  settler goroutine ──► ledger.SettleTrade / ledger.ReleaseHold (tx)                                │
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
API ──PlaceCmd──► engine ──TradeEvent(s)──► settler ──► ledger.SettleTrade (tx each)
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

---

## 7. API 接口

Base `http://localhost:8080/v1`. Auth header `X-API-Key` (except register, book, docs). Mutations need `Idempotency-Key` where noted.

| Method | Path | Body / query | 200/201 response |
|---|---|---|---|
| POST | `/auth/register` | `{"email":"a@x.io"}` | **201** `{"user_id":"1","api_key":"ak_…"}` (shown once 只显示一次) |
| POST | `/faucet` | — (no Idempotency-Key: the daily key is built server-side 不需要幂等键，服务端按日期生成) | **200** `{"balances":[…]}` |
| GET | `/balances` | — | `[{"asset":"USDT","available":"10000.000000","held":"0.000000"}, …]` |
| POST | `/orders` | `{"side":"buy","price":"50000.00","qty":"0.5000","client_order_id":"opt"}` + `Idempotency-Key` | `{"id":"…","status":"new",…}` |
| DELETE | `/orders/{id}` | — | `{"id":"…","status":"cancelled"}` |
| GET | `/orders?status=open` | — | `[order…]` |
| GET | `/trades/mine?limit=50` | — | `[{"id","side","price","qty","fee","created_at"}…]` |
| GET | `/markets/BTC-USDT/book?depth=10` | — | `{"bids":[["50000.00","0.5000"]],"asks":[…]}` |
| GET | `/admin/reconciliation` | header `X-Admin-Key` | `{"ok":true,"mismatches":[]}` |
| GET | `/docs` | — | `openapi.yaml` (hand-written) |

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
| `BUSY` | 503 | engine queue full, retry later (§8) 引擎队列满，稍后重试 |
| `TIMEOUT` | 504 | engine/settler didn't answer in time (cancel 5s, book 2s) 超时 |
| `INTERNAL` | 500 | anything else (logged with request_id) 其他，按 request_id 查日志 |

Middleware order 中间件顺序: request ID → access log (redacts `X-API-Key`, `X-Admin-Key`; no bodies on `/auth/*`) → auth → handler.

---

## 8. Concurrency model 并发模型

| Goroutine | Count | Shares state via 怎么共享状态 |
|---|---|---|
| Hertz handlers | many 很多 | MySQL row locks + channels to engine 行锁 + 通道 |
| engine | 1 | owns Book; nobody else touches it 独占订单簿 |
| settler | 1 | reads engine events in order 按顺序读事件 |

Channels are buffered (e.g. 4096). If the engine command channel is full, the API returns 503 `BUSY` instead of blocking forever (backpressure). 通道满了就返回 503，而不是无限等待（背压）。
Because the hold is already committed at that point, the API immediately calls `ReleaseHold` with `Reason: "rejected"` (status → `rejected`). This is safe because a failed non-blocking send means the engine never saw the order. 此时冻结已经提交，所以接口马上以 rejected 原因解冻、订单标为 rejected；非阻塞发送失败说明引擎根本没收到这张单，所以直接解冻是安全的。
Settlement failure: retry with backoff (operations are idempotent); never skip an event. 结算失败就退避重试，因为操作幂等；绝不跳过事件。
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

---

## 10. Frontend 前端

- Next.js (App Router) + TypeScript + TanStack Query. One route `app/trade/page.tsx`, client components. 一个路由，客户端组件。
- `next.config` rewrites `/api/:path*` → `http://localhost:8080/v1/:path*` (no CORS needed in dev). 用 rewrite 代理，开发时不用处理 CORS。
- `lib/api.ts`: one `fetch` wrapper — adds `X-API-Key` from localStorage, a fresh `crypto.randomUUID()` as `Idempotency-Key` per order submit, parses the error format. 一个 fetch 封装：加 API key、每次下单生成新的幂等键、解析错误。
- Queries poll with `refetchInterval: 1000`; mutations invalidate `balances`, `orders`, `book`. 每秒轮询；下单或撤单后刷新相关数据。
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
| Env (`.env.example`) | `DB_DSN`, `TEST_DB_DSN`, `HTTP_ADDR`, `ADMIN_KEY` |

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
| `ledger` | concurrent holds (50 / 100 → exactly 50), idempotent repeat, settle worked example (§3.3c) exact numbers, release, faucet once/day, **recon clean after 1,000 random trades across 100 accounts** | yes (`arena_test`) |
| `api` | one happy path per endpoint + each error code + missing Idempotency-Key | yes |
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
