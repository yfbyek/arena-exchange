package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// requireReconOK runs Reconcile and fails the test with the mismatches if it isn't clean.
// requireReconOK 跑对账，不干净就把不一致项打印出来并让测试失败。
func requireReconOK(t *testing.T, l *Ledger) {
	t.Helper()
	rep, err := l.Reconcile(context.Background())
	require.NoError(t, err)
	require.Truef(t, rep.OK, "recon mismatches: %v", rep.Mismatches)
}

// totals returns Σ(available + held) per asset over ALL accounts, genesis included. Money only
// moves between accounts, so this must never change (it is 0, because genesis is −issued).
// totals 返回所有账户（含创世）每种资产的 Σ(可用 + 冻结)。钱只在账户间转移，所以它永远不变（为 0，因为创世是负的发行量）。
func totals(t *testing.T, db *sql.DB) map[string]int64 {
	t.Helper()
	rows, err := db.Query(`SELECT a.asset, SUM(b.available + b.held)
	                         FROM accounts a JOIN balances b ON b.account_id = a.id GROUP BY a.asset`)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var asset string
		var sum int64
		require.NoError(t, rows.Scan(&asset, &sum))
		out[asset] = sum
	}
	require.NoError(t, rows.Err())
	return out
}

// TestReconCleanAfterBurst (TECH-SPEC §12): 100 fauceted users, 1,000 random crossing order pairs
// placed and settled by 8 goroutines at once. Afterwards the system totals are unchanged and all
// five recon checks pass. Many orders stay partially filled, so check 3 (held == open orders'
// held_remaining) is exercised with real leftovers.
// 100 个领过水的用户，8 个 goroutine 同时下 1,000 对能成交的随机买卖单并结算。结束后系统总额不变，
// 五项对账全部通过。很多订单停在部分成交，所以第 3 项（冻结 == 挂单剩余冻结）是用真实的剩余量检验的。
func TestReconCleanAfterBurst(t *testing.T) {
	if testing.Short() {
		t.Skip("burst test skipped in -short mode")
	}
	l, db := newLedger(t)
	ctx := context.Background()
	users := make([]int64, 100)
	for i := range users {
		users[i] = newUser(t, l)
		require.NoError(t, l.Faucet(ctx, users[i], time.Now()))
	}
	before := totals(t, db)

	const pairs, workers = 1_000, 8
	jobs := make(chan int)
	errs := make(chan error, pairs)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(w), 42)) // fixed seeds: reproducible 固定种子，可复现
			for i := range jobs {
				if err := randomPair(ctx, l, rng, users, i); err != nil {
					errs <- err
				}
			}
		})
	}
	for i := range pairs {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	require.Equal(t, before, totals(t, db), "money was created or destroyed")
	require.Equal(t, pairs, count(t, db, `SELECT COUNT(*) FROM trades`))
	require.Greater(t, count(t, db, `SELECT COUNT(*) FROM orders WHERE status = 'partially_filled'`), 0,
		"want leftovers so recon check 3 is meaningful")
	requireEntriesSumZero(t, db)
	requireReconOK(t, l)
}

// randomPair places one sell and one crossing buy (buy limit ≥ sell price) for two different random
// users, with independent random quantities, then settles min(qty) at the maker's price.
// randomPair 为两个不同的随机用户各下一张能成交的卖单和买单（买方限价 ≥ 卖价），数量各自随机，
// 然后按 maker 价格结算 min(两边数量)。
func randomPair(ctx context.Context, l *Ledger, rng *rand.Rand, users []int64, i int) error {
	buyer := users[rng.IntN(len(users))]
	seller := users[rng.IntN(len(users))]
	for seller == buyer {
		seller = users[rng.IntN(len(users))]
	}
	sellPrice := (10_000 + rng.Int64N(10_000)) * money.Tick // 100.00 – 199.99 USDT
	buyPrice := sellPrice + rng.Int64N(500)*money.Tick      // up to 4.99 better 最多高 4.99
	sellQty := (1 + rng.Int64N(100)) * money.Lot            // 0.0001 – 0.01 BTC
	buyQty := (1 + rng.Int64N(100)) * money.Lot

	sell, _, err := l.PlaceOrder(ctx, PlaceOrderInput{OrderID: ids.NewID(), UserID: seller, Side: "sell",
		Price: sellPrice, Qty: sellQty, IdemKey: fmt.Sprintf("s-%d", i)})
	if err != nil {
		return fmt.Errorf("pair %d sell: %w", i, err)
	}
	buy, _, err := l.PlaceOrder(ctx, PlaceOrderInput{OrderID: ids.NewID(), UserID: buyer, Side: "buy",
		Price: buyPrice, Qty: buyQty, IdemKey: fmt.Sprintf("b-%d", i)})
	if err != nil {
		return fmt.Errorf("pair %d buy: %w", i, err)
	}
	if err := l.SettleTrade(ctx, tradeBetween(buy, sell, rng.IntN(2) == 0, min(buyQty, sellQty))); err != nil {
		return fmt.Errorf("pair %d settle: %w", i, err)
	}
	return nil
}

// TestReconDetectsTamper: change a balance or an order's held_remaining behind the ledger's back
// and recon must say not OK and name the account.
// 绕过账本直接改余额或订单的 held_remaining，对账必须报不通过，并指出是哪个账户。
func TestReconDetectsTamper(t *testing.T) {
	l, db := newLedger(t)
	ctx := context.Background()
	uid := newUser(t, l)
	require.NoError(t, l.Faucet(ctx, uid, time.Now()))
	o := place(t, l, uid, "buy", 100*usdt, btc/100, "x")
	requireReconOK(t, l)
	acct, err := l.accountID(ctx, l.db, uid, "USDT")
	require.NoError(t, err)

	// Check 1: balance no longer equals Σ entries. 第 1 项：余额不再等于分录合计。
	_, err = db.Exec(`UPDATE balances SET available = available + 1 WHERE account_id = ?`, acct)
	require.NoError(t, err)
	rep, err := l.Reconcile(ctx)
	require.NoError(t, err)
	require.False(t, rep.OK)
	require.True(t, anyContains(rep.Mismatches, fmt.Sprintf("account %d", acct)), "%v", rep.Mismatches)

	// Check 3: held no longer equals the open order's held_remaining. 第 3 项：冻结不再等于挂单剩余冻结。
	_, err = db.Exec(`UPDATE balances SET available = available - 1 WHERE account_id = ?`, acct)
	require.NoError(t, err)
	requireReconOK(t, l)
	_, err = db.Exec(`UPDATE orders SET held_remaining = held_remaining - 1 WHERE id = ?`, o.ID)
	require.NoError(t, err)
	rep, err = l.Reconcile(ctx)
	require.NoError(t, err)
	require.False(t, rep.OK)
	require.True(t, anyContains(rep.Mismatches, fmt.Sprintf("account %d", acct)), "%v", rep.Mismatches)
}

// TestReconDetectsUnbalancedEntries: an entry with no opposite side breaks check 2 (Σ per asset == 0).
// 一条没有对手方的分录会让第 2 项（每种资产合计为 0）失败。
func TestReconDetectsUnbalancedEntries(t *testing.T) {
	l, db := newLedger(t)
	// Use a fresh journal (id > 1) so testdb.Reset removes the bad entry; never touch seed journal 1.
	// 用一条新 journal（id > 1），这样 testdb.Reset 会清掉这条坏分录；不要碰种子 journal 1。
	res, err := db.Exec(`INSERT INTO journals (type, ref_type, ref_id, created_at) VALUES ('adjust', 'test', 'tamper', NOW(6))`)
	require.NoError(t, err)
	jid, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES (?, 5, 'USDT', 7, 'available')`, jid)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE balances SET available = available + 7 WHERE account_id = 5`)
	require.NoError(t, err)
	rep, err := l.Reconcile(context.Background())
	require.NoError(t, err)
	require.False(t, rep.OK)
	require.True(t, anyContains(rep.Mismatches, "asset USDT"), "%v", rep.Mismatches)
}

// anyContains reports whether some string in ss contains sub. anyContains 判断是否有字符串包含 sub。
func anyContains(ss []string, sub string) bool {
	for _, s := range ss {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// tamperJournal inserts a fresh journal (id > 1, so testdb.Reset cleans it up) with raw entries
// rows, bypassing move. Each entry is {account_id, asset, amount}, all in bucket available.
// tamperJournal 绕过 move，插入一条新 journal（id > 1，testdb.Reset 会清掉）和几条原始分录。
// 每条分录是 {account_id, asset, amount}，都记在 available 桶。
func tamperJournal(t *testing.T, db *sql.DB, entries ...[3]any) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO journals (type, ref_type, ref_id, created_at) VALUES ('adjust', 'test', 'tamper', NOW(6))`)
	require.NoError(t, err)
	jid, err := res.LastInsertId()
	require.NoError(t, err)
	for _, e := range entries {
		_, err := db.Exec(`INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES (?, ?, ?, ?, 'available')`,
			jid, e[0], e[1], e[2])
		require.NoError(t, err)
	}
	return jid
}

// TestReconDetectsWrongAssetAndOrphanEntries (check 4): an entry labelled BTC on the USDT fee
// account, and an entry pointing at an account that does not exist. Both journals balance per
// asset and the balances are adjusted to match the entries of the right asset, so checks 1–3
// see nothing; only check 4 can catch them.
// 第 4 项：一条记在 USDT 手续费账户上、资产却写成 BTC 的分录，以及一条指向不存在账户的分录。
// 两条 journal 按资产都平衡，余额也按正确资产的分录调好了，所以第 1–3 项看不出来，只有第 4 项能发现。
func TestReconDetectsWrongAssetAndOrphanEntries(t *testing.T) {
	l, db := newLedger(t)
	tamperJournal(t, db, [3]any{AccountFeeUSDT, "BTC", 7}, [3]any{AccountFaucetBTC, "BTC", -7})
	tamperJournal(t, db, [3]any{999_999, "USDT", 3}, [3]any{AccountFaucetUSDT, "USDT", -3})
	_, err := db.Exec(`UPDATE balances SET available = available - 7 WHERE account_id = ?`, AccountFaucetBTC)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE balances SET available = available - 3 WHERE account_id = ?`, AccountFaucetUSDT)
	require.NoError(t, err)

	rep, err := l.Reconcile(context.Background())
	require.NoError(t, err)
	require.False(t, rep.OK)
	require.True(t, anyContains(rep.Mismatches, fmt.Sprintf("asset BTC but account %d is USDT", AccountFeeUSDT)), "%v", rep.Mismatches)
	require.True(t, anyContains(rep.Mismatches, "account 999999 does not exist"), "%v", rep.Mismatches)
	require.Len(t, rep.Mismatches, 2, "checks 1–3 and 5 must stay quiet: %v", rep.Mismatches)
}

// TestReconDetectsUnbalancedJournal (check 5): two journals that are each off by 7 USDT but cancel
// out. The per-asset total is still 0 and the account's balance is unchanged, so only the
// per-journal check sees that each journal on its own created or destroyed money.
// 第 5 项：两条 journal 各差 7 USDT，但互相抵消。按资产的总和仍是 0，账户余额也没变，
// 只有按 journal 的检查能看出每一条自己凭空产生或消灭了钱。
func TestReconDetectsUnbalancedJournal(t *testing.T) {
	l, db := newLedger(t)
	j1 := tamperJournal(t, db, [3]any{AccountFeeUSDT, "USDT", 7})
	j2 := tamperJournal(t, db, [3]any{AccountFeeUSDT, "USDT", -7})

	rep, err := l.Reconcile(context.Background())
	require.NoError(t, err)
	require.False(t, rep.OK)
	require.True(t, anyContains(rep.Mismatches, fmt.Sprintf("journal %d: USDT entries sum to 7", j1)), "%v", rep.Mismatches)
	require.True(t, anyContains(rep.Mismatches, fmt.Sprintf("journal %d: USDT entries sum to -7", j2)), "%v", rep.Mismatches)
	require.Len(t, rep.Mismatches, 2, "%v", rep.Mismatches)
}
