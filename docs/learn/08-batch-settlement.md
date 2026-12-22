# 08 · Batch settlement: group commit, round trips and draining a channel · 批量结算：组提交、往返次数和取空通道

> **Prereqs 前置：** chapter 02 (transactions, row locks), chapter 03 (goroutines, channels, `select`), chapter 06 (reading a k6 summary). The design is TECH-SPEC §6.4; the numbers are in `docs/bench-k6.txt`.
> 先读第 02 章（事务、行锁）、第 03 章（goroutine、channel、`select`）、第 06 章（看 k6 汇总）。设计见 TECH-SPEC §6.4，数字见 `docs/bench-k6.txt`。
>
> This chapter tells one story you can repeat in an interview: **found the bottleneck, fixed it, proved it** — including the part where the first fix helped less than expected.
> 本章讲一个面试时可以复述的故事：**找到瓶颈、修好它、证明它**——包括第一版修复效果不如预期的那一段。

---

## 1. The problem: the slowest stage sets the pace 问题：最慢的一环决定整体速度

Our exchange is a pipeline: HTTP handlers → engine goroutine → settler goroutine → MySQL. Each arrow is a buffered channel (4096). A pipeline runs at the speed of its slowest stage; the buffers in front of that stage fill up, and then everything behind it waits. Here the slow stage was the settler: it committed **one MySQL transaction per trade** and managed ~120–140 trades/s. With crossing orders the engine produced trades faster, so the event channel filled, the engine blocked on `emit`, its command channel filled, and `TrySubmit` failed: the API answered 503 `BUSY` for 73% of orders. That is backpressure working as designed (no request hangs forever) — but the capacity was too low.

我们的交易所是一条流水线：HTTP 处理函数 → 引擎 goroutine → 结算 goroutine → MySQL。每个箭头是一条带缓冲的通道（4096）。流水线的速度等于最慢那一环；它前面的缓冲会被填满，然后后面的所有环节都要等。这里最慢的是结算：它**每笔成交提交一个 MySQL 事务**，每秒只能处理约 120–140 笔。订单交叉时引擎产生成交更快，于是事件通道满了，引擎卡在 `emit` 上，它的命令通道也满了，`TrySubmit` 失败：接口对 73% 的下单回了 503 `BUSY`。这是背压按设计在工作（没有请求无限挂起）——只是容量太低。

Node.js analogy: a `stream.Writable` whose `_write` awaits one database insert per chunk. `highWaterMark` fills, `write()` returns `false`, and the producer must stop. Speeding up the consumer is the only real fix; a bigger buffer only delays the moment it fills.

Node.js 类比：一个 `stream.Writable`，它的 `_write` 每个 chunk 都 await 一次数据库插入。`highWaterMark` 被填满，`write()` 返回 `false`，生产者只能停下。真正的办法只有加快消费者；缓冲加大只是推迟它被填满的时间。

---

## 2. Why one transaction per event is expensive: COMMIT means fsync 为什么一个事件一个事务很贵：提交就是刷盘

A committed transaction must survive a power cut (the D in ACID). With `innodb_flush_log_at_trx_commit=1` (the safe default we use), InnoDB writes the transaction's redo log and calls **fsync** before COMMIT returns: it waits until the disk says the bytes are really stored. `sync_binlog=1` adds a second flush for the binary log. A flush costs about the same whether it carries one trade or 256, so the per-commit cost is mostly fixed.

提交了的事务必须在断电后还在（ACID 里的 D）。`innodb_flush_log_at_trx_commit=1`（我们用的安全默认值）时，InnoDB 在 COMMIT 返回前写 redo log 并调用 **fsync**：等磁盘确认数据真的存下了。`sync_binlog=1` 还会给二进制日志再刷一次。刷一次盘的成本，带一笔成交和带 256 笔差不多，所以每次提交的成本基本是固定的。

**Group commit** = put many small writes in one transaction and pay that fixed cost once. You know it from Node even if not by name: `fs.appendFileSync` + `fsync` per log line is slow; collecting lines and writing them together is fast. Kafka producers batch for the same reason, and MySQL itself already groups the fsyncs of transactions that commit at the same moment.

**组提交** = 把很多小写入放进一个事务，只付一次固定成本。即使不知道这个名字，你在 Node 里也见过：每行日志都 `fs.appendFileSync` 再 `fsync` 很慢；攒起来一起写很快。Kafka 生产者批量发送是同一个道理，MySQL 自己也会把同一时刻提交的事务的 fsync 合在一起。

What changes and what does not 什么变了、什么没变:

| | one tx per event 一个事件一个事务 | group commit 组提交 |
|---|---|---|
| fsyncs 刷盘次数 | one per event 每个事件一次 | one per batch 每批一次 |
| journals / keys | one per event | **still one per event** 仍然每个事件一条 |
| all-or-nothing scope 原子范围 | one event | the whole batch 整批 |
| how long a row stays locked 行锁持有多久 | one event's work | until the batch commits 直到整批提交 |
| crash before COMMIT loses 提交前崩溃丢失 | one event's settlement | the whole batch's settlement 整批的结算 |

The last two rows are the price. Section 6 measures the lock one.
最后两行就是代价。第 6 节会测量锁的那一项。

---

## 3. Measure before you believe: round trips 先测再信：往返次数

The first version only batched the commit. The trades/s went up — but far less than hoped. So we timed single statements on one connection (Go program, docker MySQL on the same machine):

第一版只合并了提交。每秒成交数涨了——但远低于预期。于是我们在一个连接上给单条语句计时（Go 程序，同一台机器上的 docker MySQL）：

| | time 耗时 |
|---|---|
| `SELECT 1` (one round trip 一次往返) | ~85 µs |
| `SELECT ?` with an argument (driver default) 带参数（驱动默认） | ~180 µs |
| `SELECT ?` with `InterpolateParams=true` | ~85 µs |
| one small transaction: INSERT + COMMIT 一个小事务 | ~1.3–1.5 ms |

On an idle database, a trade was about 26 statements (journal, 4 account lookups, 5 locks, order check, 6 balance updates + entry inserts, trade row, 2 order updates, outbox) ≈ 26 × 180 µs ≈ **4.7 ms**, plus ~1.3 ms for BEGIN/COMMIT. The commit was only ~20% of the time. The real cost was **round trips**.

一笔成交大约 26 条语句（journal、4 次查账户、5 次加锁、核对订单、6 次余额更新加分录插入、成交行、2 次订单更新、outbox）≈ 26 × 180 µs ≈ **4.7 ms**，再加约 1.3 ms 的 BEGIN/COMMIT。提交只占约 20%。真正的成本是**往返次数**。

Why 180 µs and not 85? Go's `go-sql-driver/mysql`, by default, sends a query with `?` arguments as a **server-side prepared statement**: `PREPARE` (round trip 1), `EXECUTE` (round trip 2), then a fire-and-forget close. With `InterpolateParams=true` the driver escapes the arguments itself and sends one plain query: one round trip. In Node's `mysql2` this is the difference between `connection.execute()` (prepared) and `connection.query()` (client-side escaping). It is safe for our `utf8mb4` connection; the driver refuses it for the few multibyte charsets where escaping can be tricked.

为什么是 180 µs 而不是 85？Go 的 `go-sql-driver/mysql` 默认把带 `?` 参数的查询当成**服务端预处理语句**发送：`PREPARE`（第 1 次往返）、`EXECUTE`（第 2 次往返），然后发一个不等回复的关闭。`InterpolateParams=true` 时驱动自己转义参数，发一条普通查询：一次往返。在 Node 的 `mysql2` 里，这就是 `connection.execute()`（预处理）和 `connection.query()`（客户端转义）的区别。我们的连接是 `utf8mb4`，安全；少数转义可能被绕过的多字节字符集，驱动会直接拒绝。

One trap it found 它暴露出的一个坑: the outbox payload was passed as `[]byte`. Interpolated, a `[]byte` becomes `_binary'…'`, and MySQL refuses binary-charset text for a `JSON` column (error 3144). The fix is `string(body)`. `internal/testdb` now uses the same driver mode as the server, so a test fails where production would.
outbox 的 payload 原来以 `[]byte` 传入。插值后 `[]byte` 会变成 `_binary'…'`，MySQL 不接受二进制字符集的文本写进 `JSON` 列（错误 3144）。修复是 `string(body)`。`internal/testdb` 现在和服务端用同样的驱动模式，生产会出的错测试里也会出。

The second round-trip saving is ours: inside a batch, the accounts were already looked up and locked once for the whole batch, so each trade's 4 lookups and 5 re-locks are answered from memory (`batchLocks`). ~26 → ~17 statements per trade.
第二处省往返是我们自己的代码：在批次里，账户已经为整批查过、锁过一次，所以每笔成交的 4 次查询和 5 次重复加锁直接从内存回答（`batchLocks`）。每笔约 26 → 17 条语句。

---

## 4. Draining a channel without blocking 不阻塞地取空通道

The settler must (a) wait when there is nothing to do, and (b) when it wakes up, take everything that is already waiting — but **not** wait for more. Go does this with `select` and `default`:

结算 goroutine 必须 (a) 没事做时等待，(b) 醒来后把已经在等的全部拿走——但**不**再等更多。Go 用 `select` 加 `default` 实现：

```go
ev := <-events                 // (a) blocks until one event arrives 阻塞，直到来一个事件
batch := []engine.Event{ev}
for len(batch) < MaxBatch {
    select {
    case ev, ok := <-events:   // something is queued: take it 有排队的：拿走
        if !ok { return batch } // channel closed 通道已关闭
        batch = append(batch, ev)
    default:                   // (b) nothing queued RIGHT NOW: stop, don't wait 现在没有：停，不等
        return batch
    }
}
```

A `select` with a `default` case never blocks: if no other case is ready this instant, `default` runs. Node analogy: you process a queue array synchronously — `while (queue.length && batch.length < MAX) batch.push(queue.shift())` — instead of `setTimeout(flush, 10)`.

带 `default` 的 `select` 永远不阻塞：此刻没有别的分支就绪，就执行 `default`。Node 类比：同步地处理队列数组——`while (queue.length && batch.length < MAX) batch.push(queue.shift())`——而不是 `setTimeout(flush, 10)`。

**Why no timer 为什么不用定时器.** A "flush every 10 ms" batcher adds up to 10 ms to every event when traffic is low, and gains nothing when traffic is high: under load the channel is already full, so the non-blocking drain gets full batches for free. When idle, a lone event goes through the old one-event path at once. It also cannot reorder anything: there is one goroutine, one channel, and the slice is applied in channel order.
「每 10 ms 刷一次」的批处理在流量低时给每个事件最多加 10 ms，流量高时也没有好处：负载下通道本来就是满的，不阻塞地取就能拿到满批。空闲时单个事件立刻走原来的单事件路径。它也不可能打乱顺序：只有一个 goroutine、一条通道，切片按通道顺序执行。

---

## 5. When one event in a batch is bad: SAVEPOINT or fallback 批次里有一个坏事件：SAVEPOINT 还是退回逐个

A batch is all or nothing. If event 37 of 256 is a `TRADE_MISMATCH` (a bug upstream), the transaction must not commit half a batch silently, and it must not drop event 37.

批次要么全成要么全不成。如果 256 个里的第 37 个是 `TRADE_MISMATCH`（上游 bug），事务不能悄悄提交半批，也不能丢掉第 37 个。

- **SAVEPOINT** (`SAVEPOINT e37; … ROLLBACK TO e37`) could undo just event 37 and commit the rest. But events 38–256 must not be applied before 37 anyway (never skip, never reorder), and 37 needs retry-with-backoff and an alert. 能只撤销第 37 个、提交其余的。但 38–256 本来就不能先于 37 执行（不跳过、不乱序），而 37 需要退避重试和报警。
- **Fallback (what we do) 退回逐个（我们的做法）:** roll the whole batch back, answer nobody, then apply the same 256 events **one per transaction** with the old `applyWithRetry`. Events 1–36 commit, 37 gets exactly the old handling (WARN, then `SETTLER_STUCK` from attempt 10, never skipped), 38–256 wait behind it. 整批回滚、不回复任何人，然后用原来的 `applyWithRetry` 把这 256 个事件**一个事务一个**地执行。1–36 提交，37 得到和以前完全一样的处理，38–256 排在它后面等。

Fallback reuses a path that is already tested, adds no SQL, and costs extra time only when something is already wrong.
退回逐个复用已经测试过的路径，不加 SQL，只有在已经出问题时才多花时间。

**Reply after commit 提交后才回复.** A `DELETE /v1/orders/{id}` waits on `CancelledEvent.Reply`. In a batch we send replies only after `SettleBatch` returned nil — that is, after COMMIT — in event order. A failed batch answers nobody; the fallback answers each cancel after its own commit. So "cancelled" still means "the money is back".
撤单请求在 `CancelledEvent.Reply` 上等。批次里只在 `SettleBatch` 返回 nil（也就是 COMMIT 之后）才按事件顺序回复。失败的批次不回复任何人；退回逐个时每个撤单在自己提交之后回复。所以「已撤」仍然意味着「钱已经回来了」。

---

## 6. Locks in a batch, and why bigger is not free 批次里的锁，以及为什么越大不是越好

Deadlocks need two transactions locking the same rows in opposite orders (chapter 02). Our rule (TECH-SPEC §3.6): balances rows by ascending `account_id`, then order rows by ascending `id`. A batch touches many accounts; if event 1 locked account 12 and event 2 then account 8, the batch itself would break the rule. So `lockBatch` first locks **all** of the batch's balances rows in ascending order, then all its order rows, and only then applies the events. After that the batch only re-reads rows it already holds and inserts new rows, so it never waits halfway — it cannot close a cycle.

死锁需要两个事务以相反顺序锁同样的行（第 02 章）。我们的规则（技术方案 §3.6）：余额行按 `account_id` 从小到大，然后订单行按 `id` 从小到大。一个批次会碰很多账户；如果事件 1 锁了账户 12、事件 2 再锁账户 8，批次自己就破坏了规则。所以 `lockBatch` 先按从小到大锁住批次的**全部**余额行，再锁全部订单行，然后才执行事件。之后批次只重读已持有的行、插入新行，中途不会等待——形成不了环。

The cost: those rows stay locked until COMMIT. With 200 users, a batch of 256 trades locks nearly every user's balance row, so a `PlaceOrder` arriving meanwhile waits for the whole batch. That is why accepted-order latency (p95) went **up** while BUSY went down. We tried a smaller batch: MaxBatch 64 gave 52% BUSY versus 13% at 256 (trial runs), because each batch also waits to acquire its locks behind in-flight orders — a roughly fixed cost per batch that bigger batches spread over more trades. Trade-offs like this are decided by measuring, not by intuition.

代价：这些行要到 COMMIT 才放锁。200 个用户时，一批 256 笔成交几乎锁住每个用户的余额行，这期间到来的下单要等整批做完。所以 BUSY 降了，被接受订单的延迟（p95）却**升**了。我们试过更小的批次：MaxBatch 64 时 BUSY 52%，256 时 13%（试跑），因为每批还要在进行中的下单后面等着拿锁——这是每批大致固定的成本，批次越大越能摊薄。这种取舍要靠测量决定，不能靠直觉。

---

## 7. How to read the benchmark 怎么读压测结果

Our runs (2026-12-22, `docs/bench-k6.txt`), CROSS=1, 200 VUs × 60 s, fresh DB each:

我们的运行结果（2026-12-22，`docs/bench-k6.txt`），CROSS=1，200 个 VU × 60 秒，每次新库：

| build 版本 | req/s | 503 BUSY | accepted (201) | p50 | p95 of 201s | trades/s during load | recon |
|---|---|---|---|---|---|---|---|
| before (1 tx per trade) | 1,093 | 76.4% | 16,000 | 146 ms | 212 ms | ~10 | ok |
| interpolation only 只插值 | 1,283 | 79.1% | 16,505 | 111 ms | 147 ms | ~13 | ok |
| batching only 只批量 | 694 | 17.5% | 35,933 | 96 ms | 1.29 s | ~126 | ok |
| final (both) 最终 | 1,020 | 12.0% | 55,663 | 61 ms | 758 ms | ~253 | ok |

How to read it 怎么读：

1. **req/s alone means little in a closed model** (chapter 06 §1.2). "before" has *more* req/s than "final" because a 503 is answered fast, so k6 loops faster. Always read req/s next to the error rate and the count of *accepted* orders. 封闭模型里单看 req/s 没意义：「before」的 req/s 反而更高，因为 503 回得快，k6 循环得更快。一定要和错误率、**被接受**的订单数一起看。
2. **Separate the latency of successes from all requests.** k6's `{ expected_response:true }` line is the 201s only. Here the p95 of all requests looks *better* before (414 ms) than its 201s would suggest, because thousands of quick 503s pull the percentile down. 把成功请求的延迟和全部请求分开看。k6 的 `{ expected_response:true }` 只算 201。大量快速的 503 会把全部请求的百分位拉低。
3. **Measure the thing that was slow, directly.** The API latency doesn't show settlement at all (it happens after the response). We counted rows in `trades` every 5 s: that is the settler's real throughput, and it showed the surprise — ~10/s under load, not the ~130/s it reached when idle. 直接测量那个慢的东西。接口延迟根本看不到结算（它在响应之后）。我们每 5 秒数一次 `trades` 表的行数，这才是结算的真实吞吐量，也正是它暴露了意外：负载下每秒约 10 笔，而不是空闲时的约 130 笔。
4. **Control runs tell you *why*.** Changing two things at once and seeing "it got faster" teaches nothing. The "interpolation only" and "batching only" rows show that under load the per-transaction lock wait was the main cost (only batching removes it) and that interpolation multiplies on top. 对照组告诉你**为什么**。一次改两样东西，只看到「变快了」，什么也学不到。「只插值」和「只批量」两行说明：负载下最大的成本是按事务付的锁等待（只有批量能去掉），插值在此基础上再乘一倍。
5. **Write down the price.** p95 of accepted orders went from 212 ms to 758 ms. That is real and goes in the README next to the win. A benchmark that only reports the good column is marketing. 把代价写下来。被接受订单的 p95 从 212 ms 涨到 758 ms，这是真的，要和收益一起写进 README。只报好看那一列的压测是广告。
6. **Correctness is part of the result.** Reconciliation ran after every run (8 of 8 ok). Fast and unbalanced is a failed test. 正确性也是结果的一部分。每次运行后都对账（8 次全部 ok）。快但账不平就是测试失败。
7. **Noise.** Other builds ran on the same laptop, so the CROSS=1 before/final pair was run twice (final: 55,663 and 52,727 accepted). Differences of a few percent mean nothing here; 16k → 53–56k does. 噪声：同一台笔记本上还有别的编译在跑，所以 CROSS=1 的前后对比跑了两遍。几个百分点的差别在这里没有意义；16k → 53–56k 才有意义。

---

## 8. How our code does it 我们的代码怎么做

| Where 位置 | What 做什么 |
|---|---|
| `internal/settler/settler.go:34` `const MaxBatch = 256` | the batch cap, a named constant 批次上限，具名常量 |
| `settler.go:99` `applyBatch(ctx, drain(events, ev), l, backoff)` | after one blocking receive, drain and settle 阻塞接收一个之后，取空并结算 |
| `settler.go:111–125` `drain` | `select` + `default`: take what is queued, never wait 只拿已排队的，从不等待 |
| `settler.go:146–167` `applyBatch` | 1 event → old path; many → `SettleBatch`; on error → WARN + one by one 一个走老路径；多个走批次；出错退回逐个 |
| `settler.go:153` `reply(ev)` | cancel replies only after the batch committed 提交后才回复撤单 |
| `internal/ledger/batch.go:46–47` `SettleBatch` | one batch transaction, retried once on deadlock 一个批次事务，死锁重试一次 |
| `batch.go:59` `held, err := l.lockBatch(ctx, tx, ops)` | lock every row up front, in global order 先按全局顺序锁住所有行 |
| `batch.go:77` `return tx.Commit()` | ONE commit = one fsync for the whole batch 一次提交、一次刷盘 |
| `batch.go:95–130` `batchLocks` | accounts already looked up and locked; a nil `*batchLocks` means "single event, do it yourself" 已查好并锁住的账户；nil 表示「单个事件，自己查」 |
| `batch.go:187` / `:193` | `lockAccounts` (↑account_id) then `lockOrders` (↑id) 先账户后订单 |
| `internal/ledger/settle.go:57–67`, `:76` | `SettleTrade` = BEGIN + `settleTradeTx(…, nil)` + COMMIT; the batch calls the same body 单个和批次共用同一段代码 |
| `settle.go:95` `return sameAsStored(ctx, tx, t)` | the replay check reads through the tx, so it sees a duplicate earlier in the same batch 重放检查通过 tx 读，看得见同批里前面的那份 |
| `internal/ledger/release.go:39`, `:56` | `ReleaseHold` / `releaseHoldTx`, same split 同样的拆分 |
| `cmd/exchange/main.go:180` `cfg.InterpolateParams = true` | one round trip per statement instead of two 每条语句一次往返而不是两次 |
| `internal/ledger/tx.go:193` `string(body)` | JSON column + interpolation trap JSON 列加插值的坑 |

Tests that prove each rule 证明每条规则的测试: `internal/ledger/batch_test.go` (mixed batch in order with exact numbers, duplicates inside/across batches, one bad event rolls back all, batches beside concurrent orders with no deadlock), `internal/settler/batch_test.go` (one batch, cap, lone event, fallback, stuck event, reply-before-commit check), `internal/settler/integration_test.go` (real engine + MySQL: replies after commit, open orders == engine book, recon ok).

---

## 9. Exercises 练习

1. **Batch size sweep 批次大小扫描.** Change `MaxBatch` to 16, 64, 256 and 1024, build, and run `k6 run -e CROSS=1 loadtest/orders.js` against each (fresh DB each time). Plot BUSY % and p95 against batch size. Where does p95 start to grow faster than BUSY falls? Explain both curves with section 6. 把 `MaxBatch` 改成 16、64、256、1024，分别压测（每次新库），画出 BUSY % 和 p95 随批次大小的变化。p95 从哪里开始比 BUSY 降得还快？用第 6 节解释两条曲线。
2. **Count the round trips 数往返次数.** Turn on MySQL's general log on a scratch DB (`SET GLOBAL general_log = 'ON'`), settle one trade with `SettleTrade` and then a batch of 2 with `SettleBatch`, and count the lines per trade. Then remove `cfg.InterpolateParams = true` and count again: where do the `Prepare`/`Execute` lines come from? 在临时库上打开 general log，分别用 `SettleTrade` 结算一笔、用 `SettleBatch` 结算两笔，数每笔成交的行数。再去掉 `InterpolateParams` 重数：`Prepare`/`Execute` 行从哪来？
3. **Break it on purpose 故意弄坏它.** (a) In `drain`, replace `default:` with `case <-time.After(10 * time.Millisecond):`. Do the tests still pass? What happens to a lone cancel's reply time? Write a test that would catch it. (b) In `applyBatch`, move the `reply(ev)` loop before `settleBatch`. Which test fails, and what wrong thing would a user see? (c) Delete the `lockBatch` call: which guarantee is lost, and why don't the existing tests necessarily catch it? (a) 把 `drain` 里的 `default:` 换成 10 ms 定时器：测试还能过吗？单个撤单的回复时间怎样？写一个能发现它的测试。(b) 把回复循环挪到 `settleBatch` 之前：哪个测试失败？用户会看到什么错误？(c) 删掉 `lockBatch`：失去了哪条保证？为什么现有测试不一定能发现？
