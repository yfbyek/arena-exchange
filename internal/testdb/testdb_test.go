package testdb

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestResetRestoresSeed: after Reset, only the 6 system accounts exist and every asset's entries sum to 0.
// Reset 之后只剩 6 个系统账户，且每种资产的分录合计为 0。
func TestResetRestoresSeed(t *testing.T) {
	db := Open(t)

	_, err := db.Exec("INSERT INTO accounts (owner_type, owner_id, asset, kind) VALUES ('user', 42, 'USDT', 'main')")
	require.NoError(t, err)
	Reset(t, db)

	var n int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM accounts").Scan(&n))
	require.Equal(t, 6, n)

	rows, err := db.Query("SELECT asset, SUM(amount) FROM entries GROUP BY asset")
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var asset string
		var sum int64
		require.NoError(t, rows.Scan(&asset, &sum))
		require.Zero(t, sum, asset)
	}
	require.NoError(t, rows.Err())
}
