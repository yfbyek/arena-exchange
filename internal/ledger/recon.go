package ledger

import (
	"context"
	"database/sql"
	"fmt"
)

// Reconcile runs the three checks of TECH-SPEC §3.7 and lists every mismatch:
//
//  1. per account: Σ entries in each bucket == balances.available / balances.held
//     (the cached balance agrees with the history it is supposed to summarise);
//  2. per asset: Σ all entries == 0 (double-entry: money is only moved, never created);
//  3. per account: balances.held == Σ held_remaining of that user's open orders on the matching
//     side (buy orders hold USDT, sell orders hold BTC — valid because there is one pair);
//     system accounts must hold 0.
//
// All three queries run inside ONE read-only REPEATABLE READ transaction, so they see the same
// snapshot of the database. Without that, an order placed between query 1 and query 3 could show
// up as a false mismatch while the exchange is running.
// An error means recon could not run; a mismatch is reported in the result, not as an error.
//
// Reconcile 执行技术方案 §3.7 的三项检查并列出所有不一致：
//  1. 每个账户：各个桶的分录合计 == balances 里的可用/冻结（缓存的余额和它所汇总的流水一致）；
//  2. 每种资产：所有分录合计 == 0（复式记账：钱只会转移，不会凭空产生）；
//  3. 每个账户：冻结 == 该用户对应方向挂单的 held_remaining 合计（买单冻结 USDT，卖单冻结 BTC，
//     只有一个交易对所以成立）；系统账户的冻结必须是 0。
//
// 三条查询在同一个只读、可重复读的事务里执行，看到的是同一个数据快照。
// 否则交易所运行时，第 1 条和第 3 条查询之间新下的单可能被误报成不一致。
// 返回 error 表示对账没跑成；不一致写在结果里，不算 error。
func (l *Ledger) Reconcile(ctx context.Context) (ReconReport, error) {
	tx, err := l.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return ReconReport{}, err
	}
	defer tx.Rollback() // read-only: nothing to commit 只读，不需要提交

	var mismatches []string
	checks := []func(context.Context, querier) ([]string, error){
		checkBalancesMatchEntries, checkEntriesSumZero, checkHeldMatchesOpenOrders,
	}
	for _, check := range checks {
		m, err := check(ctx, tx)
		if err != nil {
			return ReconReport{}, err
		}
		mismatches = append(mismatches, m...)
	}
	return ReconReport{OK: len(mismatches) == 0, Mismatches: mismatches}, nil
}

// checkBalancesMatchEntries is check 1. LEFT JOIN so an account with no entries yet still counts
// (its sums are 0). SUM(CASE …) splits one pass over entries into the two buckets. HAVING keeps
// only the accounts that disagree.
// checkBalancesMatchEntries 是第 1 项。用 LEFT JOIN，还没有分录的账户也会参与（合计为 0）。
// SUM(CASE …) 一次扫描就把两个桶分开合计。HAVING 只留下对不上的账户。
func checkBalancesMatchEntries(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT a.id, a.owner_type, a.owner_id, a.asset, b.available, b.held,
		        COALESCE(SUM(CASE WHEN e.bucket = 'available' THEN e.amount END), 0) AS entries_available,
		        COALESCE(SUM(CASE WHEN e.bucket = 'held'      THEN e.amount END), 0) AS entries_held
		   FROM accounts a
		   JOIN balances b ON b.account_id = a.id
		   LEFT JOIN entries e ON e.account_id = a.id
		  GROUP BY a.id, a.owner_type, a.owner_id, a.asset, b.available, b.held
		 HAVING b.available <> entries_available OR b.held <> entries_held
		  ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("recon check 1: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, ownerID, avail, held, eAvail, eHeld int64
		var ownerType, asset string
		if err := rows.Scan(&id, &ownerType, &ownerID, &asset, &avail, &held, &eAvail, &eHeld); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf(
			"account %d (%s %d %s): balance available=%d held=%d but entries say available=%d held=%d",
			id, ownerType, ownerID, asset, avail, held, eAvail, eHeld))
	}
	return out, rows.Err()
}

// checkEntriesSumZero is check 2. checkEntriesSumZero 是第 2 项。
func checkEntriesSumZero(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT asset, SUM(amount) FROM entries GROUP BY asset HAVING SUM(amount) <> 0 ORDER BY asset`)
	if err != nil {
		return nil, fmt.Errorf("recon check 2: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var asset string
		var sum int64
		if err := rows.Scan(&asset, &sum); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("asset %s: entries sum to %d, want 0", asset, sum))
	}
	return out, rows.Err()
}

// checkHeldMatchesOpenOrders is check 3. The order conditions sit in the LEFT JOIN's ON clause,
// not in WHERE: in WHERE they would drop accounts that have no open orders, and those are exactly
// the accounts whose held must be 0. System accounts never match an order, so they must hold 0.
// checkHeldMatchesOpenOrders 是第 3 项。订单条件写在 LEFT JOIN 的 ON 里而不是 WHERE 里：
// 写在 WHERE 里会把没有挂单的账户过滤掉，而这些账户的冻结恰恰必须是 0。系统账户匹配不到订单，所以冻结必须为 0。
func checkHeldMatchesOpenOrders(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT a.id, a.owner_type, a.owner_id, a.asset, b.held,
		        COALESCE(SUM(o.held_remaining), 0) AS orders_hold
		   FROM accounts a
		   JOIN balances b ON b.account_id = a.id
		   LEFT JOIN orders o
		          ON a.owner_type = 'user'
		         AND o.user_id = a.owner_id
		         AND o.status IN ('new', 'partially_filled')
		         AND o.side = CASE a.asset WHEN 'USDT' THEN 'buy' ELSE 'sell' END
		  GROUP BY a.id, a.owner_type, a.owner_id, a.asset, b.held
		 HAVING b.held <> orders_hold
		  ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("recon check 3: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, ownerID, held, ordersHold int64
		var ownerType, asset string
		if err := rows.Scan(&id, &ownerType, &ownerID, &asset, &held, &ordersHold); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("account %d (%s %d %s): held=%d but open orders hold %d",
			id, ownerType, ownerID, asset, held, ordersHold))
	}
	return out, rows.Err()
}
