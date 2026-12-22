package ledger

import (
	"context"
	"fmt"
	"time"
)

// MarketTrade is a settled trade as the public sees it: price, quantity and time, but no user IDs and
// no fee, because who traded with whom is nobody else's business.
// MarketTrade 是公开视角下的一笔已结算成交：价格、数量和时间，没有用户 ID 和手续费，因为谁和谁成交不该公开。
type MarketTrade struct {
	ID        int64 // trade ID, time-ordered (ids.NewID) 成交号，按时间递增
	Price     int64 // micro-USDT per 1 BTC (the maker's price) 每 1 BTC 的微 USDT（maker 的价格）
	Qty       int64 // sat 聪
	CreatedAt time.Time
}

// RecentTrades returns the latest settled trades of the pair, newest first, at most limit (default 50).
// Read-only; it walks the primary key backwards (ORDER BY id DESC LIMIT n), so it reads only n rows.
// RecentTrades 返回该交易对最近的已结算成交，最新的在前，最多 limit 条（默认 50）。
// 只读；沿主键倒着读（ORDER BY id DESC LIMIT n），只读 n 行。
func (l *Ledger) RecentTrades(ctx context.Context, limit int) ([]MarketTrade, error) {
	if limit <= 0 {
		limit = 50
	}
	return l.marketTrades(ctx,
		`SELECT id, price, qty, created_at FROM trades WHERE pair = ? ORDER BY id DESC LIMIT ?`,
		pairBTCUSDT, limit)
}

// TradesAfter returns settled trades with id > afterID, OLDEST first, at most limit. The market stream
// calls it every tick with the last ID it has seen. Oldest first on purpose: if more than limit trades
// arrived, the next call continues where this one stopped, so none is skipped.
// Correct only because trade IDs grow in the order trades are committed (one settler, engine order).
// TradesAfter 返回 id > afterID 的已结算成交，**最早的在前**，最多 limit 条。行情推送每个周期用它看到的最后一个 ID 调用一次。
// 故意最早的在前：如果新成交超过 limit 条，下一次调用从这次停下的地方继续，一条都不会漏。
// 前提是成交号按提交顺序递增（只有一个结算者，按引擎顺序提交）。
func (l *Ledger) TradesAfter(ctx context.Context, afterID int64, limit int) ([]MarketTrade, error) {
	return l.marketTrades(ctx,
		`SELECT id, price, qty, created_at FROM trades WHERE pair = ? AND id > ? ORDER BY id ASC LIMIT ?`,
		pairBTCUSDT, afterID, limit)
}

// marketTrades runs one of the two queries above and scans the rows. marketTrades 执行上面两条查询之一并读出结果。
func (l *Ledger) marketTrades(ctx context.Context, query string, args ...any) ([]MarketTrade, error) {
	rows, err := l.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("market trades: %w", err)
	}
	defer rows.Close()
	out := []MarketTrade{} // non-nil: an empty result is [] in JSON 非 nil：空结果在 JSON 里是 []
	for rows.Next() {
		var t MarketTrade
		if err := rows.Scan(&t.ID, &t.Price, &t.Qty, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.CreatedAt = t.CreatedAt.UTC()
		out = append(out, t)
	}
	return out, rows.Err()
}
