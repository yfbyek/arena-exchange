# 03 · Concurrency in the matching engine · 撮合引擎里的并发

> **Prereqs 前置：** chapter 01 (pointers, slices, errors) and your notes `go-for-nodejs-devs.md` §1–2 (what a goroutine and a channel are, "emits events"). This chapter goes from those basics to the real engine design in TECH-SPEC §5, §6, §8, and ends with the function you write yourself: `(*Book).rest`.
> 先读第 01 章（指针、切片、错误）和你的笔记 `go-for-nodejs-devs.md` 第 1–2 节（goroutine 和 channel 是什么）。本章从这些基础走到 TECH-SPEC §5、§6、§8 的真实引擎设计，最后是你亲手写的函数 `(*Book).rest`。
>
> Snippets marked *verified* were run with Go 1.26 (with `-race` where it matters). Engine code is *illustrative*: the engine lane writes the real one.
> 标 *verified* 的代码用 Go 1.26 跑过（相关处加了 `-race`）。引擎代码是示意，真实代码由引擎那条线写。

---

## 1. Goroutines vs async/await 和 async/await 的区别

**EN.** In Node, `await` gives *concurrency without parallelism*: one thread, one event loop, and your JS only yields at an `await`. Between two `await`s, nothing else of yours runs, which is why plain counters in Node never get torn. In Go, `go f()` starts a goroutine that runs **truly in parallel** on another CPU core. Code that does not block also does not "yield" in the Node sense; two goroutines can touch the same variable at the same nanosecond. There is no `async` colouring either: any function can block (on a channel, a DB call, a lock), and the runtime parks that goroutine and runs others. So in Go you write straight-line blocking code, and you get parallelism for free, but you must now think about shared memory.

**中文。** Node 里的 `await` 是「并发但不并行」：一个线程、一个事件循环，你的 JS 只在 `await` 处让出。两个 `await` 之间不会有你的其他代码插进来，所以 Node 里普通计数器从不会被写坏。Go 里 `go f()` 启动的 goroutine 会在另一个 CPU 核上**真正并行**运行。不阻塞的代码也不会像 Node 那样「让出」，两个 goroutine 可能在同一纳秒改同一个变量。Go 也没有 `async` 传染：任何函数都可以阻塞（等 channel、等数据库、等锁），运行时会把这个 goroutine 挂起去跑别的。所以 Go 里你写的是直来直去的阻塞代码，白拿并行，但必须开始考虑共享内存。

| Node | Go |
|---|---|
| `fetchX().then(...)` / `await fetchX()` | just call `fetchX()`; it blocks this goroutine only 只阻塞当前 goroutine |
| `setImmediate(() => work())` | `go work()` |
| one thread, no data races in JS | many cores, **data races possible** 可能有数据竞争 |

## 2. Channels: send blocks, close, range 通道：发送会阻塞、关闭、遍历

**EN.** `make(chan T)` is **unbuffered**: a send waits until a receiver takes the value (a hand-off). `make(chan T, 4096)` is **buffered**: sends succeed immediately until 4096 values are waiting, then block. That blocking is backpressure, the thing Node streams emulate with `highWaterMark` and `write()` returning `false`. `close(ch)` means "no more values"; receivers drain what's left, then `v, ok := <-ch` gives the zero value and `ok == false`, and `for v := range ch` ends. Only the **sender** closes, and sending on a closed channel panics.

**中文。** `make(chan T)` 是**无缓冲**的：发送要等到有人接收才返回（当面交接）。`make(chan T, 4096)` 是**有缓冲**的：前 4096 个值立即发送成功，满了再阻塞。这种阻塞就是背压，Node 流里用 `highWaterMark` 和 `write()` 返回 `false` 模拟的就是它。`close(ch)` 表示「不会再有值了」；接收方先把剩下的读完，之后 `v, ok := <-ch` 得到零值且 `ok == false`，`for v := range ch` 循环结束。只有**发送方**负责关闭，往已关闭的 channel 发送会 panic。

```go
// verified
cmds := make(chan int, 1)
close(cmds)
v, ok := <-cmds
fmt.Println(v, ok) // 0 false — receiving from a closed channel never blocks
cmds <- 1          // panic: send on closed channel
```

**EN.** Direction types document intent: `chan<- Command` can only send, `<-chan Event` can only receive. The engine exposes `Events() <-chan Event` so the settler cannot accidentally send into it or close it.

**中文。** 方向类型能表达意图：`chan<- Command` 只能发，`<-chan Event` 只能收。引擎对外暴露 `Events() <-chan Event`，结算方就不可能误往里面发送或关闭它。

## 3. `select`: wait on several things, or not at all 同时等多个，或干脆不等

**EN.** `select` is like `Promise.race` over channel operations: it runs whichever case is ready first. With a `default` case it never blocks: if no case is ready *right now*, `default` runs. That is exactly how the API applies backpressure (TECH-SPEC §8): if the engine's command channel is full, return `503 BUSY` instead of blocking the HTTP goroutine forever.

**中文。** `select` 像是作用在 channel 操作上的 `Promise.race`：哪个 case 先就绪就执行哪个。加上 `default` 就永远不阻塞：此刻没有就绪的 case 就走 `default`。接口层的背压就是这么做的（TECH-SPEC §8）：引擎命令通道满了就返回 `503 BUSY`，而不是让 HTTP goroutine 永远等下去。

```go
// verified (illustrative engine API)
var ErrBusy = errors.New("BUSY")

// Submit never blocks: a full queue means "busy", not "wait forever".
func (e *Engine) Submit(cmd Command) error {
	select {
	case e.cmds <- cmd:
		return nil
	default:
		return ErrBusy
	}
}
```

**EN.** Decided (TECH-SPEC §8): `PlaceCmd` is sent *after* the order's hold is committed (§6.1). If the non-blocking send fails with `BUSY`, the engine never saw the order, so the API immediately calls `ReleaseHold` with reason `rejected` (order status `rejected`) and returns 503. No order is left holding funds while invisible to the book.

**中文。** 已经定了（TECH-SPEC §8）：`PlaceCmd` 在冻结提交**之后**才发（§6.1）。非阻塞发送失败返回 `BUSY`，说明引擎根本没收到这张单，所以接口马上以 `rejected` 原因调用 `ReleaseHold`（订单状态变成 `rejected`），再返回 503。不会留下冻结着资金、订单簿里却看不到的订单。

## 4. Request/reply with a reply channel 用回复通道做请求-回复

**EN.** HTTP handlers can't read the book (only the engine goroutine may touch it). To ask the engine a question, the handler puts a fresh **reply channel** inside the command and waits on it. This is the Go version of returning a Promise and `await`-ing it: the reply channel is the Promise, sending into it is `resolve`.

**中文。** HTTP 处理函数不能直接读订单簿（只有引擎 goroutine 能碰它）。要问引擎问题，处理函数在命令里放一个新建的**回复通道**，然后在上面等。这就是 Go 版的「返回 Promise 再 `await`」：回复通道就是 Promise，往里发送就是 `resolve`。

```go
// verified (illustrative) — TECH-SPEC §5.2 SnapshotCmd{Depth, Reply chan BookView}
func (e *Engine) Snapshot(ctx context.Context, depth int) (BookView, error) {
	reply := make(chan BookView, 1) // buffered 1: see the leak below
	if err := e.Submit(SnapshotCmd{Depth: depth, Reply: reply}); err != nil {
		return BookView{}, err // BUSY
	}
	select {
	case v := <-reply: // like `await promise`
		return v, nil
	case <-ctx.Done(): // client went away or timeout
		return BookView{}, ctx.Err()
	}
}
```

**EN — why buffered 1.** If the handler times out and leaves, nobody will ever read `reply`. With an *unbuffered* reply channel, the engine's `c.Reply <- view` blocks forever. That is not just a leaked goroutine: it is the **single** engine goroutine, so all matching stops. With capacity 1 the send always succeeds and the value is garbage-collected.

**中文 —— 为什么缓冲为 1。** 如果处理函数超时走了，就再也没人读 `reply`。如果回复通道**无缓冲**，引擎的 `c.Reply <- view` 会永远阻塞。这不只是泄漏一个 goroutine：它是**唯一的**引擎 goroutine，整个撮合都停了。容量为 1 时发送一定成功，值之后被垃圾回收。

```go
// verified — the bug, reproduced
reply := make(chan string) // BUG: unbuffered
cmds <- SnapshotCmd{Reply: reply}
select {
case v := <-reply:
	fmt.Println(v)
case <-ctx.Done(): // 10ms timeout fires first
	fmt.Println("handler:", ctx.Err()) // handler: context deadline exceeded
}
// the engine goroutine is now stuck forever on `c.Reply <- "book"`
```

**EN — cancel is a two-hop reply.** For `CancelCmd` (§6.2) the answer can come from two places: the engine replies `NOT_FOUND` / `NOT_OPEN` itself, but for a found order the client may only get `200` after the settler has run `ReleaseHold`, so the engine forwards a reply channel inside `CancelledEvent` and the settler answers. TECH-SPEC §5.2 fixes the field types but not the exact wiring; the engine lane decides it. Same rule either way: every reply channel is buffered 1.

**中文 —— 撤单是两跳回复。** `CancelCmd`（§6.2）的回答可能来自两处：找不到或已不是挂单时引擎自己回 `NOT_FOUND` / `NOT_OPEN`；找到了的话，要等结算 goroutine 执行完 `ReleaseHold` 才能给客户端回 `200`，所以引擎把回复通道放进 `CancelledEvent` 转交给结算方回答。TECH-SPEC §5.2 定了字段类型，没定具体接法，由引擎线决定。不管怎么接，规则一样：每个回复通道缓冲都是 1。

## 5. `context.Context` vs `AbortController` 上下文和 AbortController

**EN.** `context.Context` is Go's `AbortSignal`, plus deadlines and request-scoped values. Conventions: it is the **first parameter** of anything that does I/O or may wait (`func (l *Ledger) PlaceHold(ctx context.Context, …)`), it is never stored in a struct, and you pass it down. `context.WithTimeout(parent, 2*time.Second)` ≈ `AbortSignal.timeout(2000)`; it returns a `cancel` func you must `defer cancel()` (like `controller.abort()` in a `finally`) to free its timer. `<-ctx.Done()` is a channel that closes on cancel, so it fits in `select`. `ctx.Err()` then returns `context.Canceled` or `context.DeadlineExceeded`. Hertz gives every handler a `ctx`; passing it to `QueryContext` means a disconnected client stops its SQL query (chapter 04).

**中文。** `context.Context` 就是 Go 版的 `AbortSignal`，外加截止时间和请求级的值。约定：凡是做 I/O 或可能等待的函数，它都是**第一个参数**（`func (l *Ledger) PlaceHold(ctx context.Context, …)`）；不要存进结构体里，要一层层往下传。`context.WithTimeout(parent, 2*time.Second)` 约等于 `AbortSignal.timeout(2000)`，它返回一个 `cancel` 函数，必须 `defer cancel()`（像在 `finally` 里 `controller.abort()`）来释放计时器。`<-ctx.Done()` 是一个取消时会关闭的 channel，所以能放进 `select`。之后 `ctx.Err()` 返回 `context.Canceled` 或 `context.DeadlineExceeded`。Hertz 给每个处理函数一个 `ctx`，把它传给 `QueryContext`，客户端断开时 SQL 查询也会停（见第 04 章）。

```ts
const ac = AbortSignal.timeout(20);
await fetch("/v1/markets/BTC-USDT/book", { signal: ac });
```
```go
// verified — engine never started, so nobody replies
ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
defer cancel()
_, err := eng.Snapshot(ctx, 10)
fmt.Println(errors.Is(err, context.DeadlineExceeded)) // true
```

## 6. WaitGroup, atomic, and data races 等待组、原子操作、数据竞争

**EN.** `sync.WaitGroup` is `Promise.all` for goroutines that return nothing: `Add(1)` before starting, `Done()` when finished, `Wait()` blocks until the count is zero. Go 1.25+ adds `wg.Go(func(){…})`, which does all three. `sync/atomic` gives counters that are safe to change from many goroutines (`atomic.Int64` with `Add`/`Load`). GUIDE Step 6 uses both: 100 goroutines try `PlaceHold`, an atomic counts successes, `Wait` joins them, then `require.Equal(t, int64(50), ok.Load())`.

**中文。** `sync.WaitGroup` 相当于「不需要返回值的 `Promise.all`」：启动前 `Add(1)`，结束时 `Done()`，`Wait()` 阻塞到计数归零。Go 1.25 起有 `wg.Go(func(){…})`，一步做完这三件事。`sync/atomic` 提供可以被多个 goroutine 同时修改的计数器（`atomic.Int64` 的 `Add`、`Load`）。GUIDE Step 6 两样都用了：100 个 goroutine 尝试 `PlaceHold`，原子计数器数成功次数，`Wait` 等全部结束，然后断言恰好 50。

**EN — data races.** A data race = two goroutines access the same memory at the same time and at least one writes. The result is undefined (lost updates, torn values). `ok++` on a plain `int64` from 100 goroutines is a race even though it "usually works". `go test -race` instruments memory accesses and fails the test when it sees one. `make test` always uses `-race` (TECH-SPEC §11). Note the race detector only finds races that actually *happen* during the run, so concurrency tests should really run things concurrently.

**中文 —— 数据竞争。** 数据竞争 = 两个 goroutine 同时访问同一块内存，且至少一个在写。结果没有定义（更新丢失、值被写坏）。100 个 goroutine 对普通 `int64` 做 `ok++` 就是竞争，哪怕「通常能跑对」。`go test -race` 会给内存访问插桩，发现竞争就让测试失败。`make test` 永远带 `-race`（TECH-SPEC §11）。注意竞态检测只能发现这次运行中**真正发生**的竞争，所以并发测试要真的并发去跑。

```go
// verified with go test -race
func TestRacyCounter(t *testing.T) {
	var ok int64 // shared plain int: DATA RACE
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); ok++ }()
	}
	wg.Wait()
}
// --- FAIL: TestRacyCounter … race detected during execution of test

func TestAtomicCounter(t *testing.T) {
	var ok atomic.Int64
	var wg sync.WaitGroup
	for i := range 100 {
		wg.Go(func() { // Go 1.25+: Add(1) + go + defer Done()
			if i%2 == 0 {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	// ok.Load() == 50, and -race is clean
}
```

**EN.** Three ways to share state safely, all used in this project: (1) **don't share** — one goroutine owns the data and others send it messages (engine, settler); (2) **atomic** for counters (tests); (3) **the database's row locks** across HTTP goroutines (ledger). We use no `sync.Mutex` in the engine at all.

**中文。** 安全共享状态的三种方式，本项目都用到了：(1) **不共享**：数据只归一个 goroutine，别人给它发消息（引擎、结算）；(2) 计数用 **atomic**（测试里）；(3) HTTP goroutine 之间靠**数据库行锁**（账本）。引擎里一个 `sync.Mutex` 都不用。

## 7. The engine: single writer, one ordered event channel 引擎：单一写者，一条有序事件通道

**EN.** Now the real design (TECH-SPEC §5.2, §8). One goroutine runs `Engine.Run`: it reads commands one at a time from one channel and is the **only** code that touches `Book`. Commands are different struct types behind one interface; Go's **type switch** replaces the TS discriminated union `switch (cmd.type)`.

**中文。** 现在看真实设计（TECH-SPEC §5.2、§8）。一个 goroutine 运行 `Engine.Run`：从一条 channel 里逐个读命令，它是**唯一**碰 `Book` 的代码。不同的命令是不同的结构体类型，放在同一个接口后面；Go 的**类型 switch** 替代了 TS 里按 `cmd.type` 判断的可辨识联合。

```go
// illustrative skeleton (a reduced version with Place + Snapshot only was compiled and run with -race)
type Command interface{ isCommand() } // "sealed": only this package's types have isCommand
type PlaceCmd struct{ Order *Order }
type SnapshotCmd struct {
	Depth int
	Reply chan BookView
}

func (PlaceCmd) isCommand()    {}
func (SnapshotCmd) isCommand() {}

type Engine struct {
	book   *Book
	cmds   chan Command // in: from many HTTP goroutines
	events chan Event   // out: ONE ordered channel to the settler
}

// Run is the single writer. Nothing else touches e.book.
func (e *Engine) Run() {
	defer close(e.events) // input closed → no more events → settler's range ends
	for cmd := range e.cmds {
		switch c := cmd.(type) { // c has the concrete type inside each case
		case PlaceCmd:
			e.place(c.Order) // match (TECH-SPEC §5.3), emit TradeEvents, then rest the remainder
		case CancelCmd:
			e.cancel(c) // remove from book, emit CancelledEvent
		case SnapshotCmd:
			c.Reply <- e.book.view(c.Depth)
		}
	}
}
```

```ts
// the TS shape you know
type Command = { type: "place"; order: Order } | { type: "snapshot"; depth: number; reply: (v: BookView) => void };
```

**EN — why one goroutine.** Matching is a sequence of read-modify-write steps on one shared book. With many writers you'd need a mutex around nearly everything, and the order of trades would depend on scheduling. With one writer there's no lock, no race, and the result is **deterministic**: the same commands in the same order always give the same trades, which the engine tests check (TECH-SPEC §12). Throughput comes from the engine never waiting for I/O: no DB, no clock, no logging inside it.

**中文 —— 为什么只要一个 goroutine。** 撮合就是对同一个订单簿的一串「读-改-写」。多个写者就得几乎处处加锁，成交顺序还取决于调度。只有一个写者就不用锁、没有竞争，结果是**确定的**：同样的命令按同样的顺序，永远得到同样的成交，引擎测试就检查这一点（TECH-SPEC §12）。吞吐量来自引擎从不等 I/O：里面没有数据库、没有时钟、不打日志。

**EN — why ONE event channel to the settler.** `TradeEvent` and `CancelledEvent` travel on the same channel. Suppose order #7 partially fills and is then cancelled. The engine emits `Trade(#7)` then `Cancelled(#7)`. On one channel, the settler is guaranteed to settle the trade (consuming part of #7's hold) *before* releasing the remainder. If they were two channels, the settler could read the cancel first and release the whole hold, and then the trade would try to spend money that is no longer held. A Go channel is FIFO for a single sender, so one channel = one global order.

**中文 —— 为什么给结算只用一条事件通道。** `TradeEvent` 和 `CancelledEvent` 走同一条 channel。假设订单 #7 部分成交后被撤。引擎先发 `Trade(#7)` 再发 `Cancelled(#7)`。一条通道时，结算方一定先结算成交（用掉 #7 的一部分冻结），再释放剩余部分。如果是两条通道，结算方可能先读到撤单、把全部冻结退回，之后成交要花的钱已经不在冻结里了。单个发送者的 Go channel 是先进先出的，所以一条通道 = 一个全局顺序。

**EN — the settler.** It ranges over events and applies each in its own DB transaction. On failure it **retries with backoff and never skips** (§8): the ledger operations are idempotent (`trade:<id>`, `release:<order_id>`, TECH-SPEC §3.5), so retrying a half-done operation is safe, while skipping one would break the order guarantee above.

**中文 —— 结算 goroutine。** 它遍历事件，每个事件一个数据库事务。失败就**退避重试，绝不跳过**（§8）：账本操作是幂等的（`trade:<id>`、`release:<order_id>`，TECH-SPEC §3.5），重试做了一半的操作是安全的，而跳过会破坏上面的顺序保证。

```go
// illustrative — the shape only; ReleaseHold's body is yours (chapter 02)
func (s *Settler) Run(events <-chan engine.Event) {
	for ev := range events { // ends after the engine closes the channel
		for attempt := 0; ; attempt++ {
			if err := s.apply(ev); err == nil {
				break
			}
			time.Sleep(backoff(attempt)) // e.g. 10ms, 20ms, 40ms … capped at 1s
		}
	}
}

func (s *Settler) apply(ev engine.Event) error {
	ctx := context.Background() // settlement must not be cancelled by a client leaving
	switch e := ev.(type) {
	case engine.TradeEvent:
		return s.ledger.SettleTrade(ctx, e)
	case engine.CancelledEvent:
		if err := s.ledger.ReleaseHold(ctx /* order id, side, remaining… */); err != nil {
			return err // retried; do NOT reply yet, or a retry would reply twice
		}
		if e.Reply != nil {
			e.Reply <- nil // buffered 1: never blocks the settler
		}
	}
	return nil
}
```

**EN — graceful shutdown order (§8).** Stop HTTP → close engine input → drain settler → close DB. Each step depends on the one before: closing `cmds` while handlers can still send would panic (`send on closed channel`, see §2); the engine closes `events` only after it has processed every command; the settler finishes only after every event is settled; and it needs the DB until then.

**中文 —— 优雅关闭顺序（§8）。** 停 HTTP → 关闭引擎输入 → 等结算排空 → 关数据库。每一步都依赖前一步：处理函数还能发送时就关 `cmds` 会 panic（见第 2 节）；引擎处理完所有命令后才关闭 `events`；结算处理完所有事件才结束，在那之前它一直要用数据库。

```go
// illustrative — cmd/exchange/main.go
go eng.Run()
var settled sync.WaitGroup
settled.Go(func() { settler.Run(eng.Events()) })

h.Spin()       // blocks until SIGINT/SIGTERM, then shuts HTTP down gracefully (Hertz)
eng.Close()    // close(cmds): safe now, no handler is left to send
settled.Wait() // engine drains → closes events → settler's range ends
db.Close()
```

**EN — goroutine leaks.** A goroutine that waits forever on a channel nobody will use is a leak: memory that is never freed, like a Promise that never settles but holding a stack. Common causes: an unbuffered reply nobody reads (§4), a `range` over a channel nobody closes, a loop without a `ctx.Done()` case. Rule: for every goroutine you start, know **what makes it stop**. Here: engine stops when `cmds` closes, settler when `events` closes.

**中文 —— goroutine 泄漏。** 一个永远在等某个没人用的 channel 的 goroutine 就是泄漏：内存永远不释放，像一个永不 settle、却占着栈的 Promise。常见原因：没人读的无缓冲回复通道（第 4 节）、遍历一个没人关闭的 channel、循环里没有 `ctx.Done()` 分支。规则：每启动一个 goroutine，都要知道**它靠什么停下来**。本项目里：`cmds` 关闭时引擎停，`events` 关闭时结算停。

## 8. Price-time priority and the Book 价格时间优先与订单簿

**EN.** An exchange fills the **best price first**; among orders at the same price, the **earliest** first. Best for a buyer is the lowest ask, best for a seller is the highest bid. So the book keeps two sorted lists of price **levels**: `Bids` sorted high → low, `Asks` sorted low → high, so the best level is always index 0 on both sides. Each `Level` holds a FIFO queue of orders at one price. TECH-SPEC §5.1 defines priority as **(price, order ID)**: order IDs are time-ordered (snowflake-style), so "earliest" = "smallest ID". Using the ID rather than arrival time means live matching and restart recovery (which loads orders `ORDER BY id`, §5.4) build the **same** queue.

**中文。** 交易所先成交**最优价格**；同一价格里**最早**的先成交。对买方最优是最低的卖价，对卖方最优是最高的买价。所以订单簿维护两个排好序的**价格档**列表：`Bids` 从高到低，`Asks` 从低到高，两边的最优档永远在下标 0。每个 `Level` 是同一价格的订单先进先出队列。TECH-SPEC §5.1 定义优先级为 **(价格, 订单号)**：订单号随时间递增（类 snowflake），所以「最早」就是「订单号最小」。用订单号而不是到达时间，实时撮合和重启恢复（按 `ORDER BY id` 加载，§5.4）建出来的队列才**一样**。

```
Asks (low → high)        index 0 = best ask
  50,100.00  [#12 0.0500] [#15 0.1000]
  50,200.00  [#9  0.1200]
──────── spread ────────
Bids (high → low)        index 0 = best bid
  50,000.00  [#7 0.0100] [#11 0.2000]   ← #7 fills before #11 (smaller ID)
  49,900.00  [#3 0.3000]
```

```go
// TECH-SPEC §5.1 (prices in micro-USDT, quantities in sat)
type Order struct { ID int64; UserID int64; Side Side; Price, Remaining int64; LimitTicks int64 }
type Level struct { Price int64; Orders []*Order } // FIFO within a price
type Book  struct {
	Bids []*Level           // sorted high → low
	Asks []*Level           // sorted low → high
	byID map[int64]*Order   // O(1) lookup for cancel
}
```

**EN.** Why `[]*Level` and `[]*Order` (pointers)? The level in `Bids` and the order in `byID` must be the **same** objects: when matching reduces `maker.Remaining`, a later cancel looking the order up in `byID` must see the new value (chapter 01 §7). Why a sorted slice and not a tree? One trading pair, a few hundred levels: binary search plus a slice insert is simple and fast; a benchmark decides later (§5 Why).

**中文。** 为什么用 `[]*Level` 和 `[]*Order`（指针）？`Bids` 里的档和 `byID` 里的订单必须是**同一个**对象：撮合减少了 `maker.Remaining` 之后，撤单从 `byID` 查到的必须是新值（第 01 章第 7 节）。为什么用排序切片不用树？一个交易对、几百个价格档，二分查找加切片插入简单又够快；以后用基准测试决定（§5 的「为什么」）。

## 9. Binary search with `sort.Search` 用 sort.Search 做二分查找

**EN.** `sort.Search(n, f)` returns the **smallest index `i` in `[0, n)` for which `f(i)` is true**, assuming `f` is false for a prefix and true for the rest (monotonic). If `f` is never true it returns `n`. It doesn't tell you whether you *found* the value; you check `i < n && s[i] == target` yourself. To insert at `i` without breaking order, use `slices.Insert(s, i, v)` (it returns the new slice; reassign it, like `append`). The JS equivalent is a hand-written lower-bound loop plus `arr.splice(i, 0, v)`.

**中文。** `sort.Search(n, f)` 返回 **`[0, n)` 里使 `f(i)` 为真的最小下标 `i`**，前提是 `f` 前一段都为假、后一段都为真（单调）。如果从来不为真就返回 `n`。它不告诉你「找没找到」，要自己检查 `i < n && s[i] == target`。要在 `i` 处插入且保持有序，用 `slices.Insert(s, i, v)`（返回新切片，要像 `append` 一样重新赋值）。JS 里对应的是手写的 lower-bound 循环加 `arr.splice(i, 0, v)`。

```go
// verified — ascending ints (shaped like Asks)
prices := []int64{100, 103, 105}
i := sort.Search(len(prices), func(i int) bool { return prices[i] >= 104 })
fmt.Println(i)                                // 2
fmt.Println(i < len(prices) && prices[i] == 104) // false → not present, insert here
prices = slices.Insert(prices, i, 104)
fmt.Println(prices)                           // [100 103 104 105]

j := sort.Search(len(prices), func(i int) bool { return prices[i] >= 103 })
fmt.Println(j, prices[j] == 103)              // 1 true → existing element
k := sort.Search(len(prices), func(i int) bool { return prices[i] >= 999 })
fmt.Println(k)                                // 4 == len → goes at the end
```

## 10. Your task: `(*Book).rest(o *Order)` 你的任务

**EN.** `rest` puts an order that did **not** fully match into the book. The engine calls it after matching (§5.3) and recovery calls it for every open order (§5.4). It does **not** match, does not emit events, and does not change `Remaining`. Deadline: Day 2 12:00 (PRD §8).

**中文。** `rest` 把**没有完全成交**的订单放进订单簿。引擎在撮合之后调用它（§5.3），启动恢复时对每个挂单调用它（§5.4）。它**不**撮合、不发事件、不改 `Remaining`。截止时间：第二天 12:00（PRD §8）。

**Hints 提示**
1. Pick the side: a buy goes into `b.Bids`, a sell into `b.Asks`. Because you'll reassign the slice after inserting, think about how to write the result back to the right field (a pointer to the field, `levels := &b.Bids`, is one way; two small branches is another). 选边：买单进 `Bids`，卖单进 `Asks`。插入后切片要重新赋值，想想怎么写回正确的字段（取字段的指针是一种办法，分两个分支也行）。
2. Find the level with `sort.Search`. For `Asks` (low → high) the predicate is "level price ≥ my price", exactly like §9. For `Bids` (high → low) the slice is sorted the other way, so the predicate must flip — work out which comparison keeps it false-then-true. 用 `sort.Search` 找价格档。`Asks` 的条件和第 9 节一样；`Bids` 是反向排序，条件要反过来，自己推一下哪个比较能保证「先假后真」。
3. Found (`i < len && levels[i].Price == o.Price`)? Use that level. Not found? Create `&Level{Price: o.Price}` and `slices.Insert` it at `i`. Never leave an empty level in the book. 找到了就用那一档；没找到就新建一档插在 `i`。订单簿里不能留空档。
4. Inside the level, keep orders sorted by **ID**. In live trading IDs almost always arrive increasing, so this is usually an append, but two HTTP goroutines can get IDs 100 and 101 and reach the engine as 101, 100. A second `sort.Search` on `ID` handles both cases. 档内按**订单号**排序。实时交易里订单号几乎总是递增到达，所以通常就是追加；但两个 HTTP goroutine 可能拿到 100 和 101，却按 101、100 的顺序到引擎。在 `ID` 上再做一次 `sort.Search` 两种情况都能处理。
5. Register the order in `b.byID`. Remember a nil map write panics: whoever constructs `Book` must `make` the map. 把订单登记进 `b.byID`。写 nil map 会 panic，构造 `Book` 的地方要 `make` 这个 map。
6. Store the pointer `o`, not a copy `*o`. 存指针 `o`，不要存副本 `*o`。

**Test cases it must pass 必须通过的测试用例** (run with `go test ./internal/engine -race -run TestRest`; these cases were verified against a reference implementation that is not shown here):

| # | Rest these (ID side price) 依次挂入 | Expect 期望 |
|---|---|---|
| 1 | empty book, `1 buy 100` | `Bids` prices `[100]`, `Asks` empty, `byID[1]` set |
| 2 | `1 buy 100`, `2 buy 102`, `3 buy 101` | bid prices `[102 101 100]` |
| 3 | `4 sell 105`, `5 sell 103`, `6 sell 104` | ask prices `[103 104 105]` |
| 4 | `3 buy 101`, `9 buy 101` | one level at 101, IDs `[3 9]` |
| 5 | `3 buy 101`, `9 buy 101`, `7 buy 101` | IDs `[3 7 9]` (ID priority, not arrival) |
| 6 | any of the above | every rested order is in `byID`; no `Remaining` changed; no empty level |

```go
// illustrative test shape (package engine, so it can see byID)
func TestRest(t *testing.T) {
	b := NewBook()
	b.rest(&Order{ID: 1, Side: Buy, Price: 100, Remaining: 5})
	b.rest(&Order{ID: 2, Side: Buy, Price: 102, Remaining: 5})
	b.rest(&Order{ID: 3, Side: Buy, Price: 101, Remaining: 5})
	require.Equal(t, []int64{102, 101, 100}, levelPrices(b.Bids))
	b.rest(&Order{ID: 9, Side: Buy, Price: 101, Remaining: 5})
	b.rest(&Order{ID: 7, Side: Buy, Price: 101, Remaining: 5})
	require.Equal(t, []int64{3, 7, 9}, orderIDs(b.Bids[1]))
	require.Len(t, b.byID, 5)
}
```

**EN.** Check case 5 against the engine lane's own tests before you start; if they assume pure append, raise it, because TECH-SPEC §5.1 says (price, ID).

**中文。** 开始前先对一下引擎线自己的测试里有没有用例 5；如果它们假设的是单纯追加，要提出来，因为 TECH-SPEC §5.1 写的是 (价格, 订单号)。

---

## Exercises 练习

**1. BUSY in a test.** Using the real API, create an engine with a command buffer of 2 that is **not** running. Show with a test that two `TrySubmit`s return `true` and the third returns `false` (the API turns that into 503 `BUSY`). 用真实接口写测试：命令缓冲为 2 且未启动的引擎，前两次 `TrySubmit` 返回 true，第三次返回 false（接口会把它转成 503 `BUSY`）。

<details><summary>Answer 答案</summary>

```go
func TestBusy(t *testing.T) {
	next := int64(0)
	e := New(func() int64 { next++; return next }, 2, 16) // cmdBuf 2, never Run
	require.True(t, e.TrySubmit(PlaceCmd{Order: Order{ID: 1, Side: Buy, Price: 10_000, Remaining: 10_000}}))
	require.True(t, e.TrySubmit(PlaceCmd{Order: Order{ID: 2, Side: Buy, Price: 10_000, Remaining: 10_000}}))
	require.False(t, e.TrySubmit(PlaceCmd{Order: Order{ID: 3, Side: Buy, Price: 10_000, Remaining: 10_000}}))
}
```
EN: nobody receives, so the buffer fills and `select … default` takes the default branch. 中文：没人接收，缓冲满了，`select` 走 `default` 分支。
</details>

**2. Find the bug 找 bug.** A teammate writes `reply := make(chan BookView)` in `Snapshot`, with a 50 ms context timeout. Under load, the whole exchange stops matching. Why, and what's the one-character-ish fix? 同事把回复通道写成无缓冲的，加了 50ms 超时。压力大时整个交易所停止撮合。为什么？怎么改？

<details><summary>Answer 答案</summary>

EN: when the handler times out it stops reading `reply`; the engine's `c.Reply <- view` then blocks forever, and since the engine is the single goroutine that processes all commands, every later order waits behind it. Fix: `make(chan BookView, 1)`, so the engine's send always completes. 中文：处理函数超时后不再读 `reply`，引擎的发送永远阻塞；引擎是处理所有命令的唯一 goroutine，后面所有订单都卡在它后面。改法：`make(chan BookView, 1)`，引擎的发送一定能完成。(Reproduced in §4, verified.)
</details>

**3. Promise.all with a count 带计数的 Promise.all.** In Node you'd write `const results = await Promise.allSettled(ids.map(placeHold)); results.filter(r => r.status === "fulfilled").length`. Write the Go version for 100 calls of a function `try(i int) error` that fails for odd `i`, and make it pass `go test -race`. 用 Go 写：并发调用 100 次 `try(i)`，奇数失败，数成功次数，并通过 `-race`。

<details><summary>Answer 答案</summary>

```go
// verified with -race
var ok atomic.Int64
var wg sync.WaitGroup
for i := range 100 {
	wg.Go(func() {
		if try(i) == nil {
			ok.Add(1)
		}
	})
}
wg.Wait()
require.Equal(t, int64(50), ok.Load())
```
EN: `ok++` on a plain `int64` would fail `-race`. Since Go 1.22 each loop iteration has its own `i`, so capturing it in the closure is safe. 中文：普通 `int64` 做 `ok++` 会被 `-race` 抓到。Go 1.22 起每次循环都有自己的 `i`，闭包捕获它是安全的。
</details>

---

## Cheat sheet 速查表 (JS/Node → Go)

| JS / Node | Go | Note 备注 |
|---|---|---|
| `async function` + `await` | normal function that blocks | no colouring 没有 async 传染 |
| start work without waiting | `go f()` | runs in parallel 真并行 |
| `EventEmitter.emit` / `.on` | `ch <- v` / `for v := range ch` | FIFO per sender |
| stream `highWaterMark` | buffered channel `make(chan T, n)` | full → send blocks |
| "end" event | `close(ch)` | only the sender closes |
| `Promise.race` | `select { case …: }` | `default` = don't wait |
| `resolve(value)` / `await p` | `reply <- v` / `<-reply` | reply chan buffered 1 |
| `AbortController` / `AbortSignal.timeout` | `context.WithCancel` / `WithTimeout` | `defer cancel()`; ctx first param |
| `signal.aborted` | `<-ctx.Done()`, `ctx.Err()` | |
| `Promise.all` (no values) | `sync.WaitGroup` (`wg.Go`) | |
| counter shared by callbacks | `atomic.Int64` | plain `++` races |
| (no equivalent in JS) | `go test -race` | always in `make test` |
| `switch (cmd.type)` | `switch c := cmd.(type)` | type switch |
| lower-bound + `splice` | `sort.Search` + `slices.Insert` | reassign the slice |

---

## How our code does it 我们的代码怎么做

- [`internal/engine/engine.go`](../../internal/engine/engine.go) — `Run(ctx)` is the single writer: a `select` on `ctx.Done()` and `cmds`, then a type switch in `handle`. Real names differ a little from §7 and Exercise 1: commands travel on a `chan any`, `PlaceCmd` carries an `Order` **value** (the engine takes its own copy), and `TrySubmit(cmd) bool` returns `false` when full (the API maps that to 503 `BUSY`) instead of `Submit` + `ErrBusy`. `Run(ctx)` 是单一写者：`select` 同时等 `ctx.Done()` 和 `cmds`，再在 `handle` 里做类型 switch。和第 7 节、练习 1 的示意代码略有不同：命令走 `chan any`；`PlaceCmd` 带的是 `Order` **值**（引擎自己留一份副本）；`TrySubmit(cmd) bool` 满了返回 `false`（接口转成 503 `BUSY`），而不是 `Submit` + `ErrBusy`。
- `place` is TECH-SPEC §5.3 line by line: best opposite level → `crosses` → self-trade check → `trade` at the maker's price → `book.remove` a filled maker → `book.rest` the remainder. `place` 逐行对应 §5.3：对手方最优档 → `crosses` → 防自成交 → 按 maker 价 `trade` → 删掉成交完的 maker → `rest` 剩余部分。
- `emit` blocks while the event buffer is full (a trade is never dropped) but gives up on `ctx.Done()`, so shutdown can't hang; `Run` closes `Events` with `defer`, which ends the settler's `range`. `emit` 在事件缓冲满时阻塞（成交绝不丢），但 `ctx.Done()` 时放弃，关机不会卡住；`Run` 用 `defer` 关闭 `Events`，结算的 `range` 随之结束。
- `cancel`: someone else's or an unknown order → `Reply <- CancelResult{Err: ErrNotFound}` straight away; otherwise `remove`, then `CancelledEvent{Reason: "user", Reply: cmd.Reply}` and the **settler** answers after `ReleaseHold`. Self-trade sends `Reason: "self_trade"` with `Reply: nil`. 撤别人的或不存在的单直接回 `ErrNotFound`；否则先 `remove`，再发带 `cmd.Reply` 的 `CancelledEvent`，由**结算方**解冻后回复。防自成交发 `self_trade`，`Reply` 为 nil。
- [`internal/engine/book.go`](../../internal/engine/book.go) — `Book{Bids, Asks, byID}` exactly as §8; `b.levels(side)` gives you `&b.Bids` / `&b.Asks` for hint 1; `rest` is the `TODO(owner)` stub with the hints and the list of tests to make pass. 结构和第 8 节一样；`b.levels(side)` 就是提示 1 里的字段指针；`rest` 是留给你的 `TODO(owner)`，注释里有提示和要通过的测试名。
- [`internal/engine/book_test.go`](../../internal/engine/book_test.go) — `TestRestSortsLevels` and `TestRestSamePriceOrdersByID` contain cases 1–6 of §10 (yes, case 5 is there: IDs arrive 3, 9, 7 → `[3 7 9]`), and `requireBookConsistent` checks the "no empty level, `byID` = same pointers" rules. `-run TestRest` runs both. 这两个测试包含第 10 节用例 1–6（用例 5 在：3、9、7 到达 → `[3 7 9]`）；`requireBookConsistent` 检查「无空档、`byID` 是同一指针」。
- [`internal/engine/engine_test.go`](../../internal/engine/engine_test.go) — `TestDeterminism` (same 500 commands twice → same events) and `TestPropertyNeverCrossed` (10,000 random commands; never crossed; traded + cancelled + resting = qty for every order) are the single-writer payoff from §7. Numbers: [`docs/bench-engine.txt`](../bench-engine.txt). 单一写者带来的好处由这两个测试证明；性能数据见基准文件。
