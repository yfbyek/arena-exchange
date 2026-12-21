// Package ledger is the only place balances change. Every operation is one MySQL transaction:
// a journal, entries that sum to zero per asset, balance updates, business rows and an outbox row.
// See TECH-SPEC §3–§4.
//
// Package ledger 是唯一能改余额的地方。每个操作都是一个 MySQL 事务：一条 journal、按资产合计为零的分录、
// 余额更新、业务数据和一条 outbox 记录。见技术方案 §3–§4。
package ledger

import (
	"errors"
	"time"
)

// Errors callers match with errors.Is. 调用方用 errors.Is 判断的错误。
var (
	ErrInsufficientFunds = errors.New("INSUFFICIENT_FUNDS")
	ErrFaucetClaimed     = errors.New("FAUCET_ALREADY_CLAIMED")
	ErrOrderNotFound     = errors.New("ORDER_NOT_FOUND")
	ErrOrderNotOpen      = errors.New("ORDER_NOT_OPEN")

	// ErrTradeMismatch means a Trade (from the engine) disagrees with the orders stored in MySQL —
	// wrong user, side, limit price, status, tick/lot or quantity — or a repeat of trade:<id> carries
	// different numbers than the trade already settled. No money moves. It always means a bug
	// upstream, so the settler stops and alerts instead of skipping (TECH-SPEC §5).
	// ErrTradeMismatch 表示引擎传来的 Trade 和 MySQL 里存的订单对不上（用户、方向、限价、状态、档位/手数或数量不对），
	// 或者重复的 trade:<id> 和已结算的那笔数字不同。不动任何钱。这一定是上游的 bug，所以结算 goroutine 停下报警，而不是跳过。
	ErrTradeMismatch = errors.New("TRADE_MISMATCH")
)

// System account ids, fixed by migrations/001_init.sql. 系统账户 id，由建表脚本固定。
const (
	AccountGenesisUSDT int64 = 1
	AccountGenesisBTC  int64 = 2
	AccountFaucetUSDT  int64 = 3
	AccountFaucetBTC   int64 = 4
	AccountFeeUSDT     int64 = 5
	AccountFeeBTC      int64 = 6
)

// PlaceOrderInput is a limit order. The API validates it first; PlaceOrder checks it again
// (price/qty → money.Err*, side/keys → ErrInvalidOrder) before any money moves.
// IdemKey is the client's Idempotency-Key header; the ledger namespaces it as order:<user_id>:<key>.
// PlaceOrderInput 是一张限价单。接口层先校验，PlaceOrder 动钱前会再查一遍。IdemKey 是客户端的幂等键，账本会加上 order:<用户>: 前缀。
type PlaceOrderInput struct {
	OrderID       int64
	UserID        int64
	Side          string // "buy" | "sell"
	Price         int64
	Qty           int64
	ClientOrderID string // optional; "" means none 可选
	IdemKey       string
}

// Order is a row of the orders table. HeldRemaining is what this order still holds
// (USDT micro for a buy, BTC sat for a sell).
// Order 是 orders 表的一行。HeldRemaining 是本单仍冻结的金额（买单是微 USDT，卖单是聪）。
type Order struct {
	ID            int64
	UserID        int64
	Side          string
	Price         int64
	Qty           int64
	FilledQty     int64
	HeldRemaining int64
	Status        string // new | partially_filled | filled | cancelled | rejected
	ClientOrderID string
	CreatedAt     time.Time
}

// Trade is a fill to settle; built by the settler from engine.TradeEvent.
// Trade 是一笔要结算的成交，由结算 goroutine 从 engine.TradeEvent 转换而来。
type Trade struct {
	ID            int64
	BuyOrderID    int64
	SellOrderID   int64
	BuyerUserID   int64
	SellerUserID  int64
	MakerOrderID  int64
	TakerOrderID  int64
	BuyLimitPrice int64
	Price         int64
	Qty           int64
}

// Release frees the hold of an order's unfilled remainder.
// Reason "user" or "self_trade" → status cancelled; "rejected" (engine busy) → status rejected.
// Release 解冻一张单未成交部分的资金。原因 user/self_trade → 状态 cancelled；rejected（引擎忙）→ 状态 rejected。
type Release struct {
	OrderID      int64
	UserID       int64
	Side         string
	LimitPrice   int64
	RemainingQty int64
	Reason       string
}

// Balance is one asset's available and held amounts in smallest units.
// Balance 是一种资产的可用和冻结金额（最小单位）。
type Balance struct {
	Asset     string
	Available int64
	Held      int64
}

// MyTrade is a trade from one user's point of view. MyTrade 是从某个用户角度看的一笔成交。
type MyTrade struct {
	ID        int64
	Side      string
	Price     int64
	Qty       int64
	Fee       int64 // non-zero only on the seller's side 只有卖方有手续费
	CreatedAt time.Time
}

// ReconReport is the result of Reconcile. ReconReport 是对账结果。
type ReconReport struct {
	OK         bool
	Mismatches []string
}
