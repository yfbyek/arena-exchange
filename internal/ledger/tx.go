package ledger

// The four building blocks every money operation is made of (TECH-SPEC §3.4):
//   insertJournal → lockAccounts → move (balances + entries) → business rows → writeOutbox.
// Faucet, PlaceOrder, SettleTrade and ReleaseHold are all just these blocks in one transaction.
//
// 每个资金操作都由这四块拼成（技术方案 §3.4）：
//   insertJournal → lockAccounts → move（余额 + 分录）→ 业务数据 → writeOutbox。
// 领水、下单、结算、解冻都只是在一个事务里按顺序调用它们。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/yfbyek/arena-exchange/internal/ids"
)

// outboxTopic is the topic every ledger event is written under; a relay (not built yet)
// would publish rows to it. outboxTopic 是所有账本事件的主题，以后由中继发布。
const outboxTopic = "ledger.events"

// nowUTC is the timestamp we store: UTC, cut to microseconds because DATETIME(6) keeps 6 digits,
// so the value we return equals the value we would read back.
// nowUTC 是写库用的时间：UTC，截到微秒，因为 DATETIME(6) 只存 6 位小数，这样返回值和读回来的值一致。
func nowUTC() time.Time {
	return time.Now().UTC().Truncate(time.Microsecond)
}

// insertJournal is step 1: insert the journal row that every entry of this operation points to.
// idempotency_key is UNIQUE, so if the key was already used MySQL answers error 1062 and we
// return dup=true: the caller rolls back and returns the original result (TECH-SPEC §3.5).
// A 1062 only fails this one statement; the transaction itself is still usable.
//
// Concurrency: if another transaction inserted the same key and hasn't committed yet, MySQL makes
// this INSERT wait on that key. If the other one commits we get 1062; if it rolls back we succeed.
// So two identical requests can never both pass.
//
// insertJournal 是第 1 步：插入 journal，本次操作的所有分录都指向它。idempotency_key 有唯一索引，
// 键用过的话 MySQL 返回 1062，我们返回 dup=true，调用方回滚并返回原结果（技术方案 §3.5）。
// 1062 只让这一条语句失败，事务本身还能用。
// 并发：如果另一个事务插入了同一个键但还没提交，这条 INSERT 会等它。对方提交 → 我们得到 1062；
// 对方回滚 → 我们插入成功。所以两个相同的请求不可能都通过。
func insertJournal(ctx context.Context, tx *sql.Tx, typ, refType, refID, idemKey string) (journalID int64, dup bool, err error) {
	res, err := tx.ExecContext(ctx,
		`INSERT INTO journals (type, ref_type, ref_id, idempotency_key, created_at) VALUES (?, ?, ?, ?, ?)`,
		typ, refType, refID, idemKey, nowUTC())
	if isDuplicate(err) {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("insert journal %q: %w", idemKey, err)
	}
	journalID, err = res.LastInsertId()
	if err != nil {
		return 0, false, fmt.Errorf("journal id: %w", err)
	}
	return journalID, false, nil
}

// lockAccounts locks the balances rows of the given accounts with SELECT … FOR UPDATE, one by one,
// in ascending account_id order, after removing duplicates (TECH-SPEC §3.6).
// Why ascending: a deadlock needs two transactions that each hold a row the other wants. If every
// transaction takes its locks in the same global order, the second one simply waits for the first,
// so a cycle — a deadlock — can't form. The locks are held until COMMIT or ROLLBACK.
//
// lockAccounts 去重后按 account_id 从小到大，逐行用 SELECT … FOR UPDATE 锁住余额行（技术方案 §3.6）。
// 为什么从小到大：死锁需要两个事务各自握着对方要的行。所有事务按同一个全局顺序加锁，
// 后来的只会排队等前一个，形成不了环，也就没有死锁。锁一直持有到 COMMIT 或 ROLLBACK。
func lockAccounts(ctx context.Context, tx *sql.Tx, accountIDs ...int64) error {
	sorted := slices.Clone(accountIDs)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted) // a self-trade could list the same account twice 自成交可能重复同一账户
	for _, id := range sorted {
		var locked int64
		err := tx.QueryRowContext(ctx,
			`SELECT account_id FROM balances WHERE account_id = ? FOR UPDATE`, id).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("lock account %d: no balances row (bug)", id)
		}
		if err != nil {
			return fmt.Errorf("lock account %d: %w", id, err)
		}
	}
	return nil
}

// move changes one bucket of one account by delta and writes the matching entry row
// (TECH-SPEC §3.4 steps 2–3, for one row). Positive delta credits, negative debits.
//
//   - delta == 0 → do nothing. MySQL's RowsAffected counts rows actually *changed*, so an UPDATE by 0
//     reports 0 rows and would look like "insufficient funds" (TECH-SPEC §3.7 trap 1). A zero entry
//     row would also be noise. So zero moves are skipped before any SQL runs.
//   - negative delta on available → conditional UPDATE "… WHERE available >= ?". Check and write
//     happen in one statement under the row lock, so two concurrent debits can't both pass.
//     0 rows changed → ErrInsufficientFunds; the caller returns it and the deferred Rollback undoes
//     the journal and every earlier move.
//   - negative delta on held → same guard; 0 rows means we tried to release more than is held,
//     which is a bug, not a user error.
//
// The bucket picks one of fixed SQL strings; it is never pasted into SQL from input.
// The CHECK constraint on balances is the last safety net (error 3819) if a guard is ever missed.
//
// move 把某账户某个桶的金额改变 delta，并写对应的分录（技术方案 §3.4 第 2–3 步的一行）。正数入账，负数出账。
//   - delta 为 0 → 直接返回。MySQL 的 RowsAffected 只数真正被改动的行，加 0 的 UPDATE 返回 0 行，
//     看起来就像余额不足（技术方案 §3.7 第一个坑）；金额为 0 的分录也没有意义。所以在执行 SQL 前就跳过。
//   - 可用余额减少 → 条件更新「… WHERE available >= ?」。检查和写入在同一条语句里、在行锁下完成，
//     两个并发扣款不可能都通过。影响 0 行 → ErrInsufficientFunds，调用方返回它，defer 的 Rollback
//     会撤销 journal 和之前所有的 move。
//   - 冻结减少 → 同样的条件；影响 0 行说明要解冻的比冻结的多，这是程序 bug，不是用户错误。
//
// bucket 只用来在几条固定 SQL 里选一条，绝不拼进 SQL。balances 上的 CHECK 约束是最后一道保险（错误 3819）。
func move(ctx context.Context, tx *sql.Tx, journalID, accountID int64, asset, bucket string, delta int64) error {
	if delta == 0 {
		return nil
	}
	var res sql.Result
	var err error
	switch {
	case bucket == bucketAvailable && delta < 0:
		res, err = tx.ExecContext(ctx,
			`UPDATE balances SET available = available + ?, version = version + 1
			  WHERE account_id = ? AND available >= ?`, delta, accountID, -delta)
	case bucket == bucketHeld && delta < 0:
		res, err = tx.ExecContext(ctx,
			`UPDATE balances SET held = held + ?, version = version + 1
			  WHERE account_id = ? AND held >= ?`, delta, accountID, -delta)
	case bucket == bucketAvailable:
		res, err = tx.ExecContext(ctx,
			`UPDATE balances SET available = available + ?, version = version + 1 WHERE account_id = ?`,
			delta, accountID)
	case bucket == bucketHeld:
		res, err = tx.ExecContext(ctx,
			`UPDATE balances SET held = held + ?, version = version + 1 WHERE account_id = ?`,
			delta, accountID)
	default:
		return fmt.Errorf("move: unknown bucket %q", bucket)
	}
	if err != nil {
		return fmt.Errorf("move account %d %s %s %d: %w", accountID, asset, bucket, delta, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("move rows affected: %w", err)
	}
	if n == 0 {
		switch {
		case delta < 0 && bucket == bucketAvailable:
			return fmt.Errorf("account %d %s: %w", accountID, asset, ErrInsufficientFunds)
		case delta < 0:
			return fmt.Errorf("account %d %s: held would go negative by %d (bug)", accountID, asset, delta)
		default:
			return fmt.Errorf("account %d: no balances row (bug)", accountID)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES (?, ?, ?, ?, ?)`,
		journalID, accountID, asset, delta, bucket); err != nil {
		return fmt.Errorf("insert entry: %w", err)
	}
	return nil
}

// writeOutbox is step 5: record the event in the same transaction as the money change.
// If we published to a message bus directly and then crashed (or rolled back), the event could be
// lost, or sent for money that never moved. Written here, it exists if and only if the money moved.
// key is the partition key a relay would use (order id, trade id or user id).
// The payload is stored as {"type": typ, "data": payload}.
//
// writeOutbox 是第 5 步：在资金变动的同一事务里记录事件。如果直接发消息队列然后崩溃（或回滚），
// 事件可能丢失，或者为根本没发生的资金变动发出事件。写在这里，事件存在当且仅当钱真的动了。
// key 是中继用的分区键（订单号、成交号或用户 id）。payload 存成 {"type": typ, "data": payload}。
func writeOutbox(ctx context.Context, tx *sql.Tx, typ string, key string, payload any) error {
	body, err := json.Marshal(struct {
		Type string `json:"type"`
		Data any    `json:"data"`
	}{typ, payload})
	if err != nil {
		return fmt.Errorf("outbox payload %s: %w", typ, err)
	}
	// string(body), not body: with InterpolateParams (cmd/exchange openDB) a []byte argument is sent as
	// _binary'…', and MySQL refuses binary-charset text for a JSON column (error 3144).
	// 传 string(body) 而不是 body：开了 InterpolateParams（cmd/exchange 的 openDB）后，[]byte 参数会以 _binary'…' 发送，
	// MySQL 不接受二进制字符集的文本写进 JSON 列（错误 3144）。
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO outbox (event_id, topic, key_, payload, created_at) VALUES (?, ?, ?, ?, ?)`,
		ids.NewEventID(), outboxTopic, key, string(body), nowUTC()); err != nil {
		return fmt.Errorf("insert outbox %s: %w", typ, err)
	}
	return nil
}

// isDuplicate reports whether err is MySQL error 1062 (duplicate key on a UNIQUE index).
// isDuplicate 判断 err 是否是 MySQL 1062（唯一索引冲突）。
func isDuplicate(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}

// duplicateKeyName returns the name of the UNIQUE index a MySQL 1062 error hit, e.g. "uq_client" or
// "PRIMARY", so callers can tell which rule was broken. MySQL 8 writes the message as
// "Duplicate entry '<value>' for key '<table>.<index>'" (older versions leave out "<table>.").
// We search from the END: the value part is user input (a client_order_id can contain
// " for key '"), the index name is always last. ok is false if err is not a 1062.
//
// duplicateKeyName 返回 MySQL 1062 错误撞上的唯一索引名，比如 "uq_client" 或 "PRIMARY"，让调用方知道违反了哪条规则。
// MySQL 8 的消息格式是 "Duplicate entry '<值>' for key '<表>.<索引>'"（老版本没有 "<表>." 前缀）。
// 从末尾往前找：值来自用户输入（client_order_id 里可能就有 " for key '"），索引名永远在最后。err 不是 1062 时 ok 为 false。
func duplicateKeyName(err error) (name string, ok bool) {
	var me *mysql.MySQLError
	if !errors.As(err, &me) || me.Number != 1062 {
		return "", false
	}
	const marker = " for key '"
	i := strings.LastIndex(me.Message, marker)
	if i < 0 {
		return "", true // unexpected format: a duplicate, but we can't say which key 格式意外：是重复，但不知道哪个键
	}
	name = strings.TrimSuffix(me.Message[i+len(marker):], "'")
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		name = name[dot+1:] // drop the "<table>." prefix 去掉 "<表>." 前缀
	}
	return name, true
}

// isDeadlock reports whether err is MySQL error 1213: InnoDB found a lock cycle and rolled this
// transaction back as the victim. isDeadlock 判断 err 是否是 MySQL 1213：InnoDB 发现锁成环，把本事务当成牺牲者回滚了。
func isDeadlock(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1213
}

// retryOnDeadlock runs fn (one whole transaction) and, if it failed with a deadlock, runs it once
// more. After a 1213 MySQL has already rolled the transaction back, so nothing is half-done and a
// fresh attempt is safe; usually the other transaction has finished by then. Only one retry: if it
// deadlocks again, something keeps colliding and the caller should see the error, not a loop.
// fn must start its own transaction each time it is called.
//
// retryOnDeadlock 执行 fn（一个完整事务），如果因为死锁失败，就再执行一次。收到 1213 时 MySQL 已经回滚了整个事务，
// 没有做到一半的东西，重来是安全的；通常另一个事务这时已经结束。只重试一次：再死锁说明一直在冲突，
// 应该让调用方看到错误，而不是一直循环。fn 每次被调用都必须自己开新事务。
func retryOnDeadlock(fn func() error) error {
	err := fn()
	if isDeadlock(err) {
		err = fn()
	}
	return err
}
