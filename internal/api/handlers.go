package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"strconv"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/yfbyek/arena-exchange/docs"
	"github.com/yfbyek/arena-exchange/internal/auth"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// How long a handler waits for the engine's answer (TECH-SPEC §7): cancel 5s (it also waits for the
// settler to release the hold), book 2s. Variables, not constants, so a test can shorten them.
// 处理函数等引擎回复的时长（技术方案 §7）：撤单 5 秒（还要等结算解冻），订单簿 2 秒。用变量而不是常量，测试可以改短。
var (
	cancelWait = 5 * time.Second
	bookWait   = 2 * time.Second
)

// handlers holds the dependencies; each route is a method, passed to Hertz as a method value
// (a.register binds the receiver, like this.register.bind(this) in JS).
// handlers 持有依赖；每个路由是一个方法，以方法值的形式交给 Hertz（a.register 自动绑定接收者，相当于 JS 的 bind）。
type handlers struct{ Deps }

// ── JSON shapes (docs/openapi.yaml). Amounts and IDs are strings: int64 above 2^53 breaks JS. ──
// ── JSON 结构（以 openapi.yaml 为准）。金额和 ID 都是字符串：超过 2^53 的 int64 在 JS 里会丢精度。──

// balanceJSON: available/held formatted to the asset's scale (USDT 6, BTC 8).
// balanceJSON：可用和冻结按资产精度格式化（USDT 6 位，BTC 8 位）。
type balanceJSON struct {
	Asset     string `json:"asset"`
	Available string `json:"available"`
	Held      string `json:"held"`
}

// orderJSON is the Order schema. ClientOrderID is a pointer so "none" is JSON null, not "".
// orderJSON 是 Order 结构。ClientOrderID 用指针，没有时输出 JSON null 而不是 ""。
type orderJSON struct {
	ID            string  `json:"id"`
	Side          string  `json:"side"`
	Price         string  `json:"price"`
	Qty           string  `json:"qty"`
	FilledQty     string  `json:"filled_qty"`
	Status        string  `json:"status"`
	ClientOrderID *string `json:"client_order_id"`
	CreatedAt     string  `json:"created_at"` // RFC 3339, UTC
}

// tradeJSON is one row of /trades/mine; fee is USDT (non-zero only for the seller).
// tradeJSON 是 /trades/mine 的一行；手续费单位 USDT（只有卖方非零）。
type tradeJSON struct {
	ID        string `json:"id"`
	Side      string `json:"side"`
	Price     string `json:"price"`
	Qty       string `json:"qty"`
	Fee       string `json:"fee"`
	CreatedAt string `json:"created_at"`
}

// Response structs rather than maps: a JSON encoder sorts map keys, a struct keeps the field order of
// docs/openapi.yaml ("bids" before "asks", "ok" before "mismatches"), which is easier to read and to grep.
// 响应用结构体而不是 map：JSON 编码时 map 的键会被排序，结构体保持 openapi.yaml 的字段顺序，读起来、grep 起来都更方便。
type registerResp struct {
	UserID string `json:"user_id"`
	APIKey string `json:"api_key"` // shown once, never stored in plaintext 只显示一次，明文不入库
}

type bookResp struct {
	Bids [][2]string `json:"bids"` // [price, qty], high → low 从高到低
	Asks [][2]string `json:"asks"` // [price, qty], low → high 从低到高
}

type reconResp struct {
	OK         bool     `json:"ok"`
	Mismatches []string `json:"mismatches"`
}

func toBalances(bs []ledger.Balance) []balanceJSON {
	out := make([]balanceJSON, 0, len(bs)) // non-nil, so an empty list is [] not null 非 nil，空列表输出 [] 而不是 null
	for _, b := range bs {
		scale := money.USDTScale
		if b.Asset == "BTC" {
			scale = money.BTCScale
		}
		out = append(out, balanceJSON{Asset: b.Asset, Available: money.Format(b.Available, scale), Held: money.Format(b.Held, scale)})
	}
	return out
}

func toOrder(o ledger.Order) orderJSON {
	j := orderJSON{
		ID: strconv.FormatInt(o.ID, 10), Side: o.Side, Price: money.FormatPrice(o.Price), Qty: money.FormatQty(o.Qty),
		FilledQty: money.FormatQty(o.FilledQty), Status: o.Status, CreatedAt: o.CreatedAt.UTC().Format(time.RFC3339Nano),
	}
	if o.ClientOrderID != "" {
		j.ClientOrderID = &o.ClientOrderID
	}
	return j
}

// ToEngineOrder converts a stored order to the engine's form: what is still unfilled goes on the book.
// Used for a new order (filled 0) and for restart recovery (TECH-SPEC §5.4).
// ToEngineOrder 把库里的订单转成引擎用的形式：未成交的部分进订单簿。新订单（已成交 0）和重启恢复（技术方案 §5.4）都用它。
func ToEngineOrder(o ledger.Order) engine.Order {
	side := engine.Buy
	if o.Side == "sell" {
		side = engine.Sell
	}
	return engine.Order{ID: o.ID, UserID: o.UserID, Side: side, Price: o.Price, Remaining: o.Qty - o.FilledQty}
}

// ask sends one command to the engine and waits for its answer on reply. A full queue → errBusy at once
// (backpressure: never block a request forever, TECH-SPEC §8); no answer within `wait`, or the request
// ctx ends → errTimeout. reply must have buffer 1, so a late answer never blocks the engine or settler.
// Generic ([T any]) so the same code waits for a CancelResult or a BookView.
// ask 给引擎发一条命令并在 reply 上等回复。队列满 → 立刻 errBusy（背压：绝不让请求无限等，技术方案 §8）；
// 超过 wait 没回复或请求 ctx 结束 → errTimeout。reply 缓冲必须为 1，迟到的回复也不会卡住引擎或结算。
// 用泛型（[T any]），同一段代码既能等 CancelResult 也能等 BookView。
func ask[T any](ctx context.Context, e *engine.Engine, cmd any, reply <-chan T, wait time.Duration) (T, error) {
	var zero T
	if !e.TrySubmit(cmd) {
		return zero, errBusy
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case r := <-reply:
		return r, nil
	case <-timer.C:
		return zero, errTimeout
	case <-ctx.Done():
		return zero, errTimeout
	}
}

// queryInt reads an optional integer query parameter within [lo, hi]; absent → def.
// queryInt 读取可选的整数查询参数，范围 [lo, hi]；没传就用 def。
func queryInt(c *app.RequestContext, name string, def, lo, hi int) (int, bool) {
	s := c.Query(name)
	if s == "" {
		return def, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", name+" must be an integer between "+strconv.Itoa(lo)+" and "+strconv.Itoa(hi))
		return 0, false
	}
	return n, true
}

// ── POST /v1/auth/register ──────────────────────────────────────────────────

type registerReq struct {
	Email string `json:"email,required"` // ",required": a missing field is a bind error 缺字段就是绑定错误
}

// validEmail accepts a bare address only ("a@x.io"), not "Name <a@x.io>", and at most 255 chars (the column size).
// validEmail 只接受纯地址（"a@x.io"），不接受 "Name <a@x.io>"，最多 255 个字符（列宽）。
func validEmail(s string) bool {
	if len(s) > 255 {
		return false
	}
	addr, err := mail.ParseAddress(s)
	return err == nil && addr.Name == "" && addr.Address == s
}

// register creates a user and returns its API key once: 201 {"user_id","api_key"}.
// register 创建用户，并且只此一次返回它的 API key：201。
func (a *handlers) register(ctx context.Context, c *app.RequestContext) {
	var req registerReq
	if err := c.BindAndValidate(&req); err != nil || !validEmail(req.Email) {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", `body must be {"email":"you@example.com"}`)
		return
	}
	userID, apiKey, err := auth.Register(ctx, a.DB, a.Ledger, req.Email)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusCreated, registerResp{UserID: strconv.FormatInt(userID, 10), APIKey: apiKey})
}

// ── POST /v1/faucet, GET /v1/balances ───────────────────────────────────────

// faucet credits 10,000 USDT + 1 BTC once per UTC day. No Idempotency-Key: the ledger builds the key
// faucet:<user>:<UTC date> itself (TECH-SPEC §7). 200 {"balances":[…]}.
// faucet 每个 UTC 日给 10,000 USDT + 1 BTC。不需要幂等键：账本自己用 faucet:<用户>:<UTC 日期> 当键（技术方案 §7）。
func (a *handlers) faucet(ctx context.Context, c *app.RequestContext) {
	userID := c.GetInt64(ctxUserID) // set by RequireUser 由 RequireUser 设置
	if err := a.Ledger.Faucet(ctx, userID, a.Now()); err != nil {
		writeErr(c, err)
		return
	}
	bs, err := a.Ledger.Balances(ctx, userID)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, map[string]any{"balances": toBalances(bs)})
}

// balances lists available and held per asset, USDT first. balances 列出各资产的可用和冻结，USDT 在前。
func (a *handlers) balances(ctx context.Context, c *app.RequestContext) {
	bs, err := a.Ledger.Balances(ctx, c.GetInt64(ctxUserID))
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, toBalances(bs))
}

// ── POST /v1/orders ─────────────────────────────────────────────────────────

// placeOrderReq: amounts are STRINGS (TECH-SPEC §2.4); a JSON number is a bind error, never a float.
// placeOrderReq：金额是**字符串**（技术方案 §2.4）；传 JSON 数字会绑定失败，绝不会变成浮点数。
type placeOrderReq struct {
	Side          string `json:"side,required"`
	Price         string `json:"price,required"` // "50000.00"
	Qty           string `json:"qty,required"`   // "0.5000"
	ClientOrderID string `json:"client_order_id"`
}

// maxKeyLen is the openapi maxLength of Idempotency-Key and client_order_id.
// "order:<user_id>:" + 64 chars still fits journals.idempotency_key VARCHAR(128).
// maxKeyLen 是 openapi 里幂等键和 client_order_id 的最大长度。加上 "order:<用户>:" 前缀仍放得进 VARCHAR(128)。
const maxKeyLen = 64

// parseAmount turns a decimal string into smallest units and validates it. money.Parse accepts only
// ^\d+(\.\d+)?$ (Review Focus 2), so "-1", "1e3", " 1", "" … are INVALID_REQUEST, and the validator
// gives INVALID_TICK / INVALID_LOT / OUT_OF_BOUNDS (0 and above max included).
// parseAmount 把十进制字符串转成最小单位并校验。money.Parse 只接受 ^\d+(\.\d+)?$（第 2 条），
// 所以 "-1"、"1e3"、" 1"、"" 等都是 INVALID_REQUEST；校验函数给出 INVALID_TICK / INVALID_LOT / OUT_OF_BOUNDS（包括 0 和超上限）。
func parseAmount(s string, scale int, validate func(int64) error) (int64, error) {
	v, err := money.Parse(s, scale)
	if err != nil {
		return 0, err
	}
	return v, validate(v)
}

// placeOrder validates, then holds funds and inserts the order in ONE ledger transaction, then hands the
// order to the engine without waiting for matching (TECH-SPEC §6.1). 201 new order; 200 replay of the
// same Idempotency-Key (the original order, even if this body differs — Review Focus 4).
// placeOrder 先校验，再在**一个**账本事务里冻结资金并插入订单，然后把订单交给引擎，不等撮合结果（技术方案 §6.1）。
// 新订单 201；同一幂等键的重放返回 200 和原订单（即使请求体不同，第 4 条）。
func (a *handlers) placeOrder(ctx context.Context, c *app.RequestContext) {
	idemKey := string(c.GetHeader("Idempotency-Key"))
	if idemKey == "" {
		writeError(c, http.StatusBadRequest, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required")
		return
	}
	if len(idemKey) > maxKeyLen {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "Idempotency-Key is longer than 64 characters")
		return
	}
	var req placeOrderReq
	if err := c.BindAndValidate(&req); err != nil {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", `body must be JSON with string fields "side", "price" and "qty"`)
		return
	}
	if req.Side != "buy" && req.Side != "sell" {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", `side must be "buy" or "sell"`)
		return
	}
	if len(req.ClientOrderID) > maxKeyLen {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "client_order_id is longer than 64 characters")
		return
	}
	price, err := parseAmount(req.Price, money.USDTScale, money.ValidatePrice)
	if err != nil {
		writeErr(c, err)
		return
	}
	qty, err := parseAmount(req.Qty, money.BTCScale, money.ValidateQty)
	if err != nil {
		writeErr(c, err)
		return
	}

	userID := c.GetInt64(ctxUserID)
	// Detached from the client: SenseClientDisconnection (server.go) cancels ctx when the client hangs up.
	// If that happened mid-COMMIT, the driver could report an error for a transaction that DID commit:
	// funds held, but the order never sent to the engine. So the hold + submit finish even if the client
	// leaves; a retry with the same Idempotency-Key then replays the result.
	// 和客户端断开解耦：SenseClientDisconnection（server.go）会在客户端断开时取消 ctx。如果恰好发生在 COMMIT 途中，
	// 驱动可能对一个其实已经提交的事务报错：钱冻结了，订单却没送进引擎。所以冻结和提交引擎要做完，客户端用同一个幂等键重试时拿到原结果。
	dbCtx, cancelDB := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelDB()
	o, replay, err := a.Ledger.PlaceOrder(dbCtx, ledger.PlaceOrderInput{
		OrderID: ids.NewID(), // time-ordered, so the ID is also the order's time priority 按时间递增，订单号就是时间优先级
		UserID:  userID, Side: req.Side, Price: price, Qty: qty,
		ClientOrderID: req.ClientOrderID, IdemKey: idemKey,
	})
	if err != nil {
		writeErr(c, err)
		return
	}
	if replay {
		// Already handled earlier (and already sent to the engine then): send nothing again.
		// 之前已经处理过（那时也已经发给了引擎）：这次什么都不再发。
		c.JSON(http.StatusOK, toOrder(o))
		return
	}

	if !a.Engine.TrySubmit(engine.PlaceCmd{Order: ToEngineOrder(o)}) {
		// The hold is committed but the engine never saw the order, so releasing it directly is safe
		// (TECH-SPEC §8). WithoutCancel: a client hanging up must not stop us giving the money back.
		// 冻结已提交，但引擎根本没收到这张单，所以直接解冻是安全的（技术方案 §8）。
		// WithoutCancel：客户端断开也不能打断退钱。
		relCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := a.Ledger.ReleaseHold(relCtx, ledger.Release{
			OrderID: o.ID, UserID: userID, Side: o.Side, LimitPrice: o.Price, RemainingQty: o.Qty, Reason: "rejected",
		}); err != nil {
			// Rare: the order stays "new" with its hold and recovery will load it on restart. Say 500,
			// not 503, so the client doesn't assume it was rejected and place it again.
			// 少见：订单保持 new 并冻结着，重启恢复时会加载它。回 500 而不是 503，免得客户端以为被拒绝又重下一单。
			slog.Error("release after BUSY failed", "request_id", c.GetString(ctxRequestID), "order_id", o.ID, "err", err)
			writeError(c, http.StatusInternalServerError, "INTERNAL", "internal error")
			return
		}
		writeErr(c, errBusy)
		return
	}
	c.JSON(http.StatusCreated, toOrder(o))
}

// ── GET /v1/orders, DELETE /v1/orders/:id ───────────────────────────────────

// listOrders: ?status=open (default: new + partially_filled) or ?status=all, newest first. Optional
// ?limit=1..200 keeps only the newest N orders that match status. Unlike /trades/mine there is no default:
// without limit (or with an empty ?limit=) every matching order is returned, as before the parameter
// existed, so existing clients see no change. A bad limit is 400 before the ledger is asked.
// listOrders：?status=open（默认，new + partially_filled）或 ?status=all，最新的在前。可选的 ?limit=1..200 只保留
// 符合 status 的最新 N 张。和 /trades/mine 不同，这里没有默认值：不带 limit（或 ?limit= 为空）时返回全部符合的订单，
// 和加这个参数之前一样，已有的客户端不受影响。limit 不合法时直接回 400，不会去查账本。
func (a *handlers) listOrders(ctx context.Context, c *app.RequestContext) {
	var filter string
	switch c.DefaultQuery("status", "open") {
	case "open":
		filter = "open"
	case "all":
		filter = "" // the ledger's "no filter" 账本里空串表示不过滤
	default:
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", `status must be "open" or "all"`)
		return
	}
	limit, ok := queryInt(c, "limit", 0, 1, 200) // absent → 0, the ledger's "no limit" 没传 → 0，账本里 0 表示不限
	if !ok {
		return
	}
	orders, err := a.Ledger.UserOrders(ctx, c.GetInt64(ctxUserID), filter, limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]orderJSON, 0, len(orders))
	for _, o := range orders {
		out = append(out, toOrder(o))
	}
	c.JSON(http.StatusOK, out)
}

// cancelOrder (TECH-SPEC §6.2): check ownership in MySQL first (someone else's order → 404, same as a
// missing one — Review Focus 3), then ask the engine. The engine forwards the reply channel to the
// settler, which answers only after ReleaseHold committed, so 200 means the money is really back.
// cancelOrder（技术方案 §6.2）：先在 MySQL 里核对归属（别人的订单 → 404，和不存在一样，第 3 条），再问引擎。
// 引擎把回复通道转交给结算，结算在 ReleaseHold 提交后才回复，所以 200 表示钱真的退回了。
func (a *handlers) cancelOrder(ctx context.Context, c *app.RequestContext) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, "INVALID_REQUEST", "id must be a positive integer")
		return
	}
	userID := c.GetInt64(ctxUserID)
	o, err := a.Ledger.OrderByID(ctx, id, userID)
	if err != nil {
		writeErr(c, err) // ErrOrderNotFound → 404
		return
	}
	if o.Status != ledger.StatusNew && o.Status != ledger.StatusPartiallyFilled {
		writeErr(c, ledger.ErrOrderNotOpen)
		return
	}

	reply := make(chan engine.CancelResult, 1) // buffer 1: the replier never blocks 缓冲 1：回复方不会被卡住
	res, err := ask(ctx, a.Engine, engine.CancelCmd{OrderID: id, UserID: userID, Reply: reply}, reply, cancelWait)
	if err != nil {
		writeErr(c, err) // BUSY 503 / TIMEOUT 504; a timed-out cancel may still finish later 超时的撤单之后仍可能完成
		return
	}
	if errors.Is(res.Err, engine.ErrNotFound) {
		// MySQL says open but the book no longer has it: it was just filled, or cancelled by self-trade
		// prevention, and the settler hasn't written that yet. Either way it can't be cancelled now.
		// MySQL 显示未完成，但订单簿里已经没有：刚被成交或被防自成交撤掉，结算还没写库。总之现在撤不了。
		writeErr(c, ledger.ErrOrderNotOpen)
		return
	}
	if res.Err != nil {
		writeErr(c, res.Err)
		return
	}
	o, err = a.Ledger.OrderByID(ctx, id, userID) // re-read: status is now cancelled 重新读：状态已是 cancelled
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, toOrder(o))
}

// ── GET /v1/trades/mine ─────────────────────────────────────────────────────

// myTrades: the user's latest trades, newest first, ?limit=1..200 (default 50).
// myTrades：用户最近的成交，最新的在前，?limit=1..200（默认 50）。
func (a *handlers) myTrades(ctx context.Context, c *app.RequestContext) {
	limit, ok := queryInt(c, "limit", 50, 1, 200)
	if !ok {
		return
	}
	ts, err := a.Ledger.UserTrades(ctx, c.GetInt64(ctxUserID), limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	out := make([]tradeJSON, 0, len(ts))
	for _, t := range ts {
		out = append(out, tradeJSON{
			ID: strconv.FormatInt(t.ID, 10), Side: t.Side, Price: money.FormatPrice(t.Price), Qty: money.FormatQty(t.Qty),
			Fee: money.Format(t.Fee, money.USDTScale), CreatedAt: t.CreatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	c.JSON(http.StatusOK, out)
}

// ── GET /v1/markets/BTC-USDT/book ───────────────────────────────────────────

// book asks the engine for a snapshot (the book lives only in the engine goroutine, so we ask instead
// of reading it — no shared memory, no lock). ?depth=1..50 (default 10). [[price, qty], …], best first.
// book 向引擎要一份快照（订单簿只存在于引擎 goroutine 里，所以是「问」而不是「读」：不共享内存、不加锁）。
func (a *handlers) book(ctx context.Context, c *app.RequestContext) {
	depth, ok := queryInt(c, "depth", 10, 1, 50)
	if !ok {
		return
	}
	reply := make(chan engine.BookView, 1)
	view, err := ask(ctx, a.Engine, engine.SnapshotCmd{Depth: depth, Reply: reply}, reply, bookWait)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, toBookResp(view))
}

// toBookResp formats a BookView as the Book schema. The market stream (hub.go) uses it too, so a
// `book` event carries exactly the same JSON as GET /book.
// toBookResp 把 BookView 格式化成 Book 结构。行情推送（hub.go）也用它，所以 `book` 事件和 GET /book 的 JSON 完全一样。
func toBookResp(view engine.BookView) bookResp {
	levels := func(ls []engine.LevelView) [][2]string {
		out := make([][2]string, 0, len(ls)) // non-nil, so an empty side is [] not null 非 nil，空的一边输出 []
		for _, l := range ls {
			out = append(out, [2]string{money.FormatPrice(l.Price), money.FormatQty(l.Qty)})
		}
		return out
	}
	return bookResp{Bids: levels(view.Bids), Asks: levels(view.Asks)}
}

// ── GET /v1/markets/BTC-USDT/trades ─────────────────────────────────────────

// marketTradeJSON is the MarketTrade schema: a public trade, no users, no fee. "time" is RFC 3339 UTC.
// marketTradeJSON 是 MarketTrade 结构：公开成交，没有用户和手续费。time 是 RFC 3339 UTC。
type marketTradeJSON struct {
	ID    string `json:"id"`
	Price string `json:"price"`
	Qty   string `json:"qty"`
	Time  string `json:"time"`
}

// marketTradesResp wraps the list in an object ({"trades":[…]}), the same body as the stream's
// `trades` event. marketTradesResp 把列表包在对象里，和推送的 `trades` 事件内容一样。
type marketTradesResp struct {
	Trades []marketTradeJSON `json:"trades"`
}

// toMarketTrades formats ledger rows in the order given. toMarketTrades 按给定顺序格式化账本里的成交。
func toMarketTrades(ts []ledger.MarketTrade) []marketTradeJSON {
	out := make([]marketTradeJSON, 0, len(ts))
	for _, t := range ts {
		out = append(out, marketTradeJSON{
			ID: strconv.FormatInt(t.ID, 10), Price: money.FormatPrice(t.Price), Qty: money.FormatQty(t.Qty),
			Time: t.CreatedAt.UTC().Format(time.RFC3339Nano),
		})
	}
	return out
}

// marketTrades: the pair's latest settled trades, public, newest first, ?limit=1..100 (default 50).
// marketTrades：该交易对最近的已结算成交，公开接口，最新的在前，?limit=1..100（默认 50）。
func (a *handlers) marketTrades(ctx context.Context, c *app.RequestContext) {
	limit, ok := queryInt(c, "limit", 50, 1, 100)
	if !ok {
		return
	}
	ts, err := a.Ledger.RecentTrades(ctx, limit)
	if err != nil {
		writeErr(c, err)
		return
	}
	c.JSON(http.StatusOK, marketTradesResp{Trades: toMarketTrades(ts)})
}

// ── GET /v1/admin/reconciliation ────────────────────────────────────────────

// recon runs the three ledger checks (TECH-SPEC §3.7): {"ok":true,"mismatches":[]}.
// recon 执行账本的三项检查（技术方案 §3.7）。
func (a *handlers) recon(ctx context.Context, c *app.RequestContext) {
	rep, err := a.Ledger.Reconcile(ctx)
	if err != nil {
		writeErr(c, err)
		return
	}
	mismatches := rep.Mismatches
	if mismatches == nil {
		mismatches = []string{} // [] rather than null 输出 [] 而不是 null
	}
	c.JSON(http.StatusOK, reconResp{OK: rep.OK, Mismatches: mismatches})
}

// ── GET /healthz ────────────────────────────────────────────────────────────

// healthPingTimeout bounds the database ping of GET /healthz. 1 s: a ping on a healthy pool is answered in
// about a millisecond or less, so 1 s only cuts off a ping that is stuck; and the compose healthcheck gives
// its wget 3 s (deploy/docker-compose.yml), so the 503 arrives with about 2 s to spare instead of the probe
// running out of time with no answer at all.
// healthPingTimeout 限制 GET /healthz 里数据库 ping 的时长。取 1 秒：连接池正常时 ping 大约 1 毫秒以内就有应答，1 秒只会掐掉卡住的 ping；
// compose 健康检查给 wget 3 秒（deploy/docker-compose.yml），所以 503 能提前约 2 秒送到，而不是探测超时、什么应答都没拿到。
const healthPingTimeout = time.Second

// healthResp is the Health schema, the 200 body of GET /healthz. A failed ping is not a "status" value:
// it is a 503 in the §7 error format.
// healthResp 是 Health 结构，即 GET /healthz 的 200 响应体。ping 失败不是另一种 status，而是 §7 错误格式的 503。
type healthResp struct {
	Status string `json:"status"` // always "ok" 永远是 "ok"
}

// healthz answers "can this process reach MySQL right now?" for the compose healthcheck. It pings through
// the shared pool, the same one every request uses, so it also waits for a free connection like a request
// would. 200 {"status":"ok"}; 503 DB_UNAVAILABLE when the ping fails or takes longer than
// healthPingTimeout. The timeout is added to the request's ctx, so the ping also stops when the client
// hangs up. The client gets one fixed message: the driver's error can name host, port and user, so it
// goes to the log only, with the request_id (the DSN is never logged).
// healthz 替 compose 健康检查回答「这个进程现在连得上 MySQL 吗」。它通过共用的连接池 ping（和所有请求用的是同一个），
// 所以也和普通请求一样要等到一个空闲连接。正常回 200 {"status":"ok"}；ping 失败或超过 healthPingTimeout 回 503 DB_UNAVAILABLE。
// 超时是加在请求的 ctx 上的，所以客户端断开时 ping 也会停。客户端只拿到一句固定的话：驱动的错误可能带主机、端口、用户名，
// 所以只带着 request_id 写进日志（DSN 从不记录）。
func (a *handlers) healthz(ctx context.Context, c *app.RequestContext) {
	pingCtx, cancel := context.WithTimeout(ctx, healthPingTimeout)
	defer cancel()
	if err := a.DB.PingContext(pingCtx); err != nil {
		slog.Error("healthz: database ping failed", "request_id", c.GetString(ctxRequestID), "path", string(c.Path()), "err", err)
		writeError(c, http.StatusServiceUnavailable, "DB_UNAVAILABLE", "database unavailable")
		return
	}
	c.JSON(http.StatusOK, healthResp{Status: "ok"})
}

// ── docs ────────────────────────────────────────────────────────────────────

// spec serves the hand-written docs/openapi.yaml, embedded at build time (GET /openapi.yaml and
// /v1/docs; scripts/e2e.sh and the Playwright config poll /v1/docs to see that the server is up).
// spec 返回编译时嵌入的手写 openapi.yaml（GET /openapi.yaml 和 /v1/docs；scripts/e2e.sh 和 Playwright 配置轮询 /v1/docs 判断服务是否起来了）。
func (a *handlers) spec(ctx context.Context, c *app.RequestContext) {
	c.Data(http.StatusOK, "application/yaml; charset=utf-8", docs.OpenAPI)
}

// docsPage serves the interactive docs (docs/openapi.html: Scalar renders /openapi.yaml in the browser).
// docsPage 返回交互式文档页（docs/openapi.html：Scalar 在浏览器里渲染 /openapi.yaml）。
func (a *handlers) docsPage(ctx context.Context, c *app.RequestContext) {
	c.Data(http.StatusOK, "text/html; charset=utf-8", docs.Page)
}
