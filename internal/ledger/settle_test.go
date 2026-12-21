package ledger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/ids"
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

// TestSettleKeepsCancelled: a fill that arrives for an order already marked cancelled updates the
// quantities but never "un-cancels" it (status CASE keeps 'cancelled', TECH-SPEC §6.3).
// 已标成 cancelled 的订单再收到成交：数量照常更新，但状态绝不会「取消撤单」（CASE 保持 cancelled）。
func TestSettleKeepsCancelled(t *testing.T) {
	l, db := newLedger(t)
	_, _, buy, sell := workedExample(t, l)
	_, err := db.Exec(`UPDATE orders SET status = 'cancelled' WHERE id = ?`, buy.ID)
	require.NoError(t, err)

	require.NoError(t, l.SettleTrade(context.Background(), tradeBetween(buy, sell, false, btc/2)))

	b := order(t, l, buy)
	require.Equal(t, StatusCancelled, b.Status)
	require.Equal(t, btc/2, b.FilledQty)
	require.Equal(t, StatusFilled, order(t, l, sell).Status)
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
