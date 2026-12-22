package ledger

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// These tests define SettleBatch (batch.go): many settler events in one transaction, with exactly the
// money result of applying them one by one. Each test ends with a full reconciliation.
// 这些测试定义了 SettleBatch（batch.go）：一个事务里执行很多结算事件，钱的结果和逐个执行完全一样。每个测试最后都对账。

func tradeOp(t Trade) BatchOp     { return BatchOp{Trade: &t} }
func releaseOp(r Release) BatchOp { return BatchOp{Release: &r} }

// threeWay sets up Alice buying 0.5 BTC @ 50,000 (holds 25,000 USDT) against two resting sells:
// Bob 0.2 @ 49,000 and Carol 0.1 @ 49,500. It returns the two fills and the release of Alice's last
// 0.2, in the order the engine would emit them. Nothing is settled yet.
// threeWay 搭好：Alice 以 50,000 买 0.5 BTC（冻结 25,000 USDT），对面两张卖单 Bob 0.2 @ 49,000、Carol 0.1 @ 49,500。
// 按引擎发出的顺序返回两笔成交和 Alice 剩余 0.2 的解冻。还没结算任何东西。
func threeWay(t *testing.T, l *Ledger) (alice, bob, carol int64, buy Order, ops []BatchOp) {
	t.Helper()
	alice, bob, carol = newUser(t, l), newUser(t, l), newUser(t, l)
	fund(t, l, alice, 25_000*usdt, 0)
	fund(t, l, bob, 0, btc)
	fund(t, l, carol, 0, btc)
	sellBob := place(t, l, bob, "sell", 49_000*usdt, btc/5, "bob")
	sellCarol := place(t, l, carol, "sell", 49_500*usdt, btc/10, "carol")
	buy = place(t, l, alice, "buy", 50_000*usdt, btc/2, "alice")
	rest := buy
	rest.FilledQty = btc/5 + btc/10 // what is left after both fills: 0.2 两笔成交后剩 0.2
	return alice, bob, carol, buy, []BatchOp{
		tradeOp(tradeBetween(buy, sellBob, false, btc/5)),
		tradeOp(tradeBetween(buy, sellCarol, false, btc/10)),
		releaseOp(releaseOf(rest, "user")),
	}
}

// TestSettleBatchMixedInOrder: two fills and then the cancel of the buyer's remainder, in ONE batch.
// The numbers are the same as settling them one by one (TECH-SPEC §3.3c, §3.3d). The release only
// matches the order's held_remaining AFTER both fills, so success also proves the order was kept;
// the reversed batch must fail and write nothing.
// 两笔成交再加买方剩余部分的撤单，放在**一个**批次里。数字和逐个结算完全一样。解冻金额只有在两笔成交**之后**
// 才等于订单的 held_remaining，所以成功本身就证明顺序没乱；倒过来的批次必须失败，且什么都不写。
func TestSettleBatchMixedInOrder(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	alice, bob, carol, buy, ops := threeWay(t, l)
	fee0 := sysAvailable(t, db, AccountFeeUSDT)

	reversed := []BatchOp{ops[2], ops[1], ops[0]}
	require.Error(t, l.SettleBatch(ctx, reversed), "release before the fills must not match")
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM journals WHERE type IN ('trade', 'release')`))

	require.NoError(t, l.SettleBatch(ctx, ops))

	// Alice: fills used 10,000 + 5,000 of the hold, paid 9,800 + 4,950 (refunds 200 + 50), the last
	// 10,000 is released. Alice：两笔用掉冻结 10,000 + 5,000，实付 9,800 + 4,950（退 200 + 50），最后 10,000 解冻。
	require.Equal(t, Balance{Asset: "USDT", Available: 10_250 * usdt, Held: 0}, bal(t, l, alice, "USDT"))
	require.Equal(t, Balance{Asset: "BTC", Available: btc * 3 / 10, Held: 0}, bal(t, l, alice, "BTC"))
	require.Equal(t, Balance{Asset: "USDT", Available: 9_790_200_000, Held: 0}, bal(t, l, bob, "USDT"))   // 9,800 − 9.8
	require.Equal(t, Balance{Asset: "USDT", Available: 4_945_050_000, Held: 0}, bal(t, l, carol, "USDT")) // 4,950 − 4.95
	require.Equal(t, Balance{Asset: "BTC", Available: btc * 8 / 10, Held: 0}, bal(t, l, bob, "BTC"))      // 1 − 0.2
	require.Equal(t, fee0+14_750_000, sysAvailable(t, db, AccountFeeUSDT))                                // 9.8 + 4.95
	got := order(t, l, buy)
	require.Equal(t, StatusCancelled, got.Status)
	require.Equal(t, btc*3/10, got.FilledQty)
	require.Zero(t, got.HeldRemaining)
	// One journal per event, as with SettleTrade / ReleaseHold. 每个事件一条 journal，和单个调用一样。
	require.Equal(t, 2, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'trade'`))
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'release'`))
	require.Equal(t, 3, count(t, db, `SELECT COUNT(*) FROM outbox WHERE JSON_EXTRACT(payload, '$.type') IN ('TradeSettled', 'HoldReleased')`))
	requireEntriesSumZero(t, db)
	requireReconOK(t, l)
}

// TestSettleBatchIdempotent: idempotency stays per event. The same trade and release twice inside one
// batch, then the whole batch replayed (as after a crash between commit and the settler moving on),
// then a batch that overlaps an earlier one: money moves exactly once.
// 幂等仍然按事件：同一批次里同一笔成交和同一个解冻各出现两次，然后整批重放（比如提交后、结算继续前崩溃），
// 再来一个和前面部分重叠的批次：钱只动一次。
func TestSettleBatchIdempotent(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	alice, bob, _, _, ops := threeWay(t, l)

	// Inside one batch: the repeat finds this transaction's own uncommitted journal row.
	// 同一批次里：重复的那次撞上本事务自己还没提交的 journal 行。
	require.NoError(t, l.SettleBatch(ctx, []BatchOp{ops[0], ops[0]}))
	afterFirst := snapshot(t, l, db, alice, bob)
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM trades`))

	// Overlapping batch: ops[0] again (already committed), then the rest, each twice.
	// 重叠的批次：ops[0] 再来一次（已提交过），然后其余的各两次。
	require.NoError(t, l.SettleBatch(ctx, []BatchOp{ops[0], ops[1], ops[1], ops[2], ops[2]}))
	done := snapshot(t, l, db, alice, bob)
	require.NotEqual(t, afterFirst, done)

	// Full replay of everything: nothing changes. 全部重放：什么都不变。
	require.NoError(t, l.SettleBatch(ctx, append(append([]BatchOp{}, ops...), ops...)))
	require.Equal(t, done, snapshot(t, l, db, alice, bob))
	require.Equal(t, 2, count(t, db, `SELECT COUNT(*) FROM trades`))
	require.Equal(t, 2, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'trade'`))
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'release'`))
	require.Equal(t, Balance{Asset: "USDT", Available: 10_250 * usdt, Held: 0}, bal(t, l, alice, "USDT"))

	// A replay with different numbers under a used trade id is still ErrTradeMismatch.
	// 用过的成交号配上不同的数字，仍然是 ErrTradeMismatch。
	bad := *ops[0].Trade
	bad.Qty = btc / 10
	require.ErrorIs(t, l.SettleBatch(ctx, []BatchOp{tradeOp(bad)}), ErrTradeMismatch)
	requireReconOK(t, l)
}

// TestSettleBatchBadEventRollsBackAll: one bad event (a trade the stored orders disagree with, or a
// release of an order that is no longer open) fails the WHOLE batch: the error says which op and still
// matches with errors.Is, and nothing of the batch is written — so the good events are not lost, they
// are simply still to do. Applied one by one afterwards (what the settler falls back to), the good ones
// commit and the bad one fails exactly as with SettleTrade / ReleaseHold.
// 一个坏事件（和库里订单对不上的成交，或已不在挂单状态的订单的解冻）让**整个**批次失败：错误说明是第几个 op，
// errors.Is 仍然能判断；批次里的东西一条都不写，所以好事件没有丢，只是还没做。之后逐个执行（结算 goroutine 的退路），
// 好的提交，坏的和 SettleTrade / ReleaseHold 单独调用时一模一样地失败。
func TestSettleBatchBadEventRollsBackAll(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	alice, bob, _, _, ops := threeWay(t, l)
	before := snapshot(t, l, db, alice, bob)

	badTrade := *ops[1].Trade
	badTrade.BuyLimitPrice += money.Tick // disagrees with the stored buy order 和库里的买单对不上
	batch := []BatchOp{ops[0], tradeOp(badTrade), ops[2]}

	err := l.SettleBatch(ctx, batch)
	require.ErrorIs(t, err, ErrTradeMismatch)
	require.Contains(t, err.Error(), "batch op 2 of 3")
	require.Equal(t, before, snapshot(t, l, db, alice, bob), "no money may move")
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM journals WHERE type IN ('trade', 'release')`))
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM trades`))

	// One by one: good, bad (same error as before), and the release can't match yet because the bad
	// fill never happened — exactly why the settler never skips ahead.
	// 逐个执行：好的成功，坏的报同样的错；解冻此时还对不上，因为坏的那笔没成交——这正是结算 goroutine 绝不跳过的原因。
	require.NoError(t, l.SettleTrade(ctx, *ops[0].Trade))
	require.ErrorIs(t, l.SettleTrade(ctx, badTrade), ErrTradeMismatch)
	require.NoError(t, l.SettleTrade(ctx, *ops[1].Trade)) // the correct event 正确的事件
	require.NoError(t, l.ReleaseHold(ctx, *ops[2].Release))
	require.Equal(t, Balance{Asset: "USDT", Available: 10_250 * usdt, Held: 0}, bal(t, l, alice, "USDT"))

	// A business error on a release inside a batch: the order is no longer open.
	// 批次里解冻的业务错误：订单已经不是挂单状态。
	err = l.SettleBatch(ctx, []BatchOp{ops[2]})
	require.NoError(t, err, "same release again: idempotent nil")
	other := *ops[2].Release
	other.OrderID = ops[0].Trade.SellOrderID // Bob's sell, already filled Bob 的卖单，已完全成交
	other.UserID, other.Side, other.LimitPrice, other.RemainingQty = bob, "sell", 49_000*usdt, 0
	err = l.SettleBatch(ctx, []BatchOp{releaseOp(other)})
	require.ErrorIs(t, err, ErrOrderNotOpen)
	requireReconOK(t, l)
}

// TestSettleBatchEmptyOp: an op with neither (or both) Trade and Release is refused, nothing written.
// 既没有 Trade 也没有 Release（或两者都有）的 op 被拒绝，什么都不写。
func TestSettleBatchEmptyOp(t *testing.T) {
	l, db := newLedger(t)
	_, _, _, _, ops := threeWay(t, l)
	both := BatchOp{Trade: ops[0].Trade, Release: ops[2].Release}
	require.Error(t, l.SettleBatch(context.Background(), []BatchOp{ops[0], {}}))
	require.Error(t, l.SettleBatch(context.Background(), []BatchOp{both}))
	require.Equal(t, 0, count(t, db, `SELECT COUNT(*) FROM trades`))
	requireReconOK(t, l)
}

// TestSettleBatchWithConcurrentOrders: batches lock their rows in the global order (accounts
// ascending, then orders ascending), so they can run while API-style PlaceOrder and ReleaseHold
// transactions hit the same users' balances rows without any deadlock error. 20 users; 10 batches of
// 20 crossing fills are settled while 8 goroutines place and reject-release 400 orders on the same
// accounts. Every call must succeed and recon must be clean.
// 批次按全局顺序加锁（先账户从小到大，再订单从小到大），所以在接口那样的 PlaceOrder、ReleaseHold 事务同时改
// 同一批用户余额行时也不会出现死锁错误。20 个用户；结算 10 批、每批 20 笔成交的同时，8 个 goroutine 在同样的
// 账户上下单并以 rejected 解冻 400 张单。每次调用都必须成功，对账必须干净。
func TestSettleBatchWithConcurrentOrders(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	users := make([]int64, 20)
	for i := range users {
		users[i] = newUser(t, l)
		fund(t, l, users[i], 100_000*usdt, 10*btc)
	}
	price, qty := 50_000*usdt, money.Lot
	var batches [][]BatchOp
	for b := range 10 {
		var ops []BatchOp
		for i := range 20 {
			// Buyer and seller rotate, so each batch touches most accounts in no sorted order. Their
			// indexes differ by 6i+3, an odd number, so they are never the same user.
			// 买卖双方轮换，每批都乱序碰到大多数账户。两者下标相差 6i+3（奇数），所以永远不是同一个用户。
			buyer, seller := users[(b+i)%20], users[(b+i*7+3)%20]
			sell := place(t, l, seller, "sell", price, qty, fmt.Sprintf("s-%d-%d", b, i))
			buy := place(t, l, buyer, "buy", price, qty, fmt.Sprintf("b-%d-%d", b, i))
			ops = append(ops, tradeOp(tradeBetween(buy, sell, i%2 == 0, qty)))
		}
		batches = append(batches, ops)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 1000)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for _, ops := range batches {
			if err := l.SettleBatch(ctx, ops); err != nil {
				errs <- fmt.Errorf("batch: %w", err)
			}
		}
	}()
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				uid := users[(g*3+i)%20]
				o, _, err := l.PlaceOrder(ctx, PlaceOrderInput{OrderID: ids.NewID(), UserID: uid, Side: "buy",
					Price: 40_000 * usdt, Qty: money.Lot, IdemKey: fmt.Sprintf("c-%d-%d", g, i)})
				if err != nil {
					errs <- fmt.Errorf("place: %w", err)
					continue
				}
				if err := l.ReleaseHold(ctx, Release{OrderID: o.ID, UserID: uid, Side: "buy",
					LimitPrice: o.Price, RemainingQty: o.Qty, Reason: "rejected"}); err != nil {
					errs <- fmt.Errorf("release: %w", err)
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	var all []error
	for err := range errs {
		all = append(all, err)
	}
	require.NoError(t, errors.Join(all...))
	require.Equal(t, 200, count(t, db, `SELECT COUNT(*) FROM trades`))
	require.Equal(t, 400, count(t, db, `SELECT COUNT(*) FROM orders WHERE status = 'rejected'`))
	requireEntriesSumZero(t, db)
	requireReconOK(t, l)
}
