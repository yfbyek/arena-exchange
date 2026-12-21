// Package engine is the in-memory matching engine for one pair (BTC-USDT).
// It is pure Go: no database, no clock, no I/O. One goroutine owns the book (single writer),
// commands come in on one channel and events go out, in order, on another. See TECH-SPEC §5–§6.
//
// Package engine 是单个交易对（BTC-USDT）的内存撮合引擎。纯 Go：不碰数据库、不读时钟、不做 I/O。
// 订单簿只归一个 goroutine 修改（单一写者），命令从一条通道进来，事件按顺序从另一条通道出去。见技术方案 §5–§6。
package engine

import "errors"

// Side is buy or sell. Side 表示买或卖。
type Side uint8

const (
	Buy  Side = 1
	Sell Side = 2
)

// String returns "buy" or "sell", matching the ledger and API spelling.
// String 返回 "buy" 或 "sell"，和账本、接口的写法一致。
func (s Side) String() string {
	if s == Buy {
		return "buy"
	}
	return "sell"
}

// Order is a resting or incoming limit order. Price is micro-USDT per 1 BTC; Remaining is unfilled sat.
// Priority is (price, ID): IDs are time-ordered, so a smaller ID at the same price is older.
// Order 是挂单或新进来的限价单。Price 单位是每 1 BTC 的微 USDT，Remaining 是未成交的聪。
// 优先级是（价格，订单号）：订单号按时间递增，同价时号小的更早。
type Order struct {
	ID        int64
	UserID    int64
	Side      Side
	Price     int64
	Remaining int64
}

// ── Commands (in) 命令（输入）───────────────────────────────────────────────

// PlaceCmd adds an order: it matches what it can and rests the remainder.
// PlaceCmd 下单：能成交的先成交，剩余部分挂进订单簿。
type PlaceCmd struct{ Order Order }

// CancelCmd removes a resting order. The engine forwards Reply inside a CancelledEvent;
// the settler answers it once, after the hold is released. Reply must have buffer 1.
// CancelCmd 撤掉一张挂单。引擎把 Reply 转交到 CancelledEvent 里，结算 goroutine 解冻成功后回复一次。Reply 缓冲必须是 1。
type CancelCmd struct {
	OrderID int64
	UserID  int64
	Reply   chan CancelResult
}

// CancelResult answers a CancelCmd: nil, ErrNotFound, or the error from releasing the hold.
// CancelResult 是撤单的结果：nil、ErrNotFound，或解冻时的错误。
type CancelResult struct{ Err error }

// SnapshotCmd asks for the top Depth levels of each side. Reply must have buffer 1.
// SnapshotCmd 请求买卖各前 Depth 档。Reply 缓冲必须是 1。
type SnapshotCmd struct {
	Depth int
	Reply chan BookView
}

// BookView is an aggregated view of the book, best price first on each side.
// BookView 是按档聚合的订单簿视图，每边最优价在前。
type BookView struct {
	Bids []LevelView // high → low 从高到低
	Asks []LevelView // low → high 从低到高
}

// LevelView is one price level: total remaining qty at that price.
// LevelView 是一个价格档：该价格上剩余数量的合计。
type LevelView struct {
	Price int64
	Qty   int64
}

// ── Events (out) 事件（输出）────────────────────────────────────────────────

// Event is anything the engine emits to the settler, in the exact order it happened.
// Event 是引擎发给结算 goroutine 的事件，顺序和发生顺序完全一致。
type Event interface{ isEvent() }

// TradeEvent: two orders matched at the maker's price. BuyLimitPrice is the buy order's own limit,
// which the ledger needs to know how much USDT was held for this fill (TECH-SPEC §3.3c).
// TradeEvent：两张单按 maker 的价格成交。BuyLimitPrice 是买单自己的限价，账本要用它算这部分当初冻结了多少 USDT。
type TradeEvent struct {
	TradeID       int64
	MakerOrderID  int64
	TakerOrderID  int64
	BuyOrderID    int64
	SellOrderID   int64
	BuyerUserID   int64
	SellerUserID  int64
	BuyLimitPrice int64
	Price         int64
	Qty           int64
}

// CancelledEvent: an order left the book unfilled (by user cancel or self-trade prevention).
// The settler releases RemainingQty's hold, then answers Reply (nil for self-trade).
// CancelledEvent：一张单未成交部分离开了订单簿（用户撤单或防自成交）。结算 goroutine 解冻剩余部分，再回复 Reply（防自成交时为 nil）。
type CancelledEvent struct {
	OrderID      int64
	UserID       int64
	Side         Side
	LimitPrice   int64
	RemainingQty int64
	Reason       string // "user" | "self_trade"
	Reply        chan CancelResult
}

func (TradeEvent) isEvent()     {}
func (CancelledEvent) isEvent() {}

// ErrNotFound: the order isn't in the book (unknown, someone else's, or already filled/cancelled).
// ErrNotFound：订单不在订单簿里（不存在、不是你的，或已成交/已撤）。
var ErrNotFound = errors.New("order not found in book")
