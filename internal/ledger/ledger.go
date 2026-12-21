package ledger

import (
	"context"
	"database/sql"
)

// Ledger moves money between accounts. It holds only a connection pool; all state lives in MySQL,
// so many goroutines (HTTP handlers, the settler) can share one Ledger safely.
// Ledger 负责在账户之间转移资金。它只持有连接池，所有状态都在 MySQL 里，
// 所以很多 goroutine（HTTP 处理函数、结算 goroutine）可以安全地共用一个 Ledger。
type Ledger struct {
	db *sql.DB
}

// New wraps a *sql.DB (opened with parseTime=true) in a Ledger.
// New 用一个 *sql.DB（DSN 要带 parseTime=true）创建 Ledger。
func New(db *sql.DB) *Ledger {
	return &Ledger{db: db}
}

// querier is what both *sql.DB and *sql.Tx can do. Read helpers take a querier so the same
// code runs inside a transaction (to see its own uncommitted rows) or straight on the pool.
// querier 是 *sql.DB 和 *sql.Tx 都具备的方法。读取函数接收 querier，
// 这样同一段代码既能在事务里跑（看得到本事务未提交的行），也能直接在连接池上跑。
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Asset codes, buckets and the single trading pair. 资产代码、余额桶和唯一的交易对。
const (
	assetUSDT = "USDT"
	assetBTC  = "BTC"

	bucketAvailable = "available" // free to spend 可用
	bucketHeld      = "held"      // locked by open orders 被挂单冻结

	pairBTCUSDT = "BTC-USDT"
)
