package ledger

import (
	"context"
	"errors"
)

// holdReleasedPayload is the HoldReleased outbox event. holdReleasedPayload 是 HoldReleased 事件内容。
type holdReleasedPayload struct {
	OrderID int64  `json:"order_id,string"`
	UserID  int64  `json:"user_id,string"`
	Side    string `json:"side"`
	Asset   string `json:"asset"`
	Amount  int64  `json:"amount,string"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
}

// ReleaseHold frees the hold on an order's unfilled remainder and closes the order (TECH-SPEC §3.3d).
// Called by the settler after the engine removed the order (cancel or self-trade prevention), or by
// the API with Reason "rejected" when the engine queue was full. Key release:<order_id>: a repeat
// returns nil. Amount: buy → Quote(LimitPrice, RemainingQty) USDT (at the LIMIT price, because that
// is what was held per lot); sell → RemainingQty BTC. Moves held −amount / available +amount and sets
// status cancelled (or rejected) with held_remaining 0. Errors: not this user's order →
// ErrOrderNotFound; already filled/cancelled/rejected → ErrOrderNotOpen.
//
// ReleaseHold 解冻订单未成交部分并关闭订单（技术方案 §3.3d）。引擎移除订单后（撤单或防自成交）由结算 goroutine 调用；
// 引擎队列满时由接口以 rejected 原因调用。键 release:<订单号>，重复调用返回 nil。
// 金额：买单 → Quote(限价, 剩余数量) USDT（按限价，因为每手就是按限价冻结的）；卖单 → 剩余数量 BTC。
// 冻结 −金额 / 可用 +金额，状态改成 cancelled（或 rejected），held_remaining 置 0。
// 错误：不是该用户的订单 → ErrOrderNotFound；已成交/已撤/已拒 → ErrOrderNotOpen。
func (l *Ledger) ReleaseHold(ctx context.Context, r Release) error {
	// TODO(owner): write this function. 这个函数由你来写。
	//
	// Hints — the same 5 steps as PlaceOrder (orders.go) and SettleTrade (settle.go); copy their shape.
	// 提示：和 PlaceOrder（orders.go）、SettleTrade（settle.go）一样的五步，照它们的结构写。
	//
	//  0. asset, amount, err := holdFor(r.Side, r.LimitPrice, r.RemainingQty)
	//     buy → Quote(LimitPrice, RemainingQty) USDT (the LIMIT price, not the trade price); sell → RemainingQty BTC.
	//     New status: StatusRejected if r.Reason == "rejected", else StatusCancelled.
	//     买单按限价算 USDT（不是成交价），卖单是剩余 BTC 数量。原因 rejected → rejected，否则 cancelled。
	//     tx, err := l.db.BeginTx(ctx, nil); defer tx.Rollback()
	//  1. jid, dup, err := insertJournal(ctx, tx, "release", "order", <order id as string>, "release:<order_id>")
	//     dup → return nil (already released 已经解冻过).
	//     Lock: acct := l.accountID(ctx, tx, r.UserID, asset); lockAccounts(ctx, tx, acct) — account BEFORE
	//     the order row, same order as SettleTrade, so they can't deadlock. 先锁账户再锁订单，和结算顺序一致。
	//     Load the order: SELECT user_id, side, status, held_remaining FROM orders WHERE id = ? FOR UPDATE
	//       no row, or user_id != r.UserID → ErrOrderNotFound   (don't reveal other users' orders 不泄露别人的订单)
	//       status not new / partially_filled → ErrOrderNotOpen
	//       (recommended) held_remaining != amount → return an error: never move a wrong amount 金额对不上就报错
	//  2–3. move(ctx, tx, jid, acct, asset, bucketHeld, -amount)
	//       move(ctx, tx, jid, acct, asset, bucketAvailable, +amount)   // move skips 0 and writes the entry 会跳过 0 并写分录
	//  4. UPDATE orders SET status = ?, held_remaining = 0 WHERE id = ?
	//  5. writeOutbox(ctx, tx, "HoldReleased", <order id as string>, holdReleasedPayload{…}); return tx.Commit()
	//
	// Done when `go test ./internal/ledger/ -race -count=1` is all green, in particular:
	// 下面这些测试全部通过就算完成：
	//   TestReleaseHoldBuy, TestReleaseHoldSell, TestReleaseHoldIdempotent, TestReleaseHoldRejectedStatus,
	//   TestReleaseAfterPartialFillAtBetterPrice (Review Focus 1), TestReleaseHoldFilledOrder,
	//   TestReleaseHoldOtherUsersOrder — each ends with a full Reconcile. 每个测试最后都会跑完整对账。
	// Background: docs/learn/02-sql-mysql.md, "How our code does it 我们的代码怎么做".
	return errors.New("TODO(owner): implement ReleaseHold")
}
