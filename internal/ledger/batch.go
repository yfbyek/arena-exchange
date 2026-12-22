package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// BatchOp is one engine event for SettleBatch: exactly one of Trade (→ the body of SettleTrade) or
// Release (→ the body of ReleaseHold) is set.
// BatchOp 是交给 SettleBatch 的一个引擎事件：Trade（→ SettleTrade 的主体）和 Release（→ ReleaseHold 的主体）恰好设一个。
type BatchOp struct {
	Trade   *Trade
	Release *Release
}

// SettleBatch applies many settler events in ONE transaction, in slice order, and commits once
// (group commit, TECH-SPEC §6.4). Each op runs the very same code as SettleTrade / ReleaseHold, with its
// own journal and key (trade:<id>, release:<order_id>), so idempotency is per event, not per batch: a
// replayed batch, or the same event twice inside one batch, moves money only once.
//
// It is all or nothing. Any error — a business error such as ErrTradeMismatch or ErrOrderNotOpen in
// one op, or a database error — rolls the whole batch back and is returned wrapped with the op's
// position; nothing of the batch is written. The settler then applies the same events one per
// transaction, so the bad event is isolated with exactly the old semantics (see settler.applyBatch).
//
// Locks (TECH-SPEC §3.6): before applying anything, lockBatch locks every balances row the batch will
// touch in ascending account_id, then every order row in ascending id — the same global order as
// PlaceOrder, SettleTrade, ReleaseHold and Faucet. While applying, the batch already holds every
// balances and order row it reads or changes (the rest are inserts of new rows), so it has nothing to
// wait for halfway and can't close a lock cycle. A deadlock (1213) anyway retries the whole batch once
// (retryOnDeadlock); after that the settler's one-by-one path takes over.
//
// SettleBatch 在**一个**事务里按切片顺序执行多个结算事件，只提交一次（组提交，技术方案 §6.4）。
// 每个 op 跑的就是 SettleTrade / ReleaseHold 的同一段代码，有自己的 journal 和键（trade:<id>、release:<订单号>），
// 所以幂等是按事件而不是按批次：重放整个批次，或同一批次里出现两次同一事件，钱都只动一次。
// 要么全成，要么全不成。任何错误（某个 op 的业务错误如 ErrTradeMismatch、ErrOrderNotOpen，或数据库错误）
// 都会回滚整个批次，并带上 op 的位置返回；批次里的东西一条都不会写进去。之后结算 goroutine 会把这些事件
// 改成一个事件一个事务去执行，坏事件就按原来的语义被隔离出来（见 settler.applyBatch）。
// 锁（技术方案 §3.6）：执行任何 op 之前，lockBatch 先按 account_id 从小到大锁住批次要动的所有余额行，
// 再按 id 从小到大锁住所有订单行，和 PlaceOrder、SettleTrade、ReleaseHold、Faucet 的全局顺序一致。
// 执行时批次已经握着它要读或改的所有余额行和订单行（其余都是插入新行），中途没有要等的锁，也就闭合不了死锁环。
// 万一还是死锁（1213），整个批次重试一次（retryOnDeadlock）；再失败就交给结算 goroutine 的逐个路径。
func (l *Ledger) SettleBatch(ctx context.Context, ops []BatchOp) error {
	return retryOnDeadlock(func() error { return l.settleBatchTx(ctx, ops) })
}

// settleBatchTx is one attempt of SettleBatch: BEGIN → lock in global order → apply each op → COMMIT.
// settleBatchTx 是 SettleBatch 的一次尝试：BEGIN → 按全局顺序加锁 → 逐个执行 op → COMMIT。
func (l *Ledger) settleBatchTx(ctx context.Context, ops []BatchOp) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // any error: nothing of the batch is kept 任何错误：批次的东西一条都不留

	held, err := l.lockBatch(ctx, tx, ops)
	if err != nil {
		return err
	}
	for i, op := range ops {
		switch {
		case op.Trade != nil && op.Release == nil:
			err = l.settleTradeTx(ctx, tx, *op.Trade, held)
		case op.Release != nil && op.Trade == nil:
			err = l.releaseHoldTx(ctx, tx, *op.Release, held)
		default:
			err = errors.New("op must set exactly one of Trade or Release")
		}
		if err != nil {
			// %w keeps errors.Is(err, ErrTradeMismatch) etc. working. %w 保留 errors.Is 判断。
			return fmt.Errorf("batch op %d of %d: %w", i+1, len(ops), err)
		}
	}
	return tx.Commit() // ONE commit, so ONE log flush (fsync) for the whole batch 一次提交，整批只刷一次盘
}

// userAsset is a lookup key for a user's main account. userAsset 是查用户主账户用的键。
type userAsset struct {
	userID int64
	asset  string
}

// batchLocks is what lockBatch already looked up and locked in the current batch transaction, so
// settleTradeTx / releaseHoldTx don't ask MySQL again for every event (that would be 9 extra round
// trips per trade). The single-event paths pass nil, meaning "nothing held yet": both methods are
// written so a nil *batchLocks just does the normal lookup and lock. (Calling a method on a nil
// pointer is legal in Go as long as the method doesn't read through it.)
//
// batchLocks 记着 lockBatch 在当前批次事务里已经查好并锁住的东西，这样 settleTradeTx / releaseHoldTx
// 不必每个事件都再问一遍 MySQL（每笔成交会多 9 次往返）。单个事件的路径传 nil，意思是「还什么都没锁」：
// 两个方法都处理了 nil，这时就照常查询和加锁。（Go 里对 nil 指针调用方法是合法的，只要方法不通过它去读。）
type batchLocks struct {
	accounts map[userAsset]int64 // main account id per user and asset 每个用户每种资产的主账户 id
	locked   map[int64]bool      // balances rows this transaction already holds 本事务已持有锁的余额行
}

// accountID returns the user's main account: from the batch if it was looked up there, else from
// MySQL. accountID 返回用户的主账户：批次里查过就直接用，否则查 MySQL。
func (b *batchLocks) accountID(ctx context.Context, l *Ledger, q querier, userID int64, asset string) (int64, error) {
	if b != nil {
		if id, ok := b.accounts[userAsset{userID, asset}]; ok {
			return id, nil
		}
	}
	return l.accountID(ctx, q, userID, asset)
}

// lockAccounts is the package's lockAccounts, skipped when the batch already holds every one of the
// rows. If even one is missing (it can't be, lockBatch locks every op's accounts) it locks them all
// the normal way, which is still correct. lockAccounts 就是包里的 lockAccounts；批次已经持有全部这些行时跳过。
// 只要缺一行（不会发生，lockBatch 锁了每个 op 的账户）就照常全部加锁，仍然正确。
func (b *batchLocks) lockAccounts(ctx context.Context, tx *sql.Tx, accountIDs ...int64) error {
	if b != nil && b.holdsAll(accountIDs) {
		return nil
	}
	return lockAccounts(ctx, tx, accountIDs...)
}

// holdsAll reports whether this batch already locked every one of accountIDs. holdsAll 判断本批次是否已经锁了全部这些账户。
func (b *batchLocks) holdsAll(accountIDs []int64) bool {
	for _, id := range accountIDs {
		if !b.locked[id] {
			return false
		}
	}
	return true
}

// lockBatch takes every row lock the batch needs up front, in the global order of TECH-SPEC §3.6:
// all balances rows by ascending account_id (lockAccounts sorts and removes duplicates), then all
// order rows by ascending id. It returns what it looked up and locked, for the ops to reuse.
// Without this step, op 1 might lock account 12 and op 2 account 8 — a descending order inside one
// transaction, which is exactly how deadlock cycles start.
// (The ops still lock their order rows again with SELECT … FOR UPDATE, because they need to read the
// rows; InnoDB sees this transaction already holds them and doesn't wait.)
//
// lockBatch 一开始就按技术方案 §3.6 的全局顺序拿齐批次要的所有行锁：先按 account_id 从小到大锁所有余额行
// （lockAccounts 会排序去重），再按 id 从小到大锁所有订单行。返回查到和锁住的东西，给各个 op 复用。
// 没有这一步的话，op 1 可能先锁账户 12、op 2 再锁账户 8，同一事务里出现从大到小的顺序，死锁环就是这样开始的。
// （各个 op 仍会用 SELECT … FOR UPDATE 再读一次订单行，因为要读里面的字段；InnoDB 知道本事务已经持有，不会等待。）
func (l *Ledger) lockBatch(ctx context.Context, tx *sql.Tx, ops []BatchOp) (*batchLocks, error) {
	held := &batchLocks{accounts: map[userAsset]int64{}, locked: map[int64]bool{}}
	var accounts, orders []int64
	add := func(userID int64, asset string) error {
		k := userAsset{userID, asset}
		id, ok := held.accounts[k]
		if !ok { // each account is looked up once per batch 每个账户每批只查一次
			var err error
			if id, err = l.accountID(ctx, tx, userID, asset); err != nil {
				return err
			}
			held.accounts[k] = id
		}
		accounts = append(accounts, id)
		return nil
	}

	for _, op := range ops {
		switch {
		case op.Trade != nil:
			t := op.Trade
			for _, k := range []userAsset{
				{t.BuyerUserID, assetUSDT}, {t.BuyerUserID, assetBTC},
				{t.SellerUserID, assetUSDT}, {t.SellerUserID, assetBTC},
			} {
				if err := add(k.userID, k.asset); err != nil {
					return nil, err
				}
			}
			accounts = append(accounts, AccountFeeUSDT)
			orders = append(orders, t.BuyOrderID, t.SellOrderID)
		case op.Release != nil:
			r := op.Release
			asset, _, err := holdFor(r.Side, r.LimitPrice, r.RemainingQty)
			if err != nil {
				return nil, err
			}
			if err := add(r.UserID, asset); err != nil {
				return nil, err
			}
			orders = append(orders, r.OrderID)
		}
	}
	if err := lockAccounts(ctx, tx, accounts...); err != nil {
		return nil, err
	}
	for _, id := range accounts {
		held.locked[id] = true
	}
	if err := lockOrders(ctx, tx, orders...); err != nil {
		return nil, err
	}
	return held, nil
}

// lockOrders locks order rows with SELECT … FOR UPDATE, one by one, in ascending id, after removing
// duplicates — the order-row half of TECH-SPEC §3.6. A missing id is skipped here: the op that names
// it reports the real error (ErrOrderNotFound or ErrTradeMismatch) when it runs.
// lockOrders 去重后按 id 从小到大逐行 SELECT … FOR UPDATE 锁订单行，是技术方案 §3.6 的订单行那一半。
// 不存在的 id 这里跳过：引用它的 op 执行时会报真正的错误（ErrOrderNotFound 或 ErrTradeMismatch）。
func lockOrders(ctx context.Context, tx *sql.Tx, orderIDs ...int64) error {
	sorted := slices.Clone(orderIDs)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted) // a partly filled order can appear in several trades 部分成交的单可能出现在多笔成交里
	for _, id := range sorted {
		var locked int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM orders WHERE id = ? FOR UPDATE`, id).Scan(&locked)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("lock order %d: %w", id, err)
		}
	}
	return nil
}
