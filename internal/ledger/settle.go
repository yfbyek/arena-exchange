package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"github.com/yfbyek/arena-exchange/pkg/money"
)

// tradeSettledPayload is the TradeSettled outbox event. tradeSettledPayload 是 TradeSettled 事件内容。
type tradeSettledPayload struct {
	TradeID      int64 `json:"trade_id,string"`
	BuyOrderID   int64 `json:"buy_order_id,string"`
	SellOrderID  int64 `json:"sell_order_id,string"`
	BuyerUserID  int64 `json:"buyer_user_id,string"`
	SellerUserID int64 `json:"seller_user_id,string"`
	Price        int64 `json:"price,string"`
	Qty          int64 `json:"qty,string"`
	Quote        int64 `json:"quote,string"`
	Fee          int64 `json:"fee,string"`
}

// SettleTrade applies one fill from the engine to balances and orders, in one transaction.
// Called only by the settler goroutine, in engine order. Key trade:<id>: a repeat with the same
// orders, qty and price returns nil, so the settler can safely retry after any error; a repeat with
// different numbers is ErrTradeMismatch (sameAsStored).
//
// The Trade is NOT trusted: after locking, both order rows are read back and checked against it
// (see checkTradeAgainstOrders). Any disagreement → ErrTradeMismatch and nothing moves.
//
// Money (TECH-SPEC §3.3c), qty in sat, amounts in micro-USDT:
//
//	heldUsed = Quote(buy order's price, Qty)  what the buyer's order locked for this fill (price from MySQL)
//	quote    = Quote(Price, Qty)              what the buyer actually pays (maker's price ≤ buyer's limit)
//	refund   = heldUsed − quote               price improvement, back to the buyer's available
//	fee      = Fee(quote)                     0.1% floor, paid by the seller
//	buyer USDT held −heldUsed · buyer USDT avail +refund · seller USDT avail +(quote−fee) · fee USDT avail +fee
//	seller BTC held −qty · buyer BTC avail +qty
//
// USDT: −heldUsed + refund + (quote−fee) + fee = −heldUsed + heldUsed = 0. BTC: −qty + qty = 0.
// Zero rows (refund 0 when the buyer is the maker) are skipped by move.
//
// SettleTrade 把引擎的一笔成交记到余额和订单上，一个事务完成。只由结算 goroutine 按引擎顺序调用。
// 键 trade:<id>：订单、数量、价格都相同的重复调用返回 nil，所以结算 goroutine 出错后可以放心重试；
// 数字不同的重复返回 ErrTradeMismatch（sameAsStored）。
// 不相信传进来的 Trade：加锁后读回两张订单逐项核对（见 checkTradeAgainstOrders），对不上 → ErrTradeMismatch，什么都不动。
// 资金见上（技术方案 §3.3c），heldUsed 用库里买单的价格算：买方冻结 −heldUsed、可用 +退款；卖方 USDT 可用 +(成交额−手续费)；
// 手续费账户 +手续费；卖方 BTC 冻结 −qty；买方 BTC 可用 +qty。USDT 合计 0，BTC 合计 0。
// 金额为 0 的行（买方是 maker 时退款为 0）由 move 跳过。
//
// SettleTrade is one transaction around settleTradeTx; SettleBatch (batch.go) runs many
// settleTradeTx/releaseHoldTx calls in one transaction. Both paths share the same body.
// SettleTrade 是包着 settleTradeTx 的一个事务；SettleBatch（batch.go）在一个事务里跑很多次
// settleTradeTx/releaseHoldTx。两条路径共用同一段代码。
func (l *Ledger) SettleTrade(ctx context.Context, t Trade) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // a mismatch returns early: journal and everything else roll back 核对失败提前返回，journal 一起回滚
	if err := l.settleTradeTx(ctx, tx, t, nil); err != nil {
		return err
	}
	return tx.Commit()
}

// settleTradeTx is the body of SettleTrade inside a transaction the caller owns (the caller
// commits or rolls back). It writes nothing outside tx, so a batch can run many of them in a row.
// held is nil for a single trade; inside a batch it carries the accounts lockBatch already looked up
// and locked, so they are not asked for again (see batchLocks).
// settleTradeTx 是 SettleTrade 的主体，跑在调用方的事务里（由调用方提交或回滚）。
// 它只通过 tx 写库，所以一个批次可以连续跑很多次。单笔成交时 held 为 nil；在批次里它带着 lockBatch
// 已经查好并锁住的账户，不用再查一遍（见 batchLocks）。
func (l *Ledger) settleTradeTx(ctx context.Context, tx *sql.Tx, t Trade, held *batchLocks) error {
	// Checks that need no database: positive, whole ticks and whole lots. A value off the grid
	// would make Quote round silently. 不需要查库的检查：为正、整档、整手。不在格子上的值会让 Quote 悄悄取整。
	if t.Qty <= 0 || t.Qty%money.Lot != 0 || t.Price <= 0 || t.Price%money.Tick != 0 {
		return fmt.Errorf("settle trade %d: price %d / qty %d off tick or lot: %w",
			t.ID, t.Price, t.Qty, ErrTradeMismatch)
	}

	// 1. Journal. Already settled → nil, but only if it really is the same trade (sameAsStored).
	// The check reads through tx: inside a batch the first copy may be this transaction's own,
	// not yet committed row, which only tx can see.
	// 1. journal。已结算过 → 返回 nil，但前提是确实是同一笔成交（sameAsStored）。
	// 通过 tx 读：在批次里，第一份可能是本事务自己还没提交的行，只有 tx 看得见。
	jid, dup, err := insertJournal(ctx, tx, "trade", "trade", strconv.FormatInt(t.ID, 10),
		fmt.Sprintf("trade:%d", t.ID))
	if err != nil {
		return err
	}
	if dup {
		return sameAsStored(ctx, tx, t)
	}

	// Lock the up-to-5 rows we will change, ascending account_id (TECH-SPEC §3.6). In a batch they
	// are already known and locked (held), so these calls answer from memory.
	// 按 account_id 从小到大锁住最多 5 行（技术方案 §3.6）。在批次里它们已经查好并锁住（held），这些调用直接从内存返回。
	buyerUSDT, err := held.accountID(ctx, l, tx, t.BuyerUserID, assetUSDT)
	if err != nil {
		return err
	}
	buyerBTC, err := held.accountID(ctx, l, tx, t.BuyerUserID, assetBTC)
	if err != nil {
		return err
	}
	sellerUSDT, err := held.accountID(ctx, l, tx, t.SellerUserID, assetUSDT)
	if err != nil {
		return err
	}
	sellerBTC, err := held.accountID(ctx, l, tx, t.SellerUserID, assetBTC)
	if err != nil {
		return err
	}
	if err := held.lockAccounts(ctx, tx, buyerUSDT, buyerBTC, sellerUSDT, sellerBTC, AccountFeeUSDT); err != nil {
		return err
	}

	// Then lock both order rows and check the Trade against them. Accounts first, orders second —
	// the same order ReleaseHold uses (account, then order), so a cancel and a fill of the same order
	// wait for each other instead of deadlocking.
	// 再锁两张订单并核对 Trade。先账户后订单，和 ReleaseHold 的顺序（先账户后订单）一致，
	// 同一张单的撤单和成交只会互相排队，不会死锁。
	buyPrice, err := checkTradeAgainstOrders(ctx, tx, t)
	if err != nil {
		return err
	}
	heldUsed := money.Quote(buyPrice, t.Qty) // the buy order's own limit, from MySQL 用库里买单自己的限价
	quote := money.Quote(t.Price, t.Qty)
	refund := heldUsed - quote // ≥ 0 because t.Price ≤ buyPrice was checked 已核对成交价 ≤ 买方限价，所以不会为负
	fee := money.Fee(quote)

	// 2–3. Balances + entries. Held decreases first so a bug can't create money even briefly.
	// 2–3. 余额和分录。先减冻结。
	moves := []struct {
		account       int64
		asset, bucket string
		delta         int64
	}{
		{buyerUSDT, assetUSDT, bucketHeld, -heldUsed},
		{buyerUSDT, assetUSDT, bucketAvailable, refund},
		{sellerUSDT, assetUSDT, bucketAvailable, quote - fee},
		{AccountFeeUSDT, assetUSDT, bucketAvailable, fee},
		{sellerBTC, assetBTC, bucketHeld, -t.Qty},
		{buyerBTC, assetBTC, bucketAvailable, t.Qty},
	}
	for _, m := range moves {
		if err := move(ctx, tx, jid, m.account, m.asset, m.bucket, m.delta); err != nil {
			return err
		}
	}

	// 4. Business rows: the trade, then both orders. 4. 业务数据：成交记录，再更新两张订单。
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO trades (id, pair, maker_order_id, taker_order_id, buy_order_id, sell_order_id,
		                     buyer_user_id, seller_user_id, price, qty, fee, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, pairBTCUSDT, t.MakerOrderID, t.TakerOrderID, t.BuyOrderID, t.SellOrderID,
		t.BuyerUserID, t.SellerUserID, t.Price, t.Qty, fee, nowUTC()); err != nil {
		return fmt.Errorf("insert trade %d: %w", t.ID, err)
	}
	if err := fillOrder(ctx, tx, t.BuyOrderID, t.Qty, heldUsed); err != nil {
		return err
	}
	if err := fillOrder(ctx, tx, t.SellOrderID, t.Qty, t.Qty); err != nil {
		return err
	}

	// 5. Outbox. 5. 写 outbox。
	if err := writeOutbox(ctx, tx, "TradeSettled", strconv.FormatInt(t.ID, 10), tradeSettledPayload{
		TradeID: t.ID, BuyOrderID: t.BuyOrderID, SellOrderID: t.SellOrderID,
		BuyerUserID: t.BuyerUserID, SellerUserID: t.SellerUserID,
		Price: t.Price, Qty: t.Qty, Quote: quote, Fee: fee,
	}); err != nil {
		return err
	}
	return nil
}

// sameAsStored is the replay check for trade:<id>. A settler retry sends exactly the same trade, so
// it returns nil. If the stored trades row has different orders, qty or price, the engine used one
// id for two fills: answering nil would silently drop the second one, so it is ErrTradeMismatch.
// sameAsStored 是 trade:<id> 的重放检查。结算 goroutine 重试时发的是完全相同的成交，返回 nil。
// 如果库里那行 trades 的订单、数量或价格不同，说明引擎给两笔成交用了同一个 id：返回 nil 会悄悄丢掉第二笔，所以返回 ErrTradeMismatch。
func sameAsStored(ctx context.Context, q querier, t Trade) error {
	var buyID, sellID, qty, price int64
	if err := q.QueryRowContext(ctx,
		`SELECT buy_order_id, sell_order_id, qty, price FROM trades WHERE id = ?`, t.ID).
		Scan(&buyID, &sellID, &qty, &price); err != nil {
		// The journal and the trades row commit together, so a missing row is a bug.
		// journal 和 trades 行一起提交，所以查不到就是 bug。
		return fmt.Errorf("settle trade %d: journal exists but trades row can't be read: %w", t.ID, err)
	}
	if buyID != t.BuyOrderID || sellID != t.SellOrderID || qty != t.Qty || price != t.Price {
		return fmt.Errorf("settle trade %d: already settled as buy %d / sell %d / qty %d @ %d, now buy %d / sell %d / qty %d @ %d: %w",
			t.ID, buyID, sellID, qty, price, t.BuyOrderID, t.SellOrderID, t.Qty, t.Price, ErrTradeMismatch)
	}
	return nil
}

// lockedOrder is the part of an orders row SettleTrade checks. lockedOrder 是结算要核对的订单字段。
type lockedOrder struct {
	userID             int64
	side, status       string
	price, qty, filled int64
}

// checkTradeAgainstOrders locks the trade's two orders (SELECT … FOR UPDATE, ascending id) and
// checks every field the engine sent against them. It returns the buy order's stored limit price,
// which is what the buyer really held per lot. Any disagreement → ErrTradeMismatch.
//
// What must hold, and why:
//   - both orders exist, the buy order is side "buy" of t.BuyerUserID and the sell order is side
//     "sell" of t.SellerUserID — otherwise we would take money from the wrong user or bucket;
//   - t.BuyLimitPrice == the buy order's price — heldUsed must be what was actually held, or part
//     of the hold gets stuck (lower) or money is taken that was never held (higher);
//   - both orders are open (new or partially_filled) — a cancelled order's hold was already given
//     back, so there is nothing left to pay with;
//   - sell price ≤ t.Price ≤ buy price — otherwise the refund is negative or the seller sold too low;
//   - t.Qty ≤ what is left on each order — no over-fill;
//   - the maker and taker are these two orders, one each — the trades row records them.
//
// checkTradeAgainstOrders 锁住这笔成交的两张订单（SELECT … FOR UPDATE，按 id 从小到大），把引擎传来的每个字段和库里核对，
// 返回库里买单的限价（买方每手实际冻结的价格）。任何不一致 → ErrTradeMismatch。必须满足：
//   - 两张单都存在，买单是 t.BuyerUserID 的 buy，卖单是 t.SellerUserID 的 sell，否则会扣错人或扣错桶；
//   - t.BuyLimitPrice 等于买单价格：heldUsed 必须等于真正冻结的金额，偏低会让一部分冻结卡住，偏高会扣走没冻结的钱；
//   - 两张单都是挂单状态（new 或 partially_filled）：已撤的单冻结已经退回，没钱可付；
//   - 卖价 ≤ t.Price ≤ 买价：否则退款为负，或者卖方卖低了；
//   - t.Qty 不超过两张单各自的剩余数量：不能超额成交；
//   - maker 和 taker 正好是这两张单各一张：trades 表要记录它们。
func checkTradeAgainstOrders(ctx context.Context, tx querier, t Trade) (buyPrice int64, err error) {
	mismatch := func(format string, args ...any) error {
		return fmt.Errorf("settle trade %d: %s: %w", t.ID, fmt.Sprintf(format, args...), ErrTradeMismatch)
	}
	if t.BuyOrderID == t.SellOrderID {
		return 0, mismatch("buy and sell order are both %d", t.BuyOrderID)
	}
	// ORDER BY id: rows are locked in ascending id, the same global order for every settlement.
	// ORDER BY id：按 id 从小到大加锁，所有结算都用同一个顺序。
	rows, err := tx.QueryContext(ctx,
		`SELECT id, user_id, side, price, status, qty, filled_qty FROM orders
		  WHERE id IN (?, ?) ORDER BY id FOR UPDATE`, t.BuyOrderID, t.SellOrderID)
	if err != nil {
		return 0, fmt.Errorf("settle trade %d: lock orders: %w", t.ID, err)
	}
	defer rows.Close()
	got := map[int64]lockedOrder{}
	for rows.Next() {
		var id int64
		var o lockedOrder
		var price sql.NullInt64 // price is NULLable in the schema (market orders) 价格列可为 NULL（市价单）
		if err := rows.Scan(&id, &o.userID, &o.side, &price, &o.status, &o.qty, &o.filled); err != nil {
			return 0, err
		}
		o.price = price.Int64
		got[id] = o
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	buy, okBuy := got[t.BuyOrderID]
	sell, okSell := got[t.SellOrderID]
	switch {
	case !okBuy || !okSell:
		return 0, mismatch("order %d or %d not found", t.BuyOrderID, t.SellOrderID)
	case buy.side != "buy" || buy.userID != t.BuyerUserID:
		return 0, mismatch("order %d is %s of user %d, trade says buy of user %d",
			t.BuyOrderID, buy.side, buy.userID, t.BuyerUserID)
	case sell.side != "sell" || sell.userID != t.SellerUserID:
		return 0, mismatch("order %d is %s of user %d, trade says sell of user %d",
			t.SellOrderID, sell.side, sell.userID, t.SellerUserID)
	case t.BuyLimitPrice != buy.price:
		return 0, mismatch("buy limit %d, but order %d has price %d", t.BuyLimitPrice, t.BuyOrderID, buy.price)
	case !isOpen(buy.status) || !isOpen(sell.status):
		return 0, mismatch("orders not open (buy %s, sell %s)", buy.status, sell.status)
	case t.Price < sell.price || t.Price > buy.price:
		return 0, mismatch("price %d outside [sell %d, buy %d]", t.Price, sell.price, buy.price)
	case t.Qty > buy.qty-buy.filled || t.Qty > sell.qty-sell.filled:
		return 0, mismatch("qty %d over what is left (buy %d, sell %d)",
			t.Qty, buy.qty-buy.filled, sell.qty-sell.filled)
	case !(t.MakerOrderID == t.BuyOrderID && t.TakerOrderID == t.SellOrderID) &&
		!(t.MakerOrderID == t.SellOrderID && t.TakerOrderID == t.BuyOrderID):
		return 0, mismatch("maker %d / taker %d are not this trade's orders", t.MakerOrderID, t.TakerOrderID)
	}
	return buy.price, nil
}

// isOpen reports whether an order can still trade or be released. isOpen 判断订单是否还能成交或解冻。
func isOpen(status string) bool {
	return status == StatusNew || status == StatusPartiallyFilled
}

// fillOrder records a fill on one order: filled_qty += qty, held_remaining −= heldUsed, new status.
//
// Trap (TECH-SPEC §3.7): MySQL runs a single-table UPDATE's SET list LEFT TO RIGHT and later
// expressions see the NEW values. So `status = CASE …` comes FIRST, while filled_qty is still the
// old value; `filled_qty + ? = qty` then asks "will this fill complete the order?". Put it after
// filled_qty and a half fill would already look complete.
// 'cancelled' stays 'cancelled': a late fill never un-cancels an order (TECH-SPEC §6.3). SettleTrade
// already refuses fills on closed orders (checkTradeAgainstOrders), so this is only a last safety net.
// The WHERE guards turn an over-fill or over-release into an error instead of bad data.
//
// fillOrder 在一张订单上记一次成交：filled_qty 加 qty，held_remaining 减 heldUsed，更新状态。
// 坑（技术方案 §3.7）：MySQL 单表 UPDATE 的 SET 从左到右执行，后面的表达式看到的是新值。
// 所以 status 的 CASE 放在最前面，此时 filled_qty 还是旧值，`filled_qty + ? = qty` 问的是「这次成交后是否完全成交」。
// 放到 filled_qty 后面的话，成交一半就会被当成全部成交。已撤单的保持 cancelled，迟到的成交不会「取消撤单」。
// SettleTrade 已经拒绝给非挂单状态的订单记成交（checkTradeAgainstOrders），这里只是最后一道保险。
// WHERE 里的条件让超额成交、超额扣冻结变成报错，而不是写进错误数据。
func fillOrder(ctx context.Context, tx querier, orderID, qty, heldUsed int64) error {
	res, err := tx.ExecContext(ctx,
		`UPDATE orders
		    SET status = CASE WHEN status = 'cancelled' THEN 'cancelled'
		                      WHEN filled_qty + ? = qty THEN 'filled'
		                      ELSE 'partially_filled' END,
		        filled_qty     = filled_qty + ?,
		        held_remaining = held_remaining - ?
		  WHERE id = ? AND filled_qty + ? <= qty AND held_remaining >= ?`,
		qty, qty, heldUsed, orderID, qty, heldUsed)
	if err != nil {
		return fmt.Errorf("fill order %d: %w", orderID, err)
	}
	// qty > 0, so a matching row always changes: 0 rows really means missing or over-filled.
	// qty > 0，匹配到的行一定会被改动，所以 0 行就是订单不存在或超额成交。
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("fill order %d by %d: order missing or over-filled (bug)", orderID, qty)
	}
	return nil
}

// UserTrades returns the user's most recent trades, newest first, at most limit (default 50).
// Each side of a trade sees it from its own view: the buyer as "buy" with fee 0, the seller as
// "sell" with the fee. Two indexed SELECTs (buyer_user_id, seller_user_id) joined by UNION ALL,
// each already limited, then sorted and cut again — cheaper than one OR across two indexes.
// UserTrades 返回用户最近的成交，最新的在前，最多 limit 条（默认 50）。
// 买方看到 side=buy、手续费 0；卖方看到 side=sell 和手续费。两条走索引的查询用 UNION ALL 合并，
// 每条先各自限制条数，再整体排序截断，比一条 OR 查询跨两个索引更省。
func (l *Ledger) UserTrades(ctx context.Context, userID int64, limit int) ([]MyTrade, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := l.db.QueryContext(ctx,
		`(SELECT id, 'buy' AS side, price, qty, 0 AS fee, created_at FROM trades
		   WHERE buyer_user_id = ? ORDER BY id DESC LIMIT ?)
		 UNION ALL
		 (SELECT id, 'sell', price, qty, fee, created_at FROM trades
		   WHERE seller_user_id = ? ORDER BY id DESC LIMIT ?)
		 ORDER BY id DESC LIMIT ?`,
		userID, limit, userID, limit, limit)
	if err != nil {
		return nil, fmt.Errorf("trades of user %d: %w", userID, err)
	}
	defer rows.Close()
	out := []MyTrade{}
	for rows.Next() {
		var m MyTrade
		if err := rows.Scan(&m.ID, &m.Side, &m.Price, &m.Qty, &m.Fee, &m.CreatedAt); err != nil {
			return nil, err
		}
		m.CreatedAt = m.CreatedAt.UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}
