package ledger

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestFaucetCredits: one claim gives the user 10,000 USDT + 1 BTC, and the faucet account
// goes down by exactly the same amounts (money moves, it is never created).
// 领一次水：用户得到 10,000 USDT + 1 BTC，水龙头账户正好少了同样的数（钱是转移的，不是凭空产生的）。
func TestFaucetCredits(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	faucetUSDT0 := sysAvailable(t, db, AccountFaucetUSDT)
	faucetBTC0 := sysAvailable(t, db, AccountFaucetBTC)

	require.NoError(t, l.Faucet(context.Background(), uid, time.Now()))

	require.Equal(t, Balance{Asset: "USDT", Available: 10_000 * usdt}, bal(t, l, uid, "USDT"))
	require.Equal(t, Balance{Asset: "BTC", Available: 1 * btc}, bal(t, l, uid, "BTC"))
	require.Equal(t, faucetUSDT0-10_000*usdt, sysAvailable(t, db, AccountFaucetUSDT))
	require.Equal(t, faucetBTC0-1*btc, sysAvailable(t, db, AccountFaucetBTC))
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM outbox`), "one FaucetClaimed event")
}

// TestFaucetOncePerDay: the key is faucet:<uid>:<UTC date>, so a second claim on the same UTC
// day fails with ErrFaucetClaimed and changes nothing; the next UTC day works again.
// 幂等键是 faucet:<用户>:<UTC 日期>，同一个 UTC 日第二次领会返回 ErrFaucetClaimed 且什么都不变；第二天可以再领。
func TestFaucetOncePerDay(t *testing.T) {
	l, db := newLedger(t)
	uid := newUser(t, l)
	ctx := context.Background()
	day1 := time.Date(2026, 12, 21, 0, 30, 0, 0, time.UTC)

	require.NoError(t, l.Faucet(ctx, uid, day1))
	// 23:59 UTC is still the same day; also pass a non-UTC time to prove we convert to UTC.
	// 23:59 UTC 仍是同一天；再传一个非 UTC 时区的时间，证明代码会先转成 UTC。
	sameDayOtherZone := time.Date(2026, 12, 22, 7, 59, 0, 0, time.FixedZone("UTC+8", 8*3600))
	require.ErrorIs(t, l.Faucet(ctx, uid, sameDayOtherZone), ErrFaucetClaimed)
	require.Equal(t, 10_000*usdt, bal(t, l, uid, "USDT").Available, "second claim must not credit")
	require.Equal(t, 1, count(t, db, `SELECT COUNT(*) FROM journals WHERE type = 'faucet'`))

	require.NoError(t, l.Faucet(ctx, uid, day1.Add(24*time.Hour)))
	require.Equal(t, 20_000*usdt, bal(t, l, uid, "USDT").Available)
	require.Equal(t, 2*btc, bal(t, l, uid, "BTC").Available)
}

// TestEntriesSumZero: after faucet claims, entries still sum to zero per asset (double-entry).
// 领水之后，每种资产的分录合计仍为零（复式记账）。
func TestEntriesSumZero(t *testing.T) {
	l, db := newLedger(t)
	for range 3 {
		require.NoError(t, l.Faucet(context.Background(), newUser(t, l), time.Now()))
	}
	requireEntriesSumZero(t, db)
}
