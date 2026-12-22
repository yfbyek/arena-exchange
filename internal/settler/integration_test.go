package settler

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/internal/testdb"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// countingLedger is the real ledger plus a record of every SettleBatch size, so the test can prove
// that batching really happened. countingLedger 是真账本，外加记录每次 SettleBatch 的大小，用来证明确实批量了。
type countingLedger struct {
	*ledger.Ledger
	mu    sync.Mutex
	sizes []int
}

func (c *countingLedger) SettleBatch(ctx context.Context, ops []ledger.BatchOp) error {
	c.mu.Lock()
	c.sizes = append(c.sizes, len(ops))
	c.mu.Unlock()
	return c.Ledger.SettleBatch(ctx, ops)
}

// TestSettlerBatchesRealEngineAndMySQL runs the real engine and the real ledger (arena_test DB). 300
// random crossing orders from 6 users and 30 user cancels go through the engine while the settler is
// NOT running yet, so hundreds of trade, self-trade and cancel events pile up in the channel — the
// backlog of a load test. Then the settler starts and must settle them in batches. Checks:
//   - every cancel that got "ok" is already cancelled in MySQL when the reply arrives, read from
//     another connection: the reply came after the commit, never before;
//   - after the settler drains, MySQL's open orders equal the engine's book, side by side: no event was
//     lost, skipped or applied twice;
//   - all five reconciliation checks pass.
//
// 用真引擎和真账本（arena_test 库）跑。6 个用户的 300 张随机可成交订单和 30 次撤单先进引擎，此时结算还没启动，
// 所以几百个成交、防自成交和撤单事件堆在通道里——就像压测时的积压。然后启动结算，它必须批量处理。检查：
//   - 每个回复「成功」的撤单，在收到回复时从另一个连接读 MySQL 已经是 cancelled：回复在提交之后，绝不在之前；
//   - 结算排空后，MySQL 里的挂单和引擎订单簿逐边一致：没有事件丢失、跳过或执行两次；
//   - 五项对账全部通过。
func TestSettlerBatchesRealEngineAndMySQL(t *testing.T) {
	db := testdb.Open(t)
	l := ledger.New(db)
	ctx := context.Background()
	users := make([]int64, 6)
	for i := range users {
		users[i] = newTestUser(t, db, l)
		require.NoError(t, l.Faucet(ctx, users[i], time.Now()))
	}

	eng := engine.New(ids.NewID, 4096, 4096)
	engineDone := make(chan struct{})
	go func() { defer close(engineDone); eng.Run(ctx) }()

	rng := rand.New(rand.NewPCG(1, 2)) // fixed seed: the same orders every run 固定种子，每次同样的订单
	var placed []ledger.Order
	type cancelWait struct {
		order ledger.Order
		reply chan engine.CancelResult
	}
	var cancels []cancelWait
	for i := range 300 {
		side := "buy"
		if rng.IntN(2) == 0 {
			side = "sell"
		}
		price := (49_990 + rng.Int64N(21)) * money.Tick * 100 // 49,990.00 … 50,010.00, whole USDT
		o, _, err := l.PlaceOrder(ctx, ledger.PlaceOrderInput{OrderID: ids.NewID(), UserID: users[rng.IntN(len(users))],
			Side: side, Price: price, Qty: (1 + rng.Int64N(3)) * money.Lot, IdemKey: fmt.Sprintf("k%d", i)})
		require.NoError(t, err)
		eng.Commands() <- engine.PlaceCmd{Order: toEngineOrder(o)}
		placed = append(placed, o)
		if i%10 == 9 { // cancel an earlier order; it may already be filled 撤一张更早的单，可能已经成交
			target := placed[rng.IntN(len(placed))]
			reply := make(chan engine.CancelResult, 1)
			eng.Commands() <- engine.CancelCmd{OrderID: target.ID, UserID: target.UserID, Reply: reply}
			cancels = append(cancels, cancelWait{target, reply})
		}
	}
	// The engine handles commands in order, so once this snapshot answers, every command above has
	// been matched and its events are queued. 引擎按顺序处理命令，这个快照有回复时，上面的命令都已撮合、事件都已排队。
	view := make(chan engine.BookView, 1)
	eng.Commands() <- engine.SnapshotCmd{Depth: 1000, Reply: view}
	book := <-view
	require.Greater(t, len(eng.Events()), 50, "a real backlog to batch")

	// Each "ok" cancel is checked the moment its reply arrives. 每个「成功」的撤单在回复到达的那一刻检查。
	var wg sync.WaitGroup
	var okCancels atomic.Int64
	errs := make(chan error, len(cancels))
	for _, c := range cancels {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := <-c.reply
			if res.Err != nil {
				return // ErrNotFound: already filled or cancelled in the engine 引擎里已成交或已撤
			}
			okCancels.Add(1)
			var status string
			var held int64
			if err := db.QueryRow(`SELECT status, held_remaining FROM orders WHERE id = ?`, c.order.ID).
				Scan(&status, &held); err != nil {
				errs <- err
				return
			}
			if status != ledger.StatusCancelled || held != 0 {
				errs <- fmt.Errorf("order %d answered cancelled but MySQL has %s / held %d", c.order.ID, status, held)
			}
		}()
	}

	cl := &countingLedger{Ledger: l}
	settlerDone := runAsync(ctx, eng.Events(), cl, DefaultBackoff)
	close(eng.Commands()) // the engine finishes, closes Events, the settler drains and returns 引擎结束并关闭事件通道，结算排空后返回
	<-engineDone
	waitDone(t, settlerDone)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	cl.mu.Lock()
	sizes := append([]int(nil), cl.sizes...)
	cl.mu.Unlock()
	require.NotEmpty(t, sizes)
	require.Greater(t, sizes[0], 1, "the backlog was settled in batches")
	require.Positive(t, okCancels.Load(), "some cancels were really answered after a release")
	t.Logf("batch sizes %v, %d of %d cancels answered ok", sizes, okCancels.Load(), len(cancels))

	// MySQL's open orders == the engine's book, per side and price. MySQL 的挂单 == 引擎订单簿，按方向和价格逐档相等。
	require.Equal(t, levels(book.Bids), openLevels(t, db, "buy"))
	require.Equal(t, levels(book.Asks), openLevels(t, db, "sell"))
	rep, err := l.Reconcile(ctx)
	require.NoError(t, err)
	require.Truef(t, rep.OK, "recon mismatches: %v", rep.Mismatches)
}

// toEngineOrder mirrors api.ToEngineOrder (not imported, to keep the settler test independent of the
// HTTP layer). toEngineOrder 和 api.ToEngineOrder 一样（不导入，让结算测试不依赖 HTTP 层）。
func toEngineOrder(o ledger.Order) engine.Order {
	side := engine.Buy
	if o.Side == "sell" {
		side = engine.Sell
	}
	return engine.Order{ID: o.ID, UserID: o.UserID, Side: side, Price: o.Price, Remaining: o.Qty - o.FilledQty}
}

// newTestUser inserts a user and its two accounts, as registration does. newTestUser 像注册那样插入用户和两个账户。
func newTestUser(t *testing.T, db *sql.DB, l *ledger.Ledger) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO users (email, created_at) VALUES (?, ?)`,
		fmt.Sprintf("settler-%d@test.io", ids.NewID()), time.Now().UTC())
	require.NoError(t, err)
	uid, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, l.CreateUserAccounts(ctx, tx, uid))
	require.NoError(t, tx.Commit())
	return uid
}

// levels turns a book side into price → qty. levels 把订单簿一边转成「价格 → 数量」。
func levels(ls []engine.LevelView) map[int64]int64 {
	out := map[int64]int64{}
	for _, lv := range ls {
		out[lv.Price] = lv.Qty
	}
	return out
}

// openLevels sums MySQL's open orders of one side by price: Σ(qty − filled_qty).
// openLevels 按价格汇总 MySQL 里某一边挂单的 Σ(qty − filled_qty)。
func openLevels(t *testing.T, db *sql.DB, side string) map[int64]int64 {
	t.Helper()
	rows, err := db.Query(`SELECT price, SUM(qty - filled_qty) FROM orders
	                        WHERE side = ? AND status IN ('new', 'partially_filled') GROUP BY price`, side)
	require.NoError(t, err)
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var price, qty int64
		require.NoError(t, rows.Scan(&price, &qty))
		out[price] = qty
	}
	require.NoError(t, rows.Err())
	return out
}
