package ledger

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// tradeBetween builds the Trade the engine would emit when buy and sell match for qty.
// The trade price is the maker's price (TECH-SPEC §5.3). Test-only stand-in for the engine.
// tradeBetween 构造撮合引擎在买卖单成交 qty 时会发出的 Trade。成交价是 maker 的价格。仅测试用，代替引擎。
func tradeBetween(buy, sell Order, buyIsMaker bool, qty int64) Trade {
	t := Trade{
		ID: ids.NewID(), BuyOrderID: buy.ID, SellOrderID: sell.ID,
		BuyerUserID: buy.UserID, SellerUserID: sell.UserID,
		BuyLimitPrice: buy.Price, Qty: qty,
		MakerOrderID: sell.ID, TakerOrderID: buy.ID, Price: sell.Price,
	}
	if buyIsMaker {
		t.MakerOrderID, t.TakerOrderID, t.Price = buy.ID, sell.ID, buy.Price
	}
	return t
}

// order reads an order back by id (any user) for assertions. order 读回订单用于断言。
func order(t *testing.T, l *Ledger, o Order) Order {
	t.Helper()
	got, err := l.OrderByID(context.Background(), o.ID, o.UserID)
	require.NoError(t, err)
	return got
}

// workedExample sets up TECH-SPEC §3.3c: Bob rests a sell 0.5 BTC @ 49,000 (maker); Alice buys
// 0.5 @ 50,000 (taker) holding 25,000 USDT. Returns alice, bob and both orders (nothing settled yet).
// workedExample 搭好技术方案 §3.3c 的例子：Bob 挂卖 0.5 BTC @ 49,000（maker），Alice 以 50,000 买 0.5（taker），
// 冻结 25,000 USDT。返回两个用户和两张单（还没结算）。
func workedExample(t *testing.T, l *Ledger) (alice, bob int64, buy, sell Order) {
	t.Helper()
	alice, bob = newUser(t, l), newUser(t, l)
	fund(t, l, alice, 25_000*usdt, 0)
	fund(t, l, bob, 0, btc/2)
	sell = place(t, l, bob, "sell", 49_000*usdt, btc/2, "bob-1")
	buy = place(t, l, alice, "buy", 50_000*usdt, btc/2, "alice-1")
	return alice, bob, buy, sell
}

// TestSettleWorkedExample checks every number of TECH-SPEC §3.3c:
// held_used 25,000, quote 24,500, refund 500, fee 24.5, seller gets 24,475.5.
// 逐个核对技术方案 §3.3c 的数字：冻结使用 25,000，成交额 24,500，退款 500，手续费 24.5，卖方得 24,475.5。
func TestSettleWorkedExample(t *testing.T) {
	l, db := newLedger(t)
	alice, bob, buy, sell := workedExample(t, l)
	fee0 := sysAvailable(t, db, AccountFeeUSDT)

	require.NoError(t, l.SettleTrade(context.Background(), tradeBetween(buy, sell, false, btc/2)))

	require.Equal(t, Balance{Asset: "USDT", Available: 500 * usdt, Held: 0}, bal(t, l, alice, "USDT"))
	require.Equal(t, Balance{Asset: "BTC", Available: btc / 2, Held: 0}, bal(t, l, alice, "BTC"))
	require.Equal(t, Balance{Asset: "USDT", Available: 24_475_500_000, Held: 0}, bal(t, l, bob, "USDT"))
	require.Equal(t, Balance{Asset: "BTC", Available: 0, Held: 0}, bal(t, l, bob, "BTC"))
	require.Equal(t, fee0+24_500_000, sysAvailable(t, db, AccountFeeUSDT))

	for _, o := range []Order{order(t, l, buy), order(t, l, sell)} {
		require.Equal(t, StatusFilled, o.Status)
		require.Equal(t, btc/2, o.FilledQty)
		require.Zero(t, o.HeldRemaining)
	}
	var price, fee int64
	require.NoError(t, db.QueryRow(`SELECT price, fee FROM trades`).Scan(&price, &fee))
	require.Equal(t, 49_000*usdt, price, "maker's price")
	require.Equal(t, int64(24_500_000), fee)
	require.Equal(t, 6, count(t, db, `SELECT COUNT(*) FROM entries e JOIN journals j ON j.id = e.journal_id WHERE j.type = 'trade'`))
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM outbox WHERE JSON_EXTRACT(payload, '$.type') = 'TradeSettled'`))
	requireEntriesSumZero(t, db)
}

// TestSettleBuyerIsMaker: when the buyer is the maker the trade price is the buyer's limit, so the
// refund is 0 and that entry row is skipped (5 rows, not 6). Settling must not fail with a
// fake "insufficient funds" from an UPDATE by 0 (RowsAffected trap, TECH-SPEC §3.7).
// 买方是 maker 时成交价就是买方限价，退款为 0，这条分录不写（5 行不是 6 行）。
// 结算不能因为「加 0 的 UPDATE 影响 0 行」而误报余额不足（技术方案 §3.7 的坑）。
func TestSettleBuyerIsMaker(t *testing.T) {
	l, db := newLedger(t)
	alice, bob := newUser(t, l), newUser(t, l)
	fund(t, l, alice, 25_000*usdt, 0)
	fund(t, l, bob, 0, btc/2)
	buy := place(t, l, alice, "buy", 50_000*usdt, btc/2, "a")
	sell := place(t, l, bob, "sell", 49_000*usdt, btc/2, "b")

	require.NoError(t, l.SettleTrade(context.Background(), tradeBetween(buy, sell, true, btc/2)))

	require.Equal(t, Balance{Asset: "USDT", Available: 0, Held: 0}, bal(t, l, alice, "USDT"))
	require.Equal(t, 5, count(t, db, `SELECT COUNT(*) FROM entries e JOIN journals j ON j.id = e.journal_id WHERE j.type = 'trade'`))
	requireEntriesSumZero(t, db)
}

// TestSettleIdempotent: the settler may retry after an error; settling the same trade twice must
// move money once and keep one trades row (key trade:<id>; the repeat returns nil).
// 结算 goroutine 出错会重试；同一笔成交结算两次只能动一次钱、只有一行 trades（键 trade:<id>，重复返回 nil）。
func TestSettleIdempotent(t *testing.T) {
	l, db := newLedger(t)
	alice, _, buy, sell := workedExample(t, l)
	tr := tradeBetween(buy, sell, false, btc/2)

	require.NoError(t, l.SettleTrade(context.Background(), tr))
	require.NoError(t, l.SettleTrade(context.Background(), tr))

	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM trades`))
	require.Equal(t, btc/2, bal(t, l, alice, "BTC").Available)
	require.Equal(t, btc/2, order(t, l, buy).FilledQty)
}

// TestSettleReplayDifferentTrade: trade:<id> is the idempotency key, so a repeat with the SAME
// numbers is a safe no-op (nil). A repeat with different orders, qty or price under the same id
// is not a retry — it means the engine reused an id — so it must be ErrTradeMismatch, not a silent
// nil that would hide a fill that never got settled.
// trade:<id> 是幂等键，所以数字完全相同的重复是安全的空操作（nil）。同一个 id 但订单、数量或价格不同就不是重试，
// 而是引擎重复用了 id，必须返回 ErrTradeMismatch，不能悄悄返回 nil，否则会藏起一笔永远没结算的成交。
func TestSettleReplayDifferentTrade(t *testing.T) {
	l, db := newLedger(t)
	alice, bob, buy, sell := workedExample(t, l)
	ctx := context.Background()
	tr := tradeBetween(buy, sell, false, btc/4)
	require.NoError(t, l.SettleTrade(ctx, tr))
	require.NoError(t, l.SettleTrade(ctx, tr), "same numbers: plain retry")
	before := snapshot(t, l, db, alice, bob)

	cases := map[string]func(tr *Trade){
		"qty":        func(tr *Trade) { tr.Qty = btc / 8 },
		"price":      func(tr *Trade) { tr.Price += money.Tick },
		"buy order":  func(tr *Trade) { tr.BuyOrderID = ids.NewID() },
		"sell order": func(tr *Trade) { tr.SellOrderID = ids.NewID() },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			again := tr
			mutate(&again)
			require.ErrorIs(t, l.SettleTrade(ctx, again), ErrTradeMismatch)
		})
	}
	require.Equal(t, before, snapshot(t, l, db, alice, bob))
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM trades`))
}

// TestSettlePartial: two fills of 0.25 → partially_filled, then filled. This also guards the
// left-to-right trap: if `filled_qty = filled_qty + ?` ran before the status CASE, the first fill
// would already see 0.25 + 0.25 = qty and wrongly say "filled".
// 两次各成交 0.25 → 先 partially_filled，再 filled。这也防住了「从左到右赋值」的坑：
// 如果 filled_qty 先加，第一次成交时 CASE 就会看到 0.25 + 0.25 = qty，错误地标成 filled。
func TestSettlePartial(t *testing.T) {
	l, db := newLedger(t)
	alice, bob, buy, sell := workedExample(t, l)
	ctx := context.Background()

	require.NoError(t, l.SettleTrade(ctx, tradeBetween(buy, sell, false, btc/4)))
	b, s := order(t, l, buy), order(t, l, sell)
	require.Equal(t, StatusPartiallyFilled, b.Status)
	require.Equal(t, StatusPartiallyFilled, s.Status)
	require.Equal(t, btc/4, b.FilledQty)
	require.Equal(t, 12_500*usdt, b.HeldRemaining, "half the hold is left, at the buyer's limit")
	require.Equal(t, btc/4, s.HeldRemaining)
	require.Equal(t, Balance{Asset: "USDT", Available: 250 * usdt, Held: 12_500 * usdt}, bal(t, l, alice, "USDT"))

	require.NoError(t, l.SettleTrade(ctx, tradeBetween(buy, sell, false, btc/4)))
	b, s = order(t, l, buy), order(t, l, sell)
	require.Equal(t, StatusFilled, b.Status)
	require.Equal(t, StatusFilled, s.Status)
	require.Zero(t, b.HeldRemaining)
	require.Equal(t, Balance{Asset: "USDT", Available: 500 * usdt, Held: 0}, bal(t, l, alice, "USDT"))
	require.Equal(t, Balance{Asset: "USDT", Available: 24_475_500_000, Held: 0}, bal(t, l, bob, "USDT"))
	requireEntriesSumZero(t, db)
}

// moneySnapshot captures every balance a settlement could touch, so a rejected trade can be
// checked to have moved nothing. moneySnapshot 记下结算可能动到的所有余额，用来确认被拒的成交一分钱都没动。
type moneySnapshot struct {
	aliceUSDT, aliceBTC, bobUSDT, bobBTC Balance
	fee                                  int64
}

func snapshot(t *testing.T, l *Ledger, db *sql.DB, alice, bob int64) moneySnapshot {
	t.Helper()
	return moneySnapshot{bal(t, l, alice, "USDT"), bal(t, l, alice, "BTC"),
		bal(t, l, bob, "USDT"), bal(t, l, bob, "BTC"), sysAvailable(t, db, AccountFeeUSDT)}
}

// TestSettleRejectsMismatch: SettleTrade must not trust the engine's Trade fields. Every field that
// disagrees with the stored orders (or breaks the tick/lot rules) → ErrTradeMismatch, and no money,
// trade row or order row changes. The first two cases are the dangerous ones: with the old code a
// lower BuyLimitPrice left part of the buyer's hold stuck, a higher one took money from elsewhere.
// SettleTrade 不能相信引擎传来的 Trade 字段。任何一个字段和库里的订单对不上（或者不符合价格档位/手数规则）
// → ErrTradeMismatch，钱、成交记录、订单都不变。前两种最危险：旧代码里 BuyLimitPrice 偏低会让买方一部分冻结永远卡住，
// 偏高会从别处多扣钱。
func TestSettleRejectsMismatch(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(tr *Trade, alice, bob int64, buy, sell Order)
	}{
		{"buy limit lower than order price", func(tr *Trade, _, _ int64, _, _ Order) { tr.BuyLimitPrice -= money.Tick }},
		{"buy limit higher than order price", func(tr *Trade, _, _ int64, _, _ Order) { tr.BuyLimitPrice += money.Tick }},
		{"wrong buyer", func(tr *Trade, _, bob int64, _, _ Order) { tr.BuyerUserID = bob }},
		{"wrong seller", func(tr *Trade, alice, _ int64, _, _ Order) { tr.SellerUserID = alice }},
		{"sides swapped", func(tr *Trade, _, _ int64, buy, sell Order) {
			tr.BuyOrderID, tr.SellOrderID = sell.ID, buy.ID
		}},
		{"unknown order", func(tr *Trade, _, _ int64, _, _ Order) { tr.SellOrderID = ids.NewID() }},
		{"maker is not one of the orders", func(tr *Trade, _, _ int64, _, _ Order) { tr.MakerOrderID = ids.NewID() }},
		{"sub-lot qty", func(tr *Trade, _, _ int64, _, _ Order) { tr.Qty-- }},
		{"zero qty", func(tr *Trade, _, _ int64, _, _ Order) { tr.Qty = 0 }},
		{"qty above what is left", func(tr *Trade, _, _ int64, _, _ Order) { tr.Qty = btc }},
		{"price below sell limit", func(tr *Trade, _, _ int64, _, sell Order) { tr.Price = sell.Price - money.Tick }},
		{"price above buy limit", func(tr *Trade, _, _ int64, buy, _ Order) { tr.Price = buy.Price + money.Tick }},
		{"price off tick", func(tr *Trade, _, _ int64, _, _ Order) { tr.Price++ }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, db := newLedger(t)
			alice, bob, buy, sell := workedExample(t, l)
			before := snapshot(t, l, db, alice, bob)
			tr := tradeBetween(buy, sell, false, btc/2)
			c.mutate(&tr, alice, bob, buy, sell)

			err := l.SettleTrade(context.Background(), tr)
			require.ErrorIs(t, err, ErrTradeMismatch)

			require.Equal(t, before, snapshot(t, l, db, alice, bob), "no money may move")
			require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM trades`))
			require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'trade'`))
			require.Equal(t, buy, order(t, l, buy))
			require.Equal(t, sell, order(t, l, sell))
		})
	}
}

// TestSettleRejectsFillOnCancelledOrder: once an order is cancelled (ReleaseHold gave its hold
// back), a fill for it must be refused with ErrTradeMismatch: there is no hold left to pay from.
// Nothing moves and the order stays cancelled. In real life the single event channel (TECH-SPEC §5)
// makes this impossible; the check makes it impossible even if that ordering is ever broken.
// 订单撤销后（ReleaseHold 已经把冻结退回），再来一笔它的成交必须以 ErrTradeMismatch 拒绝：已经没有冻结可以付款。
// 什么都不动，订单保持 cancelled。正常情况下单一事件通道（技术方案 §5）保证不会发生；这项检查保证即使顺序被破坏也不会出错。
func TestSettleRejectsFillOnCancelledOrder(t *testing.T) {
	l, db := newLedger(t)
	alice, bob, buy, sell := workedExample(t, l)
	ctx := context.Background()
	require.NoError(t, l.ReleaseHold(ctx, releaseOf(buy, "user")))
	before := snapshot(t, l, db, alice, bob)

	err := l.SettleTrade(ctx, tradeBetween(buy, sell, false, btc/2))
	require.ErrorIs(t, err, ErrTradeMismatch)

	require.Equal(t, before, snapshot(t, l, db, alice, bob), "no money may move")
	b := order(t, l, buy)
	require.Equal(t, StatusCancelled, b.Status)
	require.Zero(t, b.FilledQty)
	require.Equal(t, StatusNew, order(t, l, sell).Status)
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM trades`))
	requireReconOK(t, l)
}

// TestUserTrades: each side sees the trade from its own point of view; only the seller pays a fee.
// 双方各自从自己的角度看到这笔成交；只有卖方有手续费。
func TestUserTrades(t *testing.T) {
	l, _ := newLedger(t)
	alice, bob, buy, sell := workedExample(t, l)
	ctx := context.Background()
	require.NoError(t, l.SettleTrade(ctx, tradeBetween(buy, sell, false, btc/4)))
	require.NoError(t, l.SettleTrade(ctx, tradeBetween(buy, sell, false, btc/4)))

	at, err := l.UserTrades(ctx, alice, 50)
	require.NoError(t, err)
	require.Len(t, at, 2)
	require.Equal(t, "buy", at[0].Side)
	require.Zero(t, at[0].Fee)
	require.Greater(t, at[0].ID, at[1].ID, "newest first")

	bt, err := l.UserTrades(ctx, bob, 1)
	require.NoError(t, err)
	require.Len(t, bt, 1, "limit respected")
	require.Equal(t, "sell", bt[0].Side)
	require.Equal(t, int64(12_250_000), bt[0].Fee) // 0.1% of 12,250 USDT
	require.Equal(t, 49_000*usdt, bt[0].Price)
}
