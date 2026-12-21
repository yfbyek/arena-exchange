package engine

import (
	"context"
	"fmt"
)

// Engine owns one Book and is its single writer: Run reads commands one at a time from one channel and
// writes events, in the order they happen, to one channel (TECH-SPEC §5.2, §8). No mutex is needed
// because no other goroutine ever touches the book.
// Engine 拥有一个 Book，并且是它唯一的写者：Run 从一条通道逐个读命令，把事件按发生顺序写到另一条通道（技术方案 §5.2、§8）。
// 没有别的 goroutine 碰订单簿，所以不需要锁。
type Engine struct {
	book       *Book
	cmds       chan any   // PlaceCmd | CancelCmd | SnapshotCmd, from many HTTP goroutines 来自很多 HTTP goroutine
	events     chan Event // ONE ordered channel to the settler 给结算的唯一一条有序通道
	newTradeID func() int64
}

// New builds an engine. newTradeID is injected (not ids.NewID called directly) so tests can pass a
// counter and get the same trade IDs every run. cmdBuf and eventBuf size the two channels (e.g. 4096).
// New 创建引擎。newTradeID 由外部传入（而不是直接调 ids.NewID），这样测试可以传计数器，每次跑出的成交号都一样。
// cmdBuf 和 eventBuf 是两条通道的缓冲大小（例如 4096）。
func New(newTradeID func() int64, cmdBuf, eventBuf int) *Engine {
	return &Engine{
		book:       NewBook(),
		cmds:       make(chan any, cmdBuf),
		events:     make(chan Event, eventBuf),
		newTradeID: newTradeID,
	}
}

// Commands is the input channel. Send PlaceCmd, CancelCmd or SnapshotCmd values. Closing it (after HTTP
// has stopped) makes Run finish the queued commands and return: the graceful-shutdown path.
// Commands 是输入通道，发送 PlaceCmd、CancelCmd 或 SnapshotCmd。（HTTP 停了之后）关闭它，Run 会处理完排队的命令再返回，这就是优雅关闭。
func (e *Engine) Commands() chan<- any { return e.cmds }

// Events is the output channel: TradeEvent and CancelledEvent in the exact order they happened.
// Run closes it when it returns, which ends the settler's range loop.
// Events 是输出通道：TradeEvent 和 CancelledEvent 严格按发生顺序。Run 返回时关闭它，结算 goroutine 的 range 循环随之结束。
func (e *Engine) Events() <-chan Event { return e.events }

// TrySubmit sends a command without waiting. It returns false when the command buffer is full; the API
// then answers 503 BUSY instead of blocking the request forever (backpressure, TECH-SPEC §8).
// Must not be called after Commands is closed (send on a closed channel panics).
// TrySubmit 不等待地发送一条命令。命令缓冲满了返回 false，接口就回 503 BUSY，而不是让请求一直卡住（背压，技术方案 §8）。
// Commands 关闭之后不能再调用（往已关闭的通道发送会 panic）。
func (e *Engine) TrySubmit(cmd any) bool {
	select {
	case e.cmds <- cmd:
		return true
	default: // buffer full: don't wait 缓冲满了：不等
		return false
	}
}

// Load rebuilds the book from open orders at startup (TECH-SPEC §5.4). Call it before Run, with orders
// ORDER BY id and Remaining = qty − filled_qty. It only rests them: they were non-crossing when they
// were live, so no matching and no events. Each order is copied, so the caller's slice is not shared.
// Load 在启动时用未完成订单重建订单簿（技术方案 §5.4）。在 Run 之前调用，订单按 id 排序，Remaining = qty − filled_qty。
// 只挂单：它们在线时本来就不交叉，所以不撮合、不发事件。每张单都复制一份，不和调用方共享切片。
func (e *Engine) Load(orders []Order) {
	// Since Go 1.22 each loop iteration has its own o, so every &o is a different pointer to a copy.
	// Go 1.22 起每次循环都有自己的 o，所以每个 &o 都是指向一份副本的不同指针。
	for _, o := range orders {
		e.book.rest(&o)
	}
}

// Run is the engine loop. It returns when ctx is cancelled or Commands is closed and drained, and then
// closes Events. On ctx cancel, commands still queued are dropped; that is safe because every accepted
// order is already in MySQL and recovery puts it back (TECH-SPEC §9).
// Run 是引擎主循环。ctx 取消，或 Commands 关闭且排空时返回，然后关闭 Events。
// ctx 取消时还在排队的命令会被丢掉；这是安全的，因为被接受的订单都已经在 MySQL 里，恢复时会放回来（技术方案 §9）。
func (e *Engine) Run(ctx context.Context) {
	defer close(e.events)
	for {
		select {
		case <-ctx.Done():
			return
		case cmd, ok := <-e.cmds:
			if !ok {
				return // input closed and drained 输入已关闭且排空
			}
			e.handle(ctx, cmd)
		}
	}
}

// handle runs one command. The type switch plays the role of a TS discriminated union.
// handle 执行一条命令。类型 switch 相当于 TS 里的可辨识联合。
func (e *Engine) handle(ctx context.Context, cmd any) {
	switch c := cmd.(type) {
	case PlaceCmd:
		e.place(ctx, c.Order)
	case CancelCmd:
		e.cancel(ctx, c)
	case SnapshotCmd:
		c.Reply <- e.book.View(c.Depth) // Reply has buffer 1, so this never blocks the engine 缓冲为 1，不会卡住引擎
	default:
		// Only our own code sends commands, so another type is a programming bug; fail loudly.
		// 只有我们自己的代码会发命令，出现别的类型就是 bug，直接 panic 暴露出来。
		panic(fmt.Sprintf("engine: unknown command type %T", cmd))
	}
}

// emit sends one event to the settler. It blocks while the event buffer is full (we never drop a trade),
// unless the engine is shutting down. It returns false on shutdown so the caller stops.
// emit 把一个事件发给结算 goroutine。事件缓冲满了就阻塞等待（成交绝不丢），除非引擎正在关闭；关闭时返回 false，调用方随即停止。
func (e *Engine) emit(ctx context.Context, ev Event) bool {
	select {
	case e.events <- ev:
		return true
	case <-ctx.Done():
		return false
	}
}

// place matches an incoming order against the opposite side, best price first, then rests what is left.
// This is TECH-SPEC §5.3 line by line.
// place 用新订单去撮合对手方，最优价先成交，剩下的挂进订单簿。这就是技术方案 §5.3，逐行对应。
func (e *Engine) place(ctx context.Context, in Order) {
	if in.Remaining <= 0 {
		return // the API validates qty; nothing to match or rest 接口会校验数量；没有可撮合或挂单的
	}
	if _, dup := e.book.byID[in.ID]; dup {
		return // same order sent twice: keep the first, never index one ID twice 同一订单发了两次：保留第一次，同一号不能登记两遍
	}
	taker := &in // in is our own copy (PlaceCmd carries a value) 这是我们自己的副本（PlaceCmd 传的是值）
	opposite := Sell
	if taker.Side == Sell {
		opposite = Buy
	}

	for taker.Remaining > 0 {
		lvl := e.book.best(opposite)
		if lvl == nil || !crosses(taker, lvl.Price) {
			break
		}
		maker := lvl.Orders[0] // smallest ID at the best price = highest priority 最优价里号最小的 = 优先级最高

		// Self-trade prevention: cancel the taker's remainder rather than trade with yourself.
		// The maker keeps its place. Reply is nil: nobody is waiting for this cancel.
		// 防自成交：撤掉 taker 剩余部分，不和自己成交。maker 保留原位。Reply 为 nil：没人在等这个撤单结果。
		if maker.UserID == taker.UserID {
			e.emit(ctx, CancelledEvent{
				OrderID: taker.ID, UserID: taker.UserID, Side: taker.Side,
				LimitPrice: taker.Price, RemainingQty: taker.Remaining, Reason: "self_trade",
			})
			return
		}

		qty := min(taker.Remaining, maker.Remaining)
		if !e.emit(ctx, e.trade(maker, taker, qty)) {
			return
		}
		taker.Remaining -= qty
		maker.Remaining -= qty
		if maker.Remaining == 0 {
			e.book.remove(maker.ID) // also drops the level if it is now empty 档空了也一起删
		}
	}
	if taker.Remaining > 0 {
		e.book.rest(taker)
	}
}

// crosses reports whether the taker's limit reaches a resting price: a buy crosses an ask at or below
// its limit, a sell crosses a bid at or above its limit.
// crosses 判断 taker 的限价能否够到挂单价：买单能吃 ≤ 自己限价的卖单，卖单能吃 ≥ 自己限价的买单。
func crosses(taker *Order, restingPrice int64) bool {
	if taker.Side == Buy {
		return taker.Price >= restingPrice
	}
	return taker.Price <= restingPrice
}

// trade builds the TradeEvent for one fill. The price is always the maker's (the resting order was
// there first and asked for that price). BuyLimitPrice is the buy order's own limit, which the ledger
// needs to know how much USDT was held for this qty (TECH-SPEC §3.3c).
// trade 生成一次成交的 TradeEvent。成交价永远是 maker 的价格（挂单先到，它要的就是这个价）。
// BuyLimitPrice 是买单自己的限价，账本要用它算这部分数量当初冻结了多少 USDT（技术方案 §3.3c）。
func (e *Engine) trade(maker, taker *Order, qty int64) TradeEvent {
	buy, sell := taker, maker
	if taker.Side == Sell {
		buy, sell = maker, taker
	}
	return TradeEvent{
		TradeID:       e.newTradeID(),
		MakerOrderID:  maker.ID,
		TakerOrderID:  taker.ID,
		BuyOrderID:    buy.ID,
		SellOrderID:   sell.ID,
		BuyerUserID:   buy.UserID,
		SellerUserID:  sell.UserID,
		BuyLimitPrice: buy.Price,
		Price:         maker.Price,
		Qty:           qty,
	}
}

// cancel removes a user's resting order and emits CancelledEvent carrying cmd.Reply; the settler answers
// it after the hold is released, so the API only says "cancelled" once the money is back. Unknown orders
// and other users' orders get ErrNotFound straight away, with no event (don't reveal that it exists).
// cancel 移除用户的挂单，发出带 cmd.Reply 的 CancelledEvent；结算 goroutine 解冻后再回复，所以接口只在钱退回后才说「已撤」。
// 不存在的单或别人的单直接回复 ErrNotFound，不发事件（不暴露订单存在）。
func (e *Engine) cancel(ctx context.Context, c CancelCmd) {
	o, ok := e.book.byID[c.OrderID]
	if !ok || o.UserID != c.UserID {
		if c.Reply != nil {
			c.Reply <- CancelResult{Err: ErrNotFound} // buffer 1: never blocks 缓冲为 1，不会阻塞
		}
		return
	}
	e.book.remove(o.ID)
	e.emit(ctx, CancelledEvent{
		OrderID: o.ID, UserID: o.UserID, Side: o.Side,
		LimitPrice: o.Price, RemainingQty: o.Remaining, Reason: "user", Reply: c.Reply,
	})
}
