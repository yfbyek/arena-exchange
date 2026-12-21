package ledger

// Test helpers shared by every ledger test file. They talk to the real arena_test MySQL
// (internal/testdb), because the things we want to prove — row locks, unique keys,
// CHECK constraints, RowsAffected — only exist in a real database.
//
// 所有账本测试共用的辅助函数。它们连真实的 arena_test MySQL（internal/testdb），
// 因为我们要证明的东西（行锁、唯一键、CHECK 约束、RowsAffected）只有真数据库里才有。

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/testdb"
)

// Smallest-unit constants that make test numbers readable.
// 让测试里的数字好读的最小单位常量。
const (
	usdt int64 = 1_000_000   // 1 USDT in micro-USDT
	btc  int64 = 100_000_000 // 1 BTC in sat
)

// emailSeq keeps test e-mails unique inside one test run. 让同一次运行里的测试邮箱不重复。
var emailSeq atomic.Int64

// newLedger opens arena_test (already reset by testdb.Open) and wraps it in a Ledger.
// newLedger 打开 arena_test（testdb.Open 已经清过数据）并包成 Ledger。
func newLedger(t *testing.T) (*Ledger, *sql.DB) {
	t.Helper()
	db := testdb.Open(t)
	return New(db), db
}

// newUser inserts a users row and its USDT + BTC main accounts in one transaction,
// the same way registration will. Returns the user id.
// newUser 在一个事务里插入用户和它的 USDT、BTC 主账户，和注册接口的做法一样。返回用户 id。
func newUser(t *testing.T, l *Ledger) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := l.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (email, created_at) VALUES (?, ?)`,
		fmt.Sprintf("u%d-%d@test.io", time.Now().UnixNano(), emailSeq.Add(1)), time.Now().UTC())
	require.NoError(t, err)
	uid, err := res.LastInsertId()
	require.NoError(t, err)
	require.NoError(t, l.CreateUserAccounts(ctx, tx, uid))
	require.NoError(t, tx.Commit())
	return uid
}

// fund gives a user an exact amount from the faucet accounts through a normal double-entry
// 'adjust' journal, so tests can set up precise balances and recon stays clean.
// fund 通过一条正常的复式 adjust 分录，从水龙头账户给用户转入精确金额，
// 方便测试设置余额，对账也依然干净。
func fund(t *testing.T, l *Ledger, userID, usdtAmt, btcAmt int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := l.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	jid, dup, err := insertJournal(ctx, tx, "adjust", "test", fmt.Sprint(userID),
		fmt.Sprintf("test-fund:%d:%d", userID, time.Now().UnixNano()))
	require.NoError(t, err)
	require.False(t, dup)
	uUSDT, err := l.accountID(ctx, tx, userID, "USDT")
	require.NoError(t, err)
	uBTC, err := l.accountID(ctx, tx, userID, "BTC")
	require.NoError(t, err)
	require.NoError(t, lockAccounts(ctx, tx, AccountFaucetUSDT, AccountFaucetBTC, uUSDT, uBTC))
	require.NoError(t, move(ctx, tx, jid, AccountFaucetUSDT, "USDT", bucketAvailable, -usdtAmt))
	require.NoError(t, move(ctx, tx, jid, uUSDT, "USDT", bucketAvailable, usdtAmt))
	require.NoError(t, move(ctx, tx, jid, AccountFaucetBTC, "BTC", bucketAvailable, -btcAmt))
	require.NoError(t, move(ctx, tx, jid, uBTC, "BTC", bucketAvailable, btcAmt))
	require.NoError(t, tx.Commit())
}

// bal reads one user's balance for one asset. bal 读取某用户某资产的余额。
func bal(t *testing.T, l *Ledger, userID int64, asset string) Balance {
	t.Helper()
	bs, err := l.Balances(context.Background(), userID)
	require.NoError(t, err)
	for _, b := range bs {
		if b.Asset == asset {
			return b
		}
	}
	t.Fatalf("user %d has no %s balance", userID, asset)
	return Balance{}
}

// sysAvailable reads a system account's available amount. sysAvailable 读取系统账户的可用余额。
func sysAvailable(t *testing.T, db *sql.DB, accountID int64) int64 {
	t.Helper()
	var v int64
	require.NoError(t, db.QueryRow(`SELECT available FROM balances WHERE account_id = ?`, accountID).Scan(&v))
	return v
}

// count runs a SELECT COUNT(*) style query and returns the number. count 执行计数查询并返回结果。
func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(query, args...).Scan(&n))
	return n
}

// requireEntriesSumZero asserts the double-entry invariant: Σ entries per asset == 0.
// requireEntriesSumZero 断言复式记账不变量：每种资产的分录合计为 0。
func requireEntriesSumZero(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query(`SELECT asset, SUM(amount) FROM entries GROUP BY asset`)
	require.NoError(t, err)
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var asset string
		var sum int64
		require.NoError(t, rows.Scan(&asset, &sum))
		require.Zerof(t, sum, "entries for %s sum to %d, want 0", asset, sum)
		seen++
	}
	require.NoError(t, rows.Err())
	require.Equal(t, 2, seen, "expected entries for USDT and BTC")
}
