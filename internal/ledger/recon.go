package ledger

import (
	"context"
	"database/sql"
	"fmt"
)

// Reconcile runs the five checks of TECH-SPEC §3.7 and lists every mismatch:
//
//  1. per account: Σ entries of the account's own asset in each bucket == balances.available /
//     balances.held (the cached balance agrees with the history it is supposed to summarise);
//  2. per asset: Σ all entries == 0 (double-entry: money is only moved, never created);
//  3. per account: balances.held == Σ held_remaining of that user's open orders on the matching
//     side (buy orders hold USDT, sell orders hold BTC — valid because there is one pair);
//     system accounts must hold 0;
//  4. every entry points at an account that exists, and its asset is that account's asset
//     (otherwise check 1 would silently skip it and check 2 would count it under the wrong asset);
//  5. per journal and asset: Σ entries == 0 (each operation balances on its own, so two bad
//     journals can't hide each other inside check 2's grand total).
//
// All queries run inside ONE read-only REPEATABLE READ transaction, so they see the same
// snapshot of the database. Without that, an order placed between query 1 and query 3 could show
// up as a false mismatch while the exchange is running.
// An error means recon could not run; a mismatch is reported in the result, not as an error.
//
// Reconcile 执行技术方案 §3.7 的五项检查并列出所有不一致：
//  1. 每个账户：本账户资产的分录按桶合计 == balances 里的可用/冻结（缓存的余额和它所汇总的流水一致）；
//  2. 每种资产：所有分录合计 == 0（复式记账：钱只会转移，不会凭空产生）；
//  3. 每个账户：冻结 == 该用户对应方向挂单的 held_remaining 合计（买单冻结 USDT，卖单冻结 BTC，
//     只有一个交易对所以成立）；系统账户的冻结必须是 0；
//  4. 每条分录指向的账户都存在，且分录的资产就是该账户的资产（否则第 1 项会悄悄漏掉它，第 2 项会把它算到错的资产下）；
//  5. 每条 journal 的每种资产：分录合计 == 0（每个操作自己就平衡，两条坏 journal 不能在第 2 项的总数里互相抵消）。
//
// 所有查询在同一个只读、可重复读的事务里执行，看到的是同一个数据快照。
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
		checkEntriesPointAtAccounts, checkJournalsBalance,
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
// (its sums are 0). The join also requires e.asset = a.asset: a balance is in the account's asset,
// so only entries of that asset may add up to it (a mislabelled entry is check 4's job).
// SUM(CASE …) splits one pass over entries into the two buckets. HAVING keeps only the accounts
// that disagree.
// checkBalancesMatchEntries 是第 1 项。用 LEFT JOIN，还没有分录的账户也会参与（合计为 0）。
// 连接条件还要求 e.asset = a.asset：余额是账户自己资产的余额，只有同资产的分录能加进来（资产写错的分录由第 4 项报告）。
// SUM(CASE …) 一次扫描就把两个桶分开合计。HAVING 只留下对不上的账户。
func checkBalancesMatchEntries(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT a.id, a.owner_type, a.owner_id, a.asset, b.available, b.held,
		        COALESCE(SUM(CASE WHEN e.bucket = 'available' THEN e.amount END), 0) AS entries_available,
		        COALESCE(SUM(CASE WHEN e.bucket = 'held'      THEN e.amount END), 0) AS entries_held
		   FROM accounts a
		   JOIN balances b ON b.account_id = a.id
		   LEFT JOIN entries e ON e.account_id = a.id AND e.asset = a.asset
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

// checkEntriesPointAtAccounts is check 4. LEFT JOIN accounts so an entry whose account is missing
// still comes back (with a.id NULL); WHERE keeps the orphans and the ones whose asset label differs
// from their account's asset. Either one means money was booked somewhere no balance can show it.
// checkEntriesPointAtAccounts 是第 4 项。LEFT JOIN accounts，账户不存在的分录也会查出来（a.id 为 NULL）；
// WHERE 只留下这种孤儿分录，以及资产标签和账户资产不同的分录。两种都表示钱记到了任何余额都显示不出来的地方。
func checkEntriesPointAtAccounts(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT e.id, e.journal_id, e.account_id, e.asset, a.asset
		   FROM entries e
		   LEFT JOIN accounts a ON a.id = e.account_id
		  WHERE a.id IS NULL OR a.asset <> e.asset
		  ORDER BY e.id`)
	if err != nil {
		return nil, fmt.Errorf("recon check 4: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, journalID, accountID int64
		var asset string
		var accountAsset sql.NullString // NULL when the account does not exist 账户不存在时为 NULL
		if err := rows.Scan(&id, &journalID, &accountID, &asset, &accountAsset); err != nil {
			return nil, err
		}
		if !accountAsset.Valid {
			out = append(out, fmt.Sprintf("entry %d (journal %d): account %d does not exist", id, journalID, accountID))
			continue
		}
		out = append(out, fmt.Sprintf("entry %d (journal %d): asset %s but account %d is %s",
			id, journalID, asset, accountID, accountAsset.String))
	}
	return out, rows.Err()
}

// checkJournalsBalance is check 5: every journal's entries sum to 0 per asset. Check 2 only looks
// at the grand total, where a journal that created 7 USDT and another that destroyed 7 cancel out.
// One GROUP BY over all entries; fine at this project's size (an index on (journal_id) exists).
// checkJournalsBalance 是第 5 项：每条 journal 的分录按资产合计为 0。第 2 项只看总数，
// 一条多出 7 USDT 和一条少了 7 USDT 的 journal 会在总数里抵消。对所有分录做一次 GROUP BY，这个项目的规模没问题（有 journal_id 索引）。
func checkJournalsBalance(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT journal_id, asset, SUM(amount) FROM entries
		  GROUP BY journal_id, asset HAVING SUM(amount) <> 0
		  ORDER BY journal_id, asset`)
	if err != nil {
		return nil, fmt.Errorf("recon check 5: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var journalID, sum int64
		var asset string
		if err := rows.Scan(&journalID, &asset, &sum); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("journal %d: %s entries sum to %d, want 0", journalID, asset, sum))
	}
	return out, rows.Err()
}
