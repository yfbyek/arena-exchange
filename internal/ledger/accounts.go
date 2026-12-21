package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// CreateUserAccounts creates the user's USDT and BTC main accounts, each with a zero balances row.
// It takes the caller's transaction so registration can insert the user and its accounts atomically:
// a user without accounts (or accounts without a user) can never be committed.
// CreateUserAccounts 为用户建 USDT 和 BTC 两个主账户，各带一行为 0 的余额。
// 它用调用方的事务，这样注册时「建用户」和「建账户」是原子的：不会出现有用户没账户（或反过来）的情况。
func (l *Ledger) CreateUserAccounts(ctx context.Context, tx *sql.Tx, userID int64) error {
	for _, asset := range []string{assetUSDT, assetBTC} {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO accounts (owner_type, owner_id, asset, kind) VALUES ('user', ?, ?, 'main')`,
			userID, asset)
		if err != nil {
			return fmt.Errorf("create %s account for user %d: %w", asset, userID, err)
		}
		accountID, err := res.LastInsertId()
		if err != nil {
			return fmt.Errorf("account id: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO balances (account_id, available, held) VALUES (?, 0, 0)`, accountID); err != nil {
			return fmt.Errorf("create balances row for account %d: %w", accountID, err)
		}
	}
	return nil
}

// accountID finds the user's main account for an asset. The UNIQUE key
// (owner_type, owner_id, asset, kind) guarantees there is at most one.
// accountID 查用户某资产的主账户。唯一键 (owner_type, owner_id, asset, kind) 保证最多一个。
func (l *Ledger) accountID(ctx context.Context, q querier, userID int64, asset string) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx,
		`SELECT id FROM accounts WHERE owner_type = 'user' AND owner_id = ? AND asset = ? AND kind = 'main'`,
		userID, asset).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("user %d has no %s account: %w", userID, asset, err)
	}
	if err != nil {
		return 0, fmt.Errorf("find %s account of user %d: %w", asset, userID, err)
	}
	return id, nil
}

// Balances returns the user's balances, USDT first then BTC, in smallest units.
// It is a plain read (no lock): each row is one consistent snapshot.
// A user with no accounts gets an empty slice.
// Balances 返回用户的余额，先 USDT 后 BTC，单位是最小单位。只读不加锁。没有账户的用户返回空切片。
func (l *Ledger) Balances(ctx context.Context, userID int64) ([]Balance, error) {
	rows, err := l.db.QueryContext(ctx,
		`SELECT a.asset, b.available, b.held
		   FROM accounts a JOIN balances b ON b.account_id = a.id
		  WHERE a.owner_type = 'user' AND a.owner_id = ? AND a.kind = 'main'
		  ORDER BY a.asset = 'BTC', a.asset`, // false (USDT) sorts before true (BTC) 先 USDT 后 BTC
		userID)
	if err != nil {
		return nil, fmt.Errorf("balances of user %d: %w", userID, err)
	}
	defer rows.Close()
	out := []Balance{}
	for rows.Next() {
		var b Balance
		if err := rows.Scan(&b.Asset, &b.Available, &b.Held); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
