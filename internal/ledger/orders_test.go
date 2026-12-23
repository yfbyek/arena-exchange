package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// place is a short way to place an order with a fresh id. place 用新 id 下一张单的简写。
func place(t *testing.T, l *Ledger, uid int64, side string, price, qty int64, key string) Order {
	t.Helper()
	o, replay, err := l.PlaceOrder(context.Background(), PlaceOrderInput{
		OrderID: ids.NewID(), UserID: uid, Side: side, Price: price, Qty: qty, IdemKey: key,
	})
	require.NoError(t, err)
	require.False(t, replay)
	return o
}

// TestConcurrentHolds (GUIDE Step 6): the user has exactly enough USDT for 50 one-lot orders at
// price 1.00 (quote = 100 ticks × 1 lot = 100 micro-USDT each). 100 goroutines place one order each
// with distinct keys. Exactly 50 must succeed and 50 get ErrInsufficientFunds — never 51 — because
// the conditional UPDATE checks and debits in one locked statement.
// 用户的 USDT 正好够 50 张「价格 1.00、数量 1 手」的买单（每张冻结 100 微 USDT）。
// 100 个 goroutine 用不同的键各下一张。必须恰好 50 成功、50 余额不足，绝不会 51，
// 因为条件更新在同一条加锁语句里完成检查和扣款。
func TestConcurrentHolds(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	price, qty := 1*usdt, money.Lot // 1.00 USDT, 0.0001 BTC
	perOrder := money.Quote(price, qty)
	require.Equal(t, int64(100), perOrder)
	fund(t, l, uid, 50*perOrder, 0)

	var ok, insufficient atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, 100)
	for i := range 100 {
		wg.Go(func() {
			_, _, err := l.PlaceOrder(context.Background(), PlaceOrderInput{
				OrderID: ids.NewID(), UserID: uid, Side: "buy", Price: price, Qty: qty,
				IdemKey: fmt.Sprintf("k-%d", i),
			})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ErrInsufficientFunds):
				insufficient.Add(1)
			default:
				errs <- err // anything else (e.g. a deadlock) is a real failure 其他错误（比如死锁）都算失败
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("unexpected error: %v", err)
	}
	require.Equal(t, int64(50), ok.Load())
	require.Equal(t, int64(50), insufficient.Load())
	require.Equal(t, Balance{Asset: "USDT", Available: 0, Held: 50 * perOrder}, bal(t, l, uid, "USDT"))
	require.Equal(t, 50, count(t, db, `SELECT COUNT(*) FROM orders WHERE user_id = ?`, uid))
	require.Equal(t, 50, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'hold'`))
	require.Equal(t, 50, count(t, db, `SELECT COUNT(*) FROM outbox`))
	requireEntriesSumZero(t, db)
}

// TestPlaceOrderHolds: a buy holds Quote(price, qty) USDT, a sell holds qty BTC; held_remaining
// equals that amount and status is "new".
// 买单冻结 Quote(price, qty) USDT，卖单冻结 qty BTC；held_remaining 等于冻结额，状态为 new。
func TestPlaceOrderHolds(t *testing.T) {
	l, _ := newLedger(t)
	uid := newUser(t, l)
	require.NoError(t, l.Faucet(context.Background(), uid, nowUTC()))

	buy := place(t, l, uid, "buy", 50_000*usdt, btc/10, "b1") // 0.1 BTC @ 50,000 → 5,000 USDT
	require.Equal(t, 5_000*usdt, buy.HeldRemaining)
	require.Equal(t, "new", buy.Status)
	sell := place(t, l, uid, "sell", 60_000*usdt, btc/4, "s1") // holds 0.25 BTC
	require.Equal(t, btc/4, sell.HeldRemaining)

	require.Equal(t, Balance{Asset: "USDT", Available: 5_000 * usdt, Held: 5_000 * usdt}, bal(t, l, uid, "USDT"))
	require.Equal(t, Balance{Asset: "BTC", Available: btc * 3 / 4, Held: btc / 4}, bal(t, l, uid, "BTC"))
}

// TestPlaceOrderIdempotent: the same Idempotency-Key twice → one journal, one hold, and the second
// call returns the original order with replay=true (even though the API minted a new order id).
// 同一个幂等键调用两次 → 只有一条 journal、一次冻结，第二次返回原订单且 replay=true（即使接口生成了新的订单号）。
func TestPlaceOrderIdempotent(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	require.NoError(t, l.Faucet(context.Background(), uid, nowUTC()))
	in := PlaceOrderInput{OrderID: ids.NewID(), UserID: uid, Side: "buy", Price: 100 * usdt, Qty: btc / 100, IdemKey: "same"}

	first, replay, err := l.PlaceOrder(context.Background(), in)
	require.NoError(t, err)
	require.False(t, replay)

	in.OrderID = ids.NewID() // a retried HTTP request gets a new id from the API 重试的请求会拿到新的订单号
	second, replay, err := l.PlaceOrder(context.Background(), in)
	require.NoError(t, err)
	require.True(t, replay)
	require.Equal(t, first, second)

	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'hold'`))
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM orders`))
	require.Equal(t, money.Quote(100*usdt, btc/100), bal(t, l, uid, "USDT").Held)
}

// TestPlaceOrderReplayDifferentBody (Review Focus 4): same key, different price → the original
// order comes back unchanged and only the first hold exists. The key wins over the body.
// 同一个键、不同价格 → 返回原订单不变，只有第一次的冻结。以键为准，不看请求体。
func TestPlaceOrderReplayDifferentBody(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	require.NoError(t, l.Faucet(context.Background(), uid, nowUTC()))
	ctx := context.Background()

	first, _, err := l.PlaceOrder(ctx, PlaceOrderInput{OrderID: ids.NewID(), UserID: uid, Side: "buy",
		Price: 100 * usdt, Qty: btc / 100, IdemKey: "k"})
	require.NoError(t, err)
	second, replay, err := l.PlaceOrder(ctx, PlaceOrderInput{OrderID: ids.NewID(), UserID: uid, Side: "buy",
		Price: 200 * usdt, Qty: btc / 10, IdemKey: "k"})
	require.NoError(t, err)
	require.True(t, replay)
	require.Equal(t, first, second)
	require.Equal(t, 100*usdt, second.Price)
	require.Equal(t, money.Quote(100*usdt, btc/100), bal(t, l, uid, "USDT").Held, "only one hold")
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM orders`))
}

// TestPlaceOrderKeysAreNamespaced: two users using the same Idempotency-Key get two orders,
// because the ledger stores order:<user_id>:<key> (TECH-SPEC §3.5).
// 两个用户用同一个幂等键会得到两张单，因为账本存的是 order:<用户>:<键>。
func TestPlaceOrderKeysAreNamespaced(t *testing.T) {
	l, db := newLedger(t)
	a, b := newUser(t, l), newUser(t, l)
	require.NoError(t, l.Faucet(context.Background(), a, nowUTC()))
	require.NoError(t, l.Faucet(context.Background(), b, nowUTC()))
	place(t, l, a, "sell", 100*usdt, btc/100, "dup")
	place(t, l, b, "sell", 100*usdt, btc/100, "dup")
	require.Equal(t, 2, count(t, db, `SELECT COUNT(*) FROM orders`))
}

// TestPlaceOrderRollsBackOnInsufficient: not enough funds → ErrInsufficientFunds, and nothing is
// left behind — no order row, no journal, no entries, no outbox — because it is one transaction.
// 余额不足 → ErrInsufficientFunds，而且什么都不留下（没有订单、journal、分录、outbox），因为这是一个事务。
func TestPlaceOrderRollsBackOnInsufficient(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	fund(t, l, uid, 99, 0) // one micro-USDT short of a 100-micro order 比一张 100 微的单少 1
	entries0 := count(t, db, `SELECT COUNT(*) FROM entries`)

	_, _, err := l.PlaceOrder(context.Background(), PlaceOrderInput{OrderID: ids.NewID(), UserID: uid,
		Side: "buy", Price: 1 * usdt, Qty: money.Lot, IdemKey: "poor"})
	require.ErrorIs(t, err, ErrInsufficientFunds)

	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM orders`))
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM journals WHERE idempotency_key = ?`,
		fmt.Sprintf("order:%d:poor", uid)))
	require.Equal(t, entries0, count(t, db, `SELECT COUNT(*) FROM entries`))
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM outbox`))
	require.Equal(t, Balance{Asset: "USDT", Available: 99}, bal(t, l, uid, "USDT"))

	// The key was not burned: a retry after topping up succeeds. 键没有被占用：补钱后重试能成功。
	fund(t, l, uid, 1, 0)
	place(t, l, uid, "buy", 1*usdt, money.Lot, "poor")
}

// TestOrderQueries: OrderByID hides other users' orders (ErrOrderNotFound), UserOrders("open")
// returns new + partially_filled only, OpenOrders lists every user's open orders by id.
// OrderByID 不返回别人的订单；UserOrders("open") 只返回 new 和 partially_filled；OpenOrders 按 id 列出所有人的挂单。
func TestOrderQueries(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	a, b := newUser(t, l), newUser(t, l)
	require.NoError(t, l.Faucet(ctx, a, nowUTC()))
	require.NoError(t, l.Faucet(ctx, b, nowUTC()))
	o1 := place(t, l, a, "buy", 100*usdt, btc/100, "1")
	o2 := place(t, l, a, "sell", 100*usdt, btc/100, "2")
	o3 := place(t, l, b, "sell", 100*usdt, btc/100, "3")
	_, err := db.Exec(`UPDATE orders SET status = 'filled' WHERE id = ?`, o2.ID)
	require.NoError(t, err)

	got, err := l.OrderByID(ctx, o1.ID, a)
	require.NoError(t, err)
	require.Equal(t, o1, got)
	_, err = l.OrderByID(ctx, o1.ID, b)
	require.ErrorIs(t, err, ErrOrderNotFound, "someone else's order looks like it doesn't exist")

	open, err := l.UserOrders(ctx, a, "open", 0)
	require.NoError(t, err)
	require.Len(t, open, 1)
	require.Equal(t, o1.ID, open[0].ID)
	all, err := l.UserOrders(ctx, a, "", 0)
	require.NoError(t, err)
	require.Len(t, all, 2)

	everyone, err := l.OpenOrders(ctx)
	require.NoError(t, err)
	require.Len(t, everyone, 2)
	require.Equal(t, []int64{o1.ID, o3.ID}, []int64{everyone[0].ID, everyone[1].ID})
}

// TestUserOrdersLimit: limit > 0 keeps only the newest `limit` orders that match status, and the cut
// comes after the filters (user and status); limit <= 0 means no limit, which is what GET /v1/orders
// without ?limit= asks for.
// limit > 0 时只留下符合 status 的最新 limit 张，先过滤（用户和状态）再截断；limit <= 0 表示不限，
// GET /v1/orders 不带 ?limit= 时就是这样调用的。
func TestUserOrdersLimit(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	a, b := newUser(t, l), newUser(t, l)
	require.NoError(t, l.Faucet(ctx, a, nowUTC()))
	require.NoError(t, l.Faucet(ctx, b, nowUTC()))
	o1 := place(t, l, a, "buy", 100*usdt, btc/100, "1").ID
	o2 := place(t, l, a, "buy", 100*usdt, btc/100, "2").ID
	o3 := place(t, l, a, "buy", 100*usdt, btc/100, "3").ID
	// The newest order of all belongs to b, and a's newest (o3) is no longer open. So a limit applied
	// before the filters would return the wrong rows, or none.
	// 全表最新的一张是 b 的，a 最新的一张（o3）已经不是挂单。所以如果先截断再过滤，结果会不对，甚至是空的。
	place(t, l, b, "buy", 100*usdt, btc/100, "4")
	_, err := db.Exec(`UPDATE orders SET status = 'filled' WHERE id = ?`, o3)
	require.NoError(t, err)

	cases := []struct {
		name   string
		status string
		limit  int
		want   []int64 // order IDs, newest first 订单号，最新的在前
	}{
		{"no limit, every status", "", 0, []int64{o3, o2, o1}},
		{"negative limit is no limit too", "", -1, []int64{o3, o2, o1}},
		{"limit 1, every status: a's newest, not b's", "", 1, []int64{o3}},
		{"limit 2, every status", "", 2, []int64{o3, o2}},
		{"limit equal to the row count", "", 3, []int64{o3, o2, o1}},
		{"limit above the row count", "", 200, []int64{o3, o2, o1}},
		{"no limit, open", "open", 0, []int64{o2, o1}},
		{"limit 1, open: the newest open one, not the newest", "open", 1, []int64{o2}},
		{"limit 1, exact status", "filled", 1, []int64{o3}},
		{"limit 1, status nobody has", "cancelled", 1, []int64{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			orders, err := l.UserOrders(ctx, a, c.status, c.limit)
			require.NoError(t, err)
			got := []int64{}
			for _, o := range orders {
				require.Equal(t, a, o.UserID)
				got = append(got, o.ID)
			}
			require.Equal(t, c.want, got)
		})
	}
}

// TestPlaceOrderValidates: the ledger re-checks its input even though the API already did (defence
// in depth). Bad price/qty → the money.Err* error; bad side or key → ErrInvalidOrder. Either way
// nothing is written: no journal, no order, no hold.
// 账本会再检查一遍输入（纵深防御），即使接口已经查过。价格/数量不对 → money.Err*；方向或键不对 → ErrInvalidOrder。
// 无论哪种都不写任何东西：没有 journal、订单和冻结。
func TestPlaceOrderValidates(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	require.NoError(t, l.Faucet(context.Background(), uid, nowUTC()))
	journals0 := count(t, db, `SELECT COUNT(*) FROM journals`)
	good := PlaceOrderInput{UserID: uid, Side: "buy", Price: 100 * usdt, Qty: money.Lot, IdemKey: "k"}

	cases := []struct {
		name   string
		mutate func(in *PlaceOrderInput)
		want   error
	}{
		{"1-sat buy", func(in *PlaceOrderInput) { in.Qty = 1 }, money.ErrInvalidLot},
		{"zero qty", func(in *PlaceOrderInput) { in.Qty = 0 }, money.ErrOutOfBounds},
		{"qty over max", func(in *PlaceOrderInput) { in.Qty = money.MaxQty + money.Lot }, money.ErrOutOfBounds},
		{"price off tick", func(in *PlaceOrderInput) { in.Price++ }, money.ErrInvalidTick},
		{"zero price", func(in *PlaceOrderInput) { in.Price = 0 }, money.ErrOutOfBounds},
		{"bad side", func(in *PlaceOrderInput) { in.Side = "BUY" }, ErrInvalidOrder},
		{"empty key", func(in *PlaceOrderInput) { in.IdemKey = "" }, ErrInvalidOrder},
		{"65-char key", func(in *PlaceOrderInput) { in.IdemKey = strings.Repeat("k", 65) }, ErrInvalidOrder},
		{"65-char client order id", func(in *PlaceOrderInput) { in.ClientOrderID = strings.Repeat("c", 65) }, ErrInvalidOrder},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := good
			in.OrderID = ids.NewID()
			c.mutate(&in)
			_, _, err := l.PlaceOrder(context.Background(), in)
			require.ErrorIs(t, err, c.want)
		})
	}
	require.Equal(t, journals0, count(t, db, `SELECT COUNT(*) FROM journals`), "nothing written")
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM orders`))
	require.Zero(t, bal(t, l, uid, "USDT").Held)

	// The limits are inclusive: a 64-char key is fine. 上限包含边界：64 个字符的键可以用。
	in := good
	in.OrderID, in.IdemKey = ids.NewID(), strings.Repeat("k", 64)
	_, _, err := l.PlaceOrder(context.Background(), in)
	require.NoError(t, err)
}

// TestPlaceOrderDuplicateOrderID: a second order with an id that is already stored (different
// Idempotency-Key, no client_order_id) hits orders' PRIMARY key. That is an id-generator bug, not
// the client's fault, so it must come back as a real error — not ErrClientOrderIDTaken — and leave
// nothing behind.
// 第二张单用了库里已有的订单号（幂等键不同、没有 client_order_id），撞的是 orders 的主键。
// 这是 ID 生成器的 bug，不是客户端的错，所以必须返回真正的错误而不是 ErrClientOrderIDTaken，并且什么都不留下。
func TestPlaceOrderDuplicateOrderID(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	require.NoError(t, l.Faucet(context.Background(), uid, nowUTC()))
	first := place(t, l, uid, "buy", 100*usdt, btc/100, "a")

	_, _, err := l.PlaceOrder(context.Background(), PlaceOrderInput{OrderID: first.ID, UserID: uid,
		Side: "buy", Price: 100 * usdt, Qty: btc / 100, IdemKey: "b"})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrClientOrderIDTaken)
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM orders`))
	require.Equal(t, first.HeldRemaining, bal(t, l, uid, "USDT").Held, "the second hold rolled back")
}

// TestMaxID: MaxID is 0 on an empty exchange and otherwise the largest id over orders AND trades,
// whichever table holds it. ids.EnsureAbove(MaxID) at startup then keeps new ids above both.
// 空交易所的 MaxID 是 0；否则是 orders 和 trades 两张表里最大的 id，不管在哪张表。
// 启动时调 ids.EnsureAbove(MaxID)，新 id 就一定比两张表里的都大。
func TestMaxID(t *testing.T) {
	l, _ := newLedger(t)
	ctx := context.Background()
	got, err := l.MaxID(ctx)
	require.NoError(t, err)
	require.Zero(t, got)

	_, _, buy, sell := workedExample(t, l)
	tr := tradeBetween(buy, sell, false, btc/2) // trade id minted after both orders 成交号在两张单之后生成
	require.NoError(t, l.SettleTrade(ctx, tr))
	got, err = l.MaxID(ctx)
	require.NoError(t, err)
	require.Equal(t, tr.ID, got, "largest id is in trades")

	uid := newUser(t, l)
	fund(t, l, uid, 0, btc)
	big := tr.ID + 1_000_000
	_, _, err = l.PlaceOrder(ctx, PlaceOrderInput{OrderID: big, UserID: uid, Side: "sell",
		Price: 100 * usdt, Qty: btc / 100, IdemKey: "big"})
	require.NoError(t, err)
	got, err = l.MaxID(ctx)
	require.NoError(t, err)
	require.Equal(t, big, got, "largest id is in orders")
}

// TestPlaceOrderClientOrderIDTaken: UNIQUE (user_id, client_order_id). The same client_order_id
// under a different Idempotency-Key → ErrClientOrderIDTaken and the second hold rolls back; the
// same key just replays; another user may use the same client_order_id. The id here even contains
// " for key 'PRIMARY'", to prove duplicateKeyName reads the real index name from the end of the
// MySQL message, not from the user's value.
// 唯一键 (user_id, client_order_id)。同一个 client_order_id 配不同幂等键 → ErrClientOrderIDTaken，第二次冻结回滚；
// 同一个幂等键只是重放；别的用户可以用同一个 client_order_id。这里的 id 里甚至带着 " for key 'PRIMARY'"，
// 证明 duplicateKeyName 是从 MySQL 消息末尾读真正的索引名，而不是读用户的值。
func TestPlaceOrderClientOrderIDTaken(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	a, b := newUser(t, l), newUser(t, l)
	require.NoError(t, l.Faucet(ctx, a, nowUTC()))
	require.NoError(t, l.Faucet(ctx, b, nowUTC()))
	clientID := "c1' for key 'PRIMARY'"
	in := PlaceOrderInput{OrderID: ids.NewID(), UserID: a, Side: "buy", Price: 100 * usdt, Qty: btc / 100,
		ClientOrderID: clientID, IdemKey: "first"}
	first, _, err := l.PlaceOrder(ctx, in)
	require.NoError(t, err)
	require.Equal(t, clientID, first.ClientOrderID)

	again := in
	again.OrderID, again.IdemKey = ids.NewID(), "second"
	_, _, err = l.PlaceOrder(ctx, again)
	require.ErrorIs(t, err, ErrClientOrderIDTaken)
	require.Equal(t, first.HeldRemaining, bal(t, l, a, "USDT").Held, "the second hold rolled back")
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM journals WHERE idempotency_key = ?`,
		fmt.Sprintf("order:%d:second", a)), "key not burned")

	replayIn := in
	replayIn.OrderID = ids.NewID()
	replayed, replay, err := l.PlaceOrder(ctx, replayIn)
	require.NoError(t, err)
	require.True(t, replay, "same Idempotency-Key is a replay, not a clash")
	require.Equal(t, first, replayed)

	other := in
	other.OrderID, other.UserID = ids.NewID(), b
	_, _, err = l.PlaceOrder(ctx, other)
	require.NoError(t, err, "client_order_id is unique per user only")
	require.Equal(t, 2, count(t, db, `SELECT COUNT(*) FROM orders`))
}
