package ledger

import (
	"context"
	"fmt"
	"strconv"
	"time"
)

// Faucet amounts in smallest units (PRD: 10,000 USDT + 1 BTC per UTC day).
// 每次领水的金额（最小单位）：10,000 USDT + 1 BTC，每个 UTC 日一次。
const (
	FaucetUSDT int64 = 10_000 * 1_000_000 // 10,000 USDT in micro-USDT
	FaucetBTC  int64 = 1 * 100_000_000    // 1 BTC in sat
)

// faucetPayload is the FaucetClaimed outbox event. Numbers are JSON strings, like the API (TECH-SPEC §2.4).
// faucetPayload 是 FaucetClaimed 事件内容；数字用 JSON 字符串，和接口一致。
type faucetPayload struct {
	UserID int64  `json:"user_id,string"`
	Day    string `json:"day"`
	USDT   int64  `json:"usdt,string"`
	BTC    int64  `json:"btc,string"`
}

// Faucet gives the user 10,000 USDT + 1 BTC from the faucet accounts, once per UTC day.
// The idempotency key faucet:<user_id>:<YYYY-MM-DD in UTC> is what enforces "once per day":
// a second claim the same day hits the UNIQUE key and returns ErrFaucetClaimed (409).
// `now` is a parameter (not time.Now inside) so tests can pick the day.
//
// Entries (TECH-SPEC §3.3a): faucet USDT −10,000 / user USDT +10,000; faucet BTC −1 / user BTC +1.
//
// Faucet 从水龙头账户给用户 10,000 USDT + 1 BTC，每个 UTC 日一次。
// 「每天一次」靠幂等键 faucet:<用户>:<UTC 日期> 保证：同一天第二次领会撞唯一键，返回 ErrFaucetClaimed（409）。
// now 作为参数传入（而不是在里面调用 time.Now），方便测试指定日期。
// 分录（技术方案 §3.3a）：水龙头 USDT −10,000 / 用户 USDT +10,000；水龙头 BTC −1 / 用户 BTC +1。
func (l *Ledger) Faucet(ctx context.Context, userID int64, now time.Time) error {
	day := now.UTC().Format(time.DateOnly) // UTC, so the day doesn't depend on the server's zone 用 UTC，和服务器时区无关
	key := fmt.Sprintf("faucet:%d:%s", userID, day)

	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit; undoes everything on any early return 提交后无影响；提前返回时撤销一切

	// 1. Journal (idempotency). 1. journal（幂等）。
	jid, dup, err := insertJournal(ctx, tx, "faucet", "faucet", strconv.FormatInt(userID, 10), key)
	if err != nil {
		return err
	}
	if dup {
		return ErrFaucetClaimed
	}

	// Lock the four rows we will change, ascending (faucet accounts 3, 4 come first).
	// 按从小到大锁住要改的四行（水龙头账户 3、4 在前）。
	uUSDT, err := l.accountID(ctx, tx, userID, assetUSDT)
	if err != nil {
		return err
	}
	uBTC, err := l.accountID(ctx, tx, userID, assetBTC)
	if err != nil {
		return err
	}
	if err := lockAccounts(ctx, tx, AccountFaucetUSDT, AccountFaucetBTC, uUSDT, uBTC); err != nil {
		return err
	}

	// 2–3. Balances + entries; each pair sums to zero per asset. 2–3. 余额和分录，每对按资产合计为零。
	moves := []struct {
		account       int64
		asset, bucket string
		delta         int64
	}{
		{AccountFaucetUSDT, assetUSDT, bucketAvailable, -FaucetUSDT},
		{uUSDT, assetUSDT, bucketAvailable, FaucetUSDT},
		{AccountFaucetBTC, assetBTC, bucketAvailable, -FaucetBTC},
		{uBTC, assetBTC, bucketAvailable, FaucetBTC},
	}
	for _, m := range moves {
		if err := move(ctx, tx, jid, m.account, m.asset, m.bucket, m.delta); err != nil {
			return err // faucet empty → ErrInsufficientFunds; whole tx rolls back 水龙头没钱了也会整体回滚
		}
	}

	// 4. No business row for a faucet claim. 5. Outbox. 4. 领水没有业务数据。5. 写 outbox。
	if err := writeOutbox(ctx, tx, "FaucetClaimed", strconv.FormatInt(userID, 10),
		faucetPayload{UserID: userID, Day: day, USDT: FaucetUSDT, BTC: FaucetBTC}); err != nil {
		return err
	}
	return tx.Commit()
}
