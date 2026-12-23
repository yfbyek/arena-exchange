package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/yfbyek/arena-exchange/pkg/money"
)

// ErrClientOrderIDTaken means this user already has an order with the same client_order_id
// (UNIQUE (user_id, client_order_id)) under a different Idempotency-Key.
// ErrClientOrderIDTaken 表示该用户已有相同 client_order_id 的订单（但幂等键不同）。
var ErrClientOrderIDTaken = errors.New("CLIENT_ORDER_ID_TAKEN")

// ErrInvalidOrder means PlaceOrderInput broke a rule that is not a price/qty rule: unknown side,
// missing or too long Idempotency-Key, too long client_order_id. Price and qty problems come back as
// the money.Err* errors instead. The API validates first; the ledger checks again (defence in depth)
// because it is the last code before money moves. The API answers it as 400 INVALID_REQUEST.
// ErrInvalidOrder 表示下单参数违反了价格/数量以外的规则：方向不对、幂等键为空或太长、client_order_id 太长。
// 价格和数量的问题返回 money.Err* 错误。接口层会先校验，账本再查一遍（纵深防御），因为它是动钱前的最后一段代码。接口返回 400 INVALID_REQUEST。
var ErrInvalidOrder = errors.New("INVALID_REQUEST")

// Order statuses as stored in orders.status. 订单状态（orders.status 里的值）。
const (
	StatusNew             = "new"
	StatusPartiallyFilled = "partially_filled"
	StatusFilled          = "filled"
	StatusCancelled       = "cancelled"
	StatusRejected        = "rejected"
)

// holdFor says what an order locks: a buy locks USDT worth Quote(price, qty) at its own limit
// price (the most it could pay), a sell locks the BTC qty it may deliver. PlaceOrder, SettleTrade
// and ReleaseHold all use it, so the three always agree on the amount.
// Quote = (price/Tick)*(qty/Lot) is exact and can't overflow int64 (TECH-SPEC §2.2).
//
// holdFor 说明一张单冻结什么：买单按自己的限价冻结 Quote(price, qty) 的 USDT（最多可能付的钱），
// 卖单冻结它要交付的 BTC 数量。下单、结算、解冻都用它，三者算出的金额永远一致。
// Quote = (价格/Tick)×(数量/Lot)，结果精确且不会溢出（技术方案 §2.2）。
func holdFor(side string, price, qty int64) (asset string, amount int64, err error) {
	switch side {
	case "buy":
		return assetUSDT, money.Quote(price, qty), nil
	case "sell":
		return assetBTC, qty, nil
	default:
		return "", 0, fmt.Errorf("unknown side %q", side)
	}
}

// maxKeyLen is the longest Idempotency-Key and client_order_id we accept (orders.client_order_id is
// VARCHAR(64); journals.idempotency_key is VARCHAR(128) and also holds the "order:<user_id>:" prefix).
// maxKeyLen 是幂等键和 client_order_id 的最大长度（client_order_id 列是 VARCHAR(64)；
// idempotency_key 列是 VARCHAR(128)，还要放 "order:<用户>:" 前缀）。
const maxKeyLen = 64

// validateOrder re-checks a PlaceOrderInput and returns what it must hold. Price/qty errors are the
// money.Err* values (wrapped); everything else is ErrInvalidOrder. A hold of 0 would place an order
// that costs nothing, so it is refused too (can't happen once price and qty are valid, but cheap).
// validateOrder 再检查一遍下单参数，并返回要冻结的资产和金额。价格/数量错误返回 money.Err*（包装过），
// 其他返回 ErrInvalidOrder。冻结 0 等于下一张不花钱的单，也拒绝（价格数量合法时不会发生，但检查很便宜）。
func validateOrder(in PlaceOrderInput) (asset string, amount int64, err error) {
	if err := money.ValidatePrice(in.Price); err != nil {
		return "", 0, fmt.Errorf("place order: price %d: %w", in.Price, err)
	}
	if err := money.ValidateQty(in.Qty); err != nil {
		return "", 0, fmt.Errorf("place order: qty %d: %w", in.Qty, err)
	}
	if in.Side != "buy" && in.Side != "sell" {
		return "", 0, fmt.Errorf("place order: side %q: %w", in.Side, ErrInvalidOrder)
	}
	if in.IdemKey == "" || len(in.IdemKey) > maxKeyLen {
		return "", 0, fmt.Errorf("place order: Idempotency-Key must be 1–%d bytes, got %d: %w",
			maxKeyLen, len(in.IdemKey), ErrInvalidOrder)
	}
	if len(in.ClientOrderID) > maxKeyLen {
		return "", 0, fmt.Errorf("place order: client_order_id longer than %d bytes: %w", maxKeyLen, ErrInvalidOrder)
	}
	asset, amount, err = holdFor(in.Side, in.Price, in.Qty)
	if err != nil {
		return "", 0, err
	}
	if amount <= 0 {
		return "", 0, fmt.Errorf("place order: hold amount %d: %w", amount, ErrInvalidOrder)
	}
	return asset, amount, nil
}

// orderPlacedPayload is the OrderPlaced outbox event. orderPlacedPayload 是 OrderPlaced 事件内容。
type orderPlacedPayload struct {
	OrderID int64  `json:"order_id,string"`
	UserID  int64  `json:"user_id,string"`
	Side    string `json:"side"`
	Price   int64  `json:"price,string"`
	Qty     int64  `json:"qty,string"`
	Held    int64  `json:"held,string"`
}

// PlaceOrder holds the funds for a limit order and inserts the order row with status
// "new", in one transaction (TECH-SPEC §6.1). The caller (API) then sends it to the engine.
//
// Input is re-validated first (validateOrder): bad price/qty → money.Err*, bad side or key →
// ErrInvalidOrder, and nothing is written. A deadlock (MySQL 1213) retries the whole transaction once.
//
// Idempotency: the journal key is order:<user_id>:<IdemKey>. If that key was used before, nothing
// new is written and the ORIGINAL order is returned with replay=true — even if this request's body
// differs (Review Focus 4: the key wins, not the body).
//
// Money: buy holds Quote(Price, Qty) USDT, sell holds Qty BTC (TECH-SPEC §3.3b):
// available −amount / held +amount on the same account. held_remaining starts at that amount.
// Not enough available → ErrInsufficientFunds and the whole transaction (journal included) rolls
// back, so the key is not burned and a retry after a deposit works.
//
// PlaceOrder 为限价单冻结资金，并插入状态为 new 的订单，全部在一个事务里（技术方案 §6.1）。
// 之后由接口把订单发给撮合引擎。先再校验一遍参数（validateOrder）：价格/数量不对 → money.Err*，
// 方向或键不对 → ErrInvalidOrder，什么都不写。遇到死锁（MySQL 1213）整个事务重试一次。
// 幂等：journal 键是 order:<用户>:<IdemKey>。键用过就什么都不写，返回原订单且 replay=true，
// 即使这次请求体不同（Review Focus 4：以键为准，不看请求体）。
// 资金：买单冻结 Quote(Price, Qty) USDT，卖单冻结 Qty BTC（技术方案 §3.3b）：同一账户可用 −金额、冻结 +金额。
// held_remaining 初始就是这个金额。余额不足 → ErrInsufficientFunds，整个事务（包括 journal）回滚，
// 键不会被占用，充值后重试可以成功。
func (l *Ledger) PlaceOrder(ctx context.Context, in PlaceOrderInput) (o Order, replay bool, err error) {
	asset, amount, err := validateOrder(in)
	if err != nil {
		return Order{}, false, err
	}
	// The whole transaction is retried once on a deadlock (MySQL 1213); see retryOnDeadlock.
	// 遇到死锁（MySQL 1213）整个事务重试一次，见 retryOnDeadlock。
	err = retryOnDeadlock(func() error {
		var txErr error
		o, replay, txErr = l.placeOrderTx(ctx, in, asset, amount)
		return txErr
	})
	return o, replay, err
}

// placeOrderTx is one attempt of PlaceOrder: one transaction from BEGIN to COMMIT, for input that
// validateOrder already accepted. placeOrderTx 是 PlaceOrder 的一次尝试：从 BEGIN 到 COMMIT 的一个事务，输入已通过 validateOrder。
func (l *Ledger) placeOrderTx(ctx context.Context, in PlaceOrderInput, asset string, amount int64) (o Order, replay bool, err error) {
	key := fmt.Sprintf("order:%d:%s", in.UserID, in.IdemKey)

	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return Order{}, false, err
	}
	defer tx.Rollback() // undo everything on any early return 任何提前返回都整体撤销

	// 1. Journal. A duplicate key means this request was already processed: load and return that order.
	// 1. journal。键重复说明请求处理过了：读出原订单返回。
	jid, dup, err := insertJournal(ctx, tx, "hold", "order", strconv.FormatInt(in.OrderID, 10), key)
	if err != nil {
		return Order{}, false, err
	}
	if dup {
		_ = tx.Rollback() // release the connection before reading on the pool 先释放连接再在连接池上读
		o, err := l.orderByJournalKey(ctx, key, in.UserID)
		return o, err == nil, err
	}

	// 2–3. Hold: available −amount (guarded, may fail with ErrInsufficientFunds), then held +amount.
	// Only one account is touched, and the conditional UPDATE locks it, so no lockAccounts needed.
	// 2–3. 冻结：可用 −金额（有条件，可能余额不足），再冻结 +金额。只动一个账户，条件更新本身就加了行锁，不用 lockAccounts。
	acct, err := l.accountID(ctx, tx, in.UserID, asset)
	if err != nil {
		return Order{}, false, err
	}
	if err := move(ctx, tx, jid, acct, asset, bucketAvailable, -amount); err != nil {
		return Order{}, false, err
	}
	if err := move(ctx, tx, jid, acct, asset, bucketHeld, amount); err != nil {
		return Order{}, false, err
	}

	// 4. Business row: the order itself, status new, holding `amount`.
	// 4. 业务数据：订单本身，状态 new，冻结 amount。
	o = Order{
		ID: in.OrderID, UserID: in.UserID, Side: in.Side, Price: in.Price, Qty: in.Qty,
		HeldRemaining: amount, Status: StatusNew, ClientOrderID: in.ClientOrderID, CreatedAt: nowUTC(),
	}
	clientID := sql.NullString{String: in.ClientOrderID, Valid: in.ClientOrderID != ""} // "" → NULL, so many orders can omit it 空串存 NULL，唯一索引允许多个 NULL
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO orders (id, user_id, pair, side, type, price, qty, filled_qty, held_remaining, status, client_order_id, created_at)
		 VALUES (?, ?, ?, ?, 'limit', ?, ?, 0, ?, ?, ?, ?)`,
		o.ID, o.UserID, pairBTCUSDT, o.Side, o.Price, o.Qty, o.HeldRemaining, o.Status, clientID, o.CreatedAt); err != nil {
		// Only uq_client (user_id, client_order_id) is the client's fault. A PRIMARY hit means the order
		// id is already taken — an id-generator bug (see ids.EnsureAbove) — so it stays a real error.
		// 只有 uq_client（user_id, client_order_id）是客户端的问题。撞主键说明订单号已被占用，是 ID 生成器的 bug
		// （见 ids.EnsureAbove），所以要当成真正的错误返回。
		if key, dup := duplicateKeyName(err); dup && key == "uq_client" {
			return Order{}, false, ErrClientOrderIDTaken
		}
		return Order{}, false, fmt.Errorf("insert order %d: %w", o.ID, err)
	}

	// 5. Outbox. 5. 写 outbox。
	if err := writeOutbox(ctx, tx, "OrderPlaced", strconv.FormatInt(o.ID, 10), orderPlacedPayload{
		OrderID: o.ID, UserID: o.UserID, Side: o.Side, Price: o.Price, Qty: o.Qty, Held: amount,
	}); err != nil {
		return Order{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Order{}, false, err
	}
	return o, false, nil
}

// orderByJournalKey loads the order a PlaceOrder journal points to (journals.ref_id = order id).
// orderByJournalKey 通过下单 journal 的 ref_id（即订单号）读出原订单。
func (l *Ledger) orderByJournalKey(ctx context.Context, key string, userID int64) (Order, error) {
	var refID string
	if err := l.db.QueryRowContext(ctx,
		`SELECT ref_id FROM journals WHERE idempotency_key = ?`, key).Scan(&refID); err != nil {
		return Order{}, fmt.Errorf("replay %q: %w", key, err)
	}
	id, err := strconv.ParseInt(refID, 10, 64)
	if err != nil {
		return Order{}, fmt.Errorf("replay %q: bad ref_id %q", key, refID)
	}
	return l.OrderByID(ctx, id, userID)
}

// orderCols is the column list scanOrder expects, in this order. orderCols 是 scanOrder 需要的列，顺序一致。
const orderCols = `id, user_id, side, price, qty, filled_qty, held_remaining, status, client_order_id, created_at`

// scanOrder reads one row selected with orderCols. scanOrder 读取一行按 orderCols 查询的结果。
func scanOrder(row interface{ Scan(...any) error }) (Order, error) {
	var o Order
	var clientID sql.NullString // NULL when the client sent none 客户端没传时是 NULL
	err := row.Scan(&o.ID, &o.UserID, &o.Side, &o.Price, &o.Qty, &o.FilledQty, &o.HeldRemaining,
		&o.Status, &clientID, &o.CreatedAt)
	o.ClientOrderID = clientID.String
	o.CreatedAt = o.CreatedAt.UTC()
	return o, err
}

// OrderByID returns the order if it belongs to userID. Another user's order gives ErrOrderNotFound,
// exactly like a missing one, so the API never reveals that someone else's order exists (Review Focus 3).
// OrderByID 返回属于 userID 的订单。别人的订单和不存在的订单一样返回 ErrOrderNotFound，
// 这样接口不会泄露别人的订单存在（Review Focus 3）。
func (l *Ledger) OrderByID(ctx context.Context, id, userID int64) (Order, error) {
	o, err := scanOrder(l.db.QueryRowContext(ctx,
		`SELECT `+orderCols+` FROM orders WHERE id = ? AND user_id = ?`, id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrOrderNotFound
	}
	if err != nil {
		return Order{}, fmt.Errorf("order %d: %w", id, err)
	}
	return o, nil
}

// UserOrders lists one user's orders, newest first. status "open" means new + partially_filled,
// "" means all, anything else is matched exactly (e.g. "filled"). limit > 0 returns at most that many:
// the newest ones that match status. limit <= 0 means no limit (every matching order), which is what
// GET /v1/orders does when the client sends no ?limit=. The cut is a SQL LIMIT placed after WHERE and
// ORDER BY, so MySQL filters and sorts first and sends back only those rows; we never load every row
// into Go just to drop most of them.
// UserOrders 列出某用户的订单，最新的在前。status 为 "open" 表示 new + partially_filled，"" 表示全部，其他值精确匹配。
// limit > 0 时最多返回这么多张，取符合 status 的最新几张；limit <= 0 表示不限（返回全部符合的订单），
// GET /v1/orders 不带 ?limit= 时就是这样。截断用 SQL 的 LIMIT，写在 WHERE 和 ORDER BY 之后：
// MySQL 先过滤和排序，只把这几行发回来，不会把所有行读进 Go 再丢掉大部分。
func (l *Ledger) UserOrders(ctx context.Context, userID int64, status string, limit int) ([]Order, error) {
	q := `SELECT ` + orderCols + ` FROM orders WHERE user_id = ?`
	args := []any{userID}
	switch status {
	case "":
	case "open":
		q += ` AND status IN ('new', 'partially_filled')`
	default:
		q += ` AND status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY id DESC`
	if limit > 0 {
		q += ` LIMIT ?`
		args = append(args, limit)
	}
	return l.queryOrders(ctx, q, args...)
}

// OpenOrders lists every user's open orders (new + partially_filled) in id order, which is time
// order because ids come from internal/ids. The engine replays them on startup to rebuild the book
// with the same time priority (TECH-SPEC §5.4). Uses index (status, id).
// OpenOrders 按 id（也就是时间）顺序列出所有用户的挂单。引擎启动时按这个顺序重放，
// 重建出时间优先级一致的订单簿（技术方案 §5.4）。走 (status, id) 索引。
func (l *Ledger) OpenOrders(ctx context.Context) ([]Order, error) {
	return l.queryOrders(ctx,
		`SELECT `+orderCols+` FROM orders WHERE status IN ('new', 'partially_filled') ORDER BY id`)
}

// MaxID returns the largest id stored in orders or trades (0 when both are empty). Both kinds of
// id come from internal/ids, so the exchange calls ids.EnsureAbove(MaxID) at startup to make sure a
// restarted process never issues an id that is already taken or older than stored ones.
// MaxID 返回 orders 和 trades 两张表里最大的 id（都为空时是 0）。两种 id 都来自 internal/ids，
// 所以交易所启动时调 ids.EnsureAbove(MaxID)，保证重启后的进程不会发出已被占用或比库里更旧的 id。
func (l *Ledger) MaxID(ctx context.Context) (int64, error) {
	var id int64
	// MAX over a PRIMARY KEY reads one end of the index, so each subquery is instant.
	// 对主键取 MAX 只读索引的一端，每个子查询都是瞬间完成。
	err := l.db.QueryRowContext(ctx,
		`SELECT GREATEST(COALESCE((SELECT MAX(id) FROM orders), 0),
		                 COALESCE((SELECT MAX(id) FROM trades), 0))`).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("max id: %w", err)
	}
	return id, nil
}

// queryOrders runs a SELECT of orderCols and scans every row. queryOrders 执行查询并读出所有订单。
func (l *Ledger) queryOrders(ctx context.Context, q string, args ...any) ([]Order, error) {
	rows, err := l.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query orders: %w", err)
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		o, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
