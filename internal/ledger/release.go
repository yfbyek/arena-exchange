package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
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
//
// ReleaseHold is one transaction around releaseHoldTx; SettleBatch (batch.go) runs the same body
// for many events in one transaction.
// ReleaseHold 是包着 releaseHoldTx 的一个事务；SettleBatch（batch.go）在一个事务里为很多事件跑同一段代码。
func (l *Ledger) ReleaseHold(ctx context.Context, r Release) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // any error below undoes the journal too 下面任何错误都会连 journal 一起撤销
	if err := l.releaseHoldTx(ctx, tx, r, nil); err != nil {
		return err
	}
	return tx.Commit()
}

// releaseHoldTx is the body of ReleaseHold inside a transaction the caller owns (the caller commits
// or rolls back). A repeat of release:<order_id> — even one earlier in the same batch — returns nil.
// held is nil for a single release, or the batch's already locked accounts (see batchLocks).
// releaseHoldTx 是 ReleaseHold 的主体，跑在调用方的事务里（由调用方提交或回滚）。
// release:<订单号> 重复（哪怕是同一批次里前面刚做过的）返回 nil。单个解冻时 held 为 nil，批次里是已锁住的账户（见 batchLocks）。
func (l *Ledger) releaseHoldTx(ctx context.Context, tx *sql.Tx, r Release, held *batchLocks) error {
	asset, amount, err := holdFor(r.Side, r.LimitPrice, r.RemainingQty)
	if err != nil {
		return err
	}
	newStatus := StatusCancelled // "user" or "self_trade" 用户撤单或防自成交
	if r.Reason == "rejected" {
		newStatus = StatusRejected // engine never saw the order 引擎根本没收到这张单
	}

	// 1. Journal; already released → nil. 1. journal；已解冻过 → 返回 nil。
	jid, dup, err := insertJournal(ctx, tx, "release", "order", strconv.FormatInt(r.OrderID, 10),
		fmt.Sprintf("release:%d", r.OrderID))
	if err != nil || dup {
		return err
	}

	// Lock the account FIRST, then the order — the same order SettleTrade uses (accounts, then orders),
	// so a release and a settlement of the same order can never deadlock.
	// 先锁账户再锁订单，和 SettleTrade 的顺序（先账户后订单）一致，同一张单的解冻和结算不会死锁。
	acct, err := held.accountID(ctx, l, tx, r.UserID, asset)
	if err != nil {
		return err
	}
	if err := held.lockAccounts(ctx, tx, acct); err != nil {
		return err
	}
	var owner, heldRemaining int64
	var side, status string
	err = tx.QueryRowContext(ctx,
		`SELECT user_id, side, status, held_remaining FROM orders WHERE id = ? FOR UPDATE`, r.OrderID).
		Scan(&owner, &side, &status, &heldRemaining)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != r.UserID) {
		return ErrOrderNotFound // someone else's order looks missing 别人的订单看起来就是不存在
	}
	if err != nil {
		return fmt.Errorf("load order %d: %w", r.OrderID, err)
	}
	if status != StatusNew && status != StatusPartiallyFilled {
		return ErrOrderNotOpen
	}
	// Cross-check: what the caller asks to release must equal what the order still holds. If not,
	// something upstream is wrong; refuse rather than move the wrong amount of money.
	// 交叉核对：要解冻的金额必须等于订单仍冻结的金额。不一致说明上游出错了，宁可报错也不动错钱。
	if side != r.Side || heldRemaining != amount {
		return fmt.Errorf("release order %d: asked %s %d, order holds %s %d (bug)",
			r.OrderID, r.Side, amount, side, heldRemaining)
	}

	// 2–3. held −amount, available +amount (both zero-safe via move). 2–3. 冻结 −金额，可用 +金额。
	if err := move(ctx, tx, jid, acct, asset, bucketHeld, -amount); err != nil {
		return err
	}
	if err := move(ctx, tx, jid, acct, asset, bucketAvailable, amount); err != nil {
		return err
	}

	// 4. Close the order. 4. 关闭订单。
	if _, err := tx.ExecContext(ctx,
		`UPDATE orders SET status = ?, held_remaining = 0 WHERE id = ?`, newStatus, r.OrderID); err != nil {
		return fmt.Errorf("close order %d: %w", r.OrderID, err)
	}

	// 5. Outbox. 5. 写 outbox。
	if err := writeOutbox(ctx, tx, "HoldReleased", strconv.FormatInt(r.OrderID, 10), holdReleasedPayload{
		OrderID: r.OrderID, UserID: r.UserID, Side: r.Side, Asset: asset, Amount: amount,
		Status: newStatus, Reason: r.Reason,
	}); err != nil {
		return err
	}
	return nil
}
