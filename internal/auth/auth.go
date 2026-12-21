// Package auth registers demo users and turns an API key back into a user ID (PRD F1, TECH-SPEC §7).
// Only the sha256 of a key is stored; the plaintext is shown once, at registration.
//
// Package auth 负责注册演示用户，以及把 API key 换回用户 ID（PRD F1、技术方案 §7）。
// 数据库里只存密钥的 sha256，明文只在注册时显示一次。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/yfbyek/arena-exchange/internal/ledger"
)

// Errors the API maps to HTTP codes. 接口会把这些错误映射成 HTTP 状态码。
var (
	// ErrEmailTaken: the email is already registered (409 EMAIL_TAKEN). 邮箱已注册（409）。
	ErrEmailTaken = errors.New("EMAIL_TAKEN")
	// ErrInvalidKey: no active key has this hash (401 UNAUTHORIZED). 没有哈希匹配的有效密钥（401）。
	ErrInvalidKey = errors.New("invalid API key")
)

// keyEncoding is base32 without "=" padding: 20 random bytes (160 bits) become exactly 32 characters,
// all letters A–Z and digits 2–7, so the key is safe in a header and easy to copy.
// keyEncoding 是不带 "=" 填充的 base32：20 个随机字节（160 位）正好变成 32 个字符，只有大写字母和 2–7，放在请求头里安全、也好复制。
var keyEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newKey returns "ak_" + 32 base32 chars from crypto/rand (an unguessable secret, not math/rand).
// newKey 返回 "ak_" + 32 个 base32 字符，来自 crypto/rand（不可猜测，不能用 math/rand）。
func newKey() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b) // crypto/rand.Read never fails on supported platforms (Go 1.24+) 在支持的平台上不会失败
	return "ak_" + keyEncoding.EncodeToString(b)
}

// hashKey is what we store and look up: sha256 as 64 hex chars (api_keys.key_hash CHAR(64)).
// A fast hash is fine here because the key is 160 random bits, not a human password.
// hashKey 是存储和查找用的值：sha256 的 64 位十六进制。这里用快速哈希没问题，因为密钥是 160 位随机数，不是人设的密码。
func hashKey(apiKey string) string {
	sum := sha256.Sum256([]byte(apiKey))
	return hex.EncodeToString(sum[:])
}

// Register creates a user, its API key and its USDT + BTC accounts in ONE transaction, so a user
// can never exist without accounts or a key. Returns the plaintext key, which is not stored anywhere.
// A duplicate email (UNIQUE users.email, MySQL 1062) → ErrEmailTaken. The email format is checked
// by the API before calling this.
//
// Register 在**一个**事务里建用户、API key 和 USDT、BTC 两个账户，所以不会出现没有账户或没有密钥的用户。
// 返回明文密钥，它不会存在任何地方。邮箱重复（users.email 唯一，MySQL 1062）→ ErrEmailTaken。邮箱格式由接口层先校验。
func Register(ctx context.Context, db *sql.DB, l *ledger.Ledger, email string) (userID int64, apiKey string, err error) {
	now := time.Now().UTC()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback() // no-op after Commit 提交后无影响

	res, err := tx.ExecContext(ctx, `INSERT INTO users (email, created_at) VALUES (?, ?)`, email, now)
	if isDuplicate(err) {
		return 0, "", ErrEmailTaken
	}
	if err != nil {
		return 0, "", fmt.Errorf("insert user: %w", err)
	}
	userID, err = res.LastInsertId()
	if err != nil {
		return 0, "", err
	}

	apiKey = newKey()
	// key_prefix (first 8 chars, e.g. "ak_7K3Q9") lets a user recognise a key without revealing it.
	// key_prefix（前 8 位）让用户认得出是哪把密钥，又不泄露密钥本身。
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO api_keys (user_id, key_prefix, key_hash, created_at) VALUES (?, ?, ?, ?)`,
		userID, apiKey[:8], hashKey(apiKey), now); err != nil {
		return 0, "", fmt.Errorf("insert api key: %w", err)
	}
	if err := l.CreateUserAccounts(ctx, tx, userID); err != nil {
		return 0, "", err
	}
	if err := tx.Commit(); err != nil {
		return 0, "", err
	}
	return userID, apiKey, nil
}

// Lookup returns the user that owns apiKey. We hash the key and look the hash up (UNIQUE index), so
// the comparison happens inside MySQL on hashes, never on plaintext. Revoked keys and frozen users
// fail too. Anything not found → ErrInvalidKey (the caller doesn't learn why).
//
// Lookup 返回 apiKey 所属的用户。先哈希再按哈希查（唯一索引），比较发生在 MySQL 里、比的是哈希，不是明文。
// 已吊销的密钥和被冻结的用户也会失败。查不到 → ErrInvalidKey（调用方不会知道具体原因）。
func Lookup(ctx context.Context, db *sql.DB, apiKey string) (userID int64, err error) {
	if apiKey == "" {
		return 0, ErrInvalidKey
	}
	err = db.QueryRowContext(ctx,
		`SELECT k.user_id FROM api_keys k JOIN users u ON u.id = k.user_id
		  WHERE k.key_hash = ? AND k.revoked_at IS NULL AND u.status = 'active'`,
		hashKey(apiKey)).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrInvalidKey
	}
	if err != nil {
		return 0, fmt.Errorf("lookup api key: %w", err)
	}
	return userID, nil
}

// isDuplicate reports MySQL error 1062 (duplicate entry for a UNIQUE key). Here only users.email can
// collide (a 160-bit random key hash colliding is not a real case).
// isDuplicate 判断 MySQL 1062（违反唯一键）。这里只有 users.email 可能冲突（160 位随机密钥的哈希碰撞不现实）。
func isDuplicate(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}
