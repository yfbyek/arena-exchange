package ledger

import (
	"context"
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
// Called only by the settler goroutine, in engine order. Key trade:<id>: a repeat returns nil,
// so the settler can safely retry after any error.
//
// Money (TECH-SPEC §3.3c), qty in sat, amounts in micro-USDT:
//
//	heldUsed = Quote(BuyLimitPrice, Qty)  what the buyer's order locked for this fill
//	quote    = Quote(Price, Qty)          what the buyer actually pays (maker's price ≤ buyer's limit)
//	refund   = heldUsed − quote           price improvement, back to the buyer's available
//	fee      = Fee(quote)                 0.1% floor, paid by the seller
//	buyer USDT held −heldUsed · buyer USDT avail +refund · seller USDT avail +(quote−fee) · fee USDT avail +fee
//	seller BTC held −qty · buyer BTC avail +qty
//
// USDT: −heldUsed + refund + (quote−fee) + fee = −heldUsed + heldUsed = 0. BTC: −qty + qty = 0.
// Zero rows (refund 0 when the buyer is the maker) are skipped by move.
//
// SettleTrade 把引擎的一笔成交记到余额和订单上，一个事务完成。只由结算 goroutine 按引擎顺序调用。
// 键 trade:<id>：重复调用返回 nil，所以结算 goroutine 出错后可以放心重试。
// 资金见上（技术方案 §3.3c）：买方冻结 −heldUsed、可用 +退款；卖方 USDT 可用 +(成交额−手续费)；手续费账户 +手续费；
// 卖方 BTC 冻结 −qty；买方 BTC 可用 +qty。USDT 合计 0，BTC 合计 0。金额为 0 的行（买方是 maker 时退款为 0）由 move 跳过。
func (l *Ledger) SettleTrade(ctx context.Context, t Trade) error {
	if t.Qty <= 0 || t.Price <= 0 || t.Price > t.BuyLimitPrice {
		// The engine only matches when sell price ≤ buy limit; anything else would make refund negative.
		// 引擎只在卖价 ≤ 买方限价时撮合；否则退款会是负数，说明是 bug。
		return fmt.Errorf("settle trade %d: invalid price/qty (price %d, buy limit %d, qty %d)",
			t.ID, t.Price, t.BuyLimitPrice, t.Qty)
	}
	heldUsed := money.Quote(t.BuyLimitPrice, t.Qty)
	quote := money.Quote(t.Price, t.Qty)
	refund := heldUsed - quote
	fee := money.Fee(quote)

	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// 1. Journal; already settled → nil. 1. journal；已结算过 → 返回 nil。
	jid, dup, err := insertJournal(ctx, tx, "trade", "trade", strconv.FormatInt(t.ID, 10),
		fmt.Sprintf("trade:%d", t.ID))
	if err != nil || dup {
		return err
	}

	// Lock the up-to-5 rows we will change, ascending account_id (TECH-SPEC §3.6).
	// 按 account_id 从小到大锁住最多 5 行（技术方案 §3.6）。
	buyerUSDT, err := l.accountID(ctx, tx, t.BuyerUserID, assetUSDT)
	if err != nil {
		return err
	}
	buyerBTC, err := l.accountID(ctx, tx, t.BuyerUserID, assetBTC)
	if err != nil {
		return err
	}
	sellerUSDT, err := l.accountID(ctx, tx, t.SellerUserID, assetUSDT)
	if err != nil {
		return err
	}
	sellerBTC, err := l.accountID(ctx, tx, t.SellerUserID, assetBTC)
	if err != nil {
		return err
	}
	if err := lockAccounts(ctx, tx, buyerUSDT, buyerBTC, sellerUSDT, sellerBTC, AccountFeeUSDT); err != nil {
		return err
	}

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
	return tx.Commit()
}

// fillOrder records a fill on one order: filled_qty += qty, held_remaining −= heldUsed, new status.
//
// Trap (TECH-SPEC §3.7): MySQL runs a single-table UPDATE's SET list LEFT TO RIGHT and later
// expressions see the NEW values. So `status = CASE …` comes FIRST, while filled_qty is still the
// old value; `filled_qty + ? = qty` then asks "will this fill complete the order?". Put it after
// filled_qty and a half fill would already look complete.
// 'cancelled' stays 'cancelled': a late fill never un-cancels an order (TECH-SPEC §6.3).
// The WHERE guards turn an over-fill or over-release into an error instead of bad data.
//
// fillOrder 在一张订单上记一次成交：filled_qty 加 qty，held_remaining 减 heldUsed，更新状态。
// 坑（技术方案 §3.7）：MySQL 单表 UPDATE 的 SET 从左到右执行，后面的表达式看到的是新值。
// 所以 status 的 CASE 放在最前面，此时 filled_qty 还是旧值，`filled_qty + ? = qty` 问的是「这次成交后是否完全成交」。
// 放到 filled_qty 后面的话，成交一半就会被当成全部成交。已撤单的保持 cancelled，迟到的成交不会「取消撤单」。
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
