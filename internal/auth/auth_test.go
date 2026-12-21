package auth

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/internal/testdb"
)

func setup(t *testing.T) (*sql.DB, *ledger.Ledger) {
	t.Helper()
	db := testdb.Open(t)
	return db, ledger.New(db)
}

func email() string { return fmt.Sprintf("a%d@test.io", time.Now().UnixNano()) }

// Register creates the user, its key and its two accounts; Lookup finds the user from the plaintext key.
// 注册会建用户、密钥和两个账户；Lookup 能用明文密钥找到用户。
func TestRegisterLookupRoundTrip(t *testing.T) {
	db, l := setup(t)
	ctx := context.Background()

	uid, key, err := Register(ctx, db, l, email())
	require.NoError(t, err)
	require.Positive(t, uid)
	require.True(t, strings.HasPrefix(key, "ak_"))
	require.Len(t, key, 3+32)

	got, err := Lookup(ctx, db, key)
	require.NoError(t, err)
	require.Equal(t, uid, got)

	// Only the hash and an 8-char prefix are stored, never the key. 只存哈希和 8 位前缀，不存明文。
	var prefix, hash string
	require.NoError(t, db.QueryRow(`SELECT key_prefix, key_hash FROM api_keys WHERE user_id = ?`, uid).Scan(&prefix, &hash))
	require.Equal(t, key[:8], prefix)
	require.Equal(t, hashKey(key), hash)
	require.NotContains(t, hash, key)

	bs, err := l.Balances(ctx, uid)
	require.NoError(t, err)
	require.Len(t, bs, 2) // USDT + BTC accounts exist 两个账户都建好了
}

// Two keys from two registrations differ. 两次注册得到的密钥不同。
func TestRegisterKeysAreRandom(t *testing.T) {
	db, l := setup(t)
	_, k1, err := Register(context.Background(), db, l, email())
	require.NoError(t, err)
	_, k2, err := Register(context.Background(), db, l, email())
	require.NoError(t, err)
	require.NotEqual(t, k1, k2)
}

// Wrong, empty or near-miss keys are all ErrInvalidKey. 错的、空的、差一位的密钥都是 ErrInvalidKey。
func TestLookupWrongKey(t *testing.T) {
	db, l := setup(t)
	ctx := context.Background()
	_, key, err := Register(ctx, db, l, email())
	require.NoError(t, err)

	for _, k := range []string{"", "ak_nope", key + "x", strings.ToLower(key)} {
		_, err := Lookup(ctx, db, k)
		require.ErrorIs(t, err, ErrInvalidKey, k)
	}
}

// Duplicate email → ErrEmailTaken, and nothing half-created is left behind (one transaction).
// 重复邮箱 → ErrEmailTaken，并且没有留下半截数据（一个事务）。
func TestRegisterDuplicateEmail(t *testing.T) {
	db, l := setup(t)
	ctx := context.Background()
	e := email()
	_, _, err := Register(ctx, db, l, e)
	require.NoError(t, err)

	_, _, err = Register(ctx, db, l, e)
	require.ErrorIs(t, err, ErrEmailTaken)

	var users, keys, accounts int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&users))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM api_keys`).Scan(&keys))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM accounts WHERE owner_type = 'user'`).Scan(&accounts))
	require.Equal(t, []int{1, 1, 2}, []int{users, keys, accounts})
}
