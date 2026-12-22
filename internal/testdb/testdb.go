// Package testdb gives tests a connection to the arena_test database and a way to reset it.
// Tests that need MySQL call Open; it skips the test with a clear message if MySQL isn't running.
// Package testdb 给测试提供 arena_test 库的连接和重置方法。MySQL 没起时测试会被跳过并说明原因。
package testdb

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// DefaultDSN points at the docker-compose MySQL (TECH-SPEC §11). 默认指向 docker-compose 起的 MySQL。
const DefaultDSN = "root:root@tcp(127.0.0.1:3307)/arena_test?parseTime=true&loc=UTC"

// Open connects to TEST_DB_DSN (or DefaultDSN), resets the data and closes the pool when the test ends.
// Open 连接测试库、重置数据，测试结束时自动关闭连接池。
func Open(t testing.TB) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DB_DSN")
	if dsn == "" {
		dsn = DefaultDSN
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("parse TEST_DB_DSN: %v", err)
	}
	// Same driver mode as cmd/exchange's openDB, so a test fails where production would (e.g. a []byte
	// sent to a JSON column). 和 cmd/exchange 的 openDB 用同样的驱动模式，生产会出的错测试里也会出（比如 []byte 写进 JSON 列）。
	cfg.InterpolateParams = true
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	db := sql.OpenDB(connector)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		t.Skipf("MySQL not reachable on :3307 (%v) — run `make up && make migrate`", err)
	}
	db.SetMaxOpenConns(50)
	t.Cleanup(func() { db.Close() })
	Reset(t, db)
	return db
}

// Reset deletes everything except the seed (assets, system accounts 1–6, issuance journal 1)
// and puts the system balances back to their seeded values. Packages share one test DB,
// so run `go test -p 1` or keep each package's tests from overlapping (Makefile does -p 1).
// Reset 删除种子数据以外的所有数据，并把系统账户余额恢复到初始值。
// 各个包共用一个测试库，所以要串行跑包（Makefile 里用 -p 1）。
func Reset(t testing.TB, db *sql.DB) {
	t.Helper()
	stmts := []string{
		"DELETE FROM users",
		"DELETE FROM api_keys",
		"DELETE FROM orders",
		"DELETE FROM trades",
		"DELETE FROM outbox",
		"DELETE FROM entries WHERE journal_id > 1",
		"DELETE FROM journals WHERE id > 1",
		"DELETE FROM balances WHERE account_id > 6",
		"DELETE FROM accounts WHERE id > 6",
		"UPDATE balances SET available = 0, held = 0, version = 0 WHERE account_id IN (5, 6)",
		"UPDATE balances SET available = -1000000000000000, held = 0, version = 0 WHERE account_id = 1",
		"UPDATE balances SET available = -10000000000000, held = 0, version = 0 WHERE account_id = 2",
		"UPDATE balances SET available = 1000000000000000, held = 0, version = 0 WHERE account_id = 3",
		"UPDATE balances SET available = 10000000000000, held = 0, version = 0 WHERE account_id = 4",
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("reset %q: %v", s, err)
		}
	}
}
