package ledger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// These tests define ReleaseHold (release.go) — the function the owner writes. Each one ends with a
// full reconciliation, so a release that moves the wrong amount can't pass.
// 这些测试定义了 ReleaseHold（release.go）的行为，这个函数由项目负责人自己写。每个测试最后都跑一次完整对账，
// 解冻金额不对就过不了。

// releaseOf builds the Release the settler would send for an order's unfilled remainder.
// releaseOf 构造结算 goroutine 会为订单未成交部分发出的 Release。
func releaseOf(o Order, reason string) Release {
	return Release{OrderID: o.ID, UserID: o.UserID, Side: o.Side, LimitPrice: o.Price,
		RemainingQty: o.Qty - o.FilledQty, Reason: reason}
}

// TestReleaseHoldBuy: cancelling an untouched buy returns Quote(limit, qty) USDT from held to available.
// 撤销一张完全没成交的买单：Quote(限价, 数量) 的 USDT 从冻结回到可用。
func TestReleaseHoldBuy(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	fund(t, l, uid, 5_000*usdt, 0)
	o := place(t, l, uid, "buy", 50_000*usdt, btc/10, "b") // holds 5,000 USDT

	require.NoError(t, l.ReleaseHold(context.Background(), releaseOf(o, "user")))

	require.Equal(t, Balance{Asset: "USDT", Available: 5_000 * usdt, Held: 0}, bal(t, l, uid, "USDT"))
	got := order(t, l, o)
	require.Equal(t, StatusCancelled, got.Status)
	require.Zero(t, got.HeldRemaining)
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM outbox WHERE JSON_EXTRACT(payload, '$.type') = 'HoldReleased'`))
	requireEntriesSumZero(t, db)
	requireReconOK(t, l)
}

// TestReleaseHoldSell: cancelling a sell returns the remaining BTC qty.
// 撤销卖单：剩余的 BTC 数量回到可用。
func TestReleaseHoldSell(t *testing.T) {
	l, _ := newLedger(t)
	uid := newUser(t, l)
	fund(t, l, uid, 0, btc)
	o := place(t, l, uid, "sell", 60_000*usdt, btc/4, "s")

	require.NoError(t, l.ReleaseHold(context.Background(), releaseOf(o, "self_trade")))

	require.Equal(t, Balance{Asset: "BTC", Available: btc, Held: 0}, bal(t, l, uid, "BTC"))
	require.Equal(t, StatusCancelled, order(t, l, o).Status)
	requireReconOK(t, l)
}

// TestReleaseHoldIdempotent: the settler may retry; a second release of the same order (key
// release:<order_id>) returns nil and moves nothing.
// 结算 goroutine 可能重试；同一张单第二次解冻（键 release:<订单号>）返回 nil，不再动钱。
func TestReleaseHoldIdempotent(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	fund(t, l, uid, 5_000*usdt, 0)
	o := place(t, l, uid, "buy", 50_000*usdt, btc/10, "b")
	r := releaseOf(o, "user")

	require.NoError(t, l.ReleaseHold(context.Background(), r))
	require.NoError(t, l.ReleaseHold(context.Background(), r))

	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'release'`))
	require.Equal(t, Balance{Asset: "USDT", Available: 5_000 * usdt, Held: 0}, bal(t, l, uid, "USDT"))
	requireReconOK(t, l)
}

// TestReleaseHoldRejectedStatus: Reason "rejected" (engine queue full, TECH-SPEC §8) releases the
// same way but marks the order 'rejected' instead of 'cancelled'.
// 原因为 rejected（引擎队列满）时同样解冻，但订单标成 rejected 而不是 cancelled。
func TestReleaseHoldRejectedStatus(t *testing.T) {
	l, _ := newLedger(t)
	uid := newUser(t, l)
	fund(t, l, uid, 5_000*usdt, 0)
	o := place(t, l, uid, "buy", 50_000*usdt, btc/10, "b")

	require.NoError(t, l.ReleaseHold(context.Background(), releaseOf(o, "rejected")))

	got := order(t, l, o)
	require.Equal(t, StatusRejected, got.Status)
	require.Zero(t, got.HeldRemaining)
	require.Equal(t, int64(0), bal(t, l, uid, "USDT").Held)
	requireReconOK(t, l)
}

// TestReleaseAfterPartialFillAtBetterPrice (Review Focus 1): Alice buys 0.1 BTC @ 50,000 (holds 5,000).
// 0.04 fills at Bob's better price 49,000: 2,000 of the hold is used, 1,960 paid, 40 refunded.
// Cancelling the rest must release limitTicks × remainingLots = 50,000 × 0.06 = 3,000 USDT — at
// Alice's LIMIT price, not the trade price — leaving held_remaining 0, held 0 and recon clean.
// Alice 以 50,000 买 0.1 BTC（冻结 5,000）。其中 0.04 按 Bob 更优的 49,000 成交：用掉 2,000 冻结，付 1,960，退 40。
// 撤掉剩余部分必须解冻「限价档位 × 剩余手数」= 50,000 × 0.06 = 3,000 USDT（按 Alice 的限价，不是成交价），
// 之后 held_remaining 为 0、冻结为 0、对账干净。
func TestReleaseAfterPartialFillAtBetterPrice(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	alice, bob := newUser(t, l), newUser(t, l)
	fund(t, l, alice, 5_000*usdt, 0)
	fund(t, l, bob, 0, btc)
	sell := place(t, l, bob, "sell", 49_000*usdt, btc*4/100, "bob")
	buy := place(t, l, alice, "buy", 50_000*usdt, btc/10, "alice")
	require.NoError(t, l.SettleTrade(ctx, tradeBetween(buy, sell, false, btc*4/100)))

	partly := order(t, l, buy)
	require.Equal(t, StatusPartiallyFilled, partly.Status)
	require.Equal(t, 3_000*usdt, partly.HeldRemaining)
	r := releaseOf(partly, "user")
	require.Equal(t, money.Quote(50_000*usdt, btc*6/100), int64(3_000*usdt), "limitTicks × remainingLots")

	require.NoError(t, l.ReleaseHold(ctx, r))

	got := order(t, l, buy)
	require.Equal(t, StatusCancelled, got.Status)
	require.Zero(t, got.HeldRemaining)
	require.Equal(t, btc*4/100, got.FilledQty)
	require.Equal(t, Balance{Asset: "USDT", Available: 5_000*usdt - 1_960*usdt, Held: 0}, bal(t, l, alice, "USDT"))
	require.Equal(t, Balance{Asset: "BTC", Available: btc * 4 / 100, Held: 0}, bal(t, l, alice, "BTC"))
	requireEntriesSumZero(t, db)
	requireReconOK(t, l)
}

// TestReleaseHoldFilledOrder: a fully filled order has nothing to release → ErrOrderNotOpen, and
// nothing is written (no journal, so a later legit call isn't blocked by a used key).
// 已完全成交的订单没东西可解冻 → ErrOrderNotOpen，并且什么都不写（不留 journal，以免占用键）。
func TestReleaseHoldFilledOrder(t *testing.T) {
	l, db := newLedger(t)
	_, _, buy, sell := workedExample(t, l)
	require.NoError(t, l.SettleTrade(context.Background(), tradeBetween(buy, sell, false, btc/2)))

	err := l.ReleaseHold(context.Background(), releaseOf(order(t, l, buy), "user"))
	require.ErrorIs(t, err, ErrOrderNotOpen)
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'release'`))
	requireReconOK(t, l)
}

// TestReleaseHoldOtherUsersOrder: releasing someone else's order → ErrOrderNotFound, funds untouched
// (Review Focus 3 at the ledger level).
// 解冻别人的订单 → ErrOrderNotFound，资金不动（账本层面的 Review Focus 3）。
func TestReleaseHoldOtherUsersOrder(t *testing.T) {
	l, _ := newLedger(t)
	owner, other := newUser(t, l), newUser(t, l)
	fund(t, l, owner, 5_000*usdt, 0)
	o := place(t, l, owner, "buy", 50_000*usdt, btc/10, "b")
	r := releaseOf(o, "user")
	r.UserID = other

	require.ErrorIs(t, l.ReleaseHold(context.Background(), r), ErrOrderNotFound)
	require.Equal(t, 5_000*usdt, bal(t, l, owner, "USDT").Held)
	require.Equal(t, StatusNew, order(t, l, o).Status)
	requireReconOK(t, l)
}
