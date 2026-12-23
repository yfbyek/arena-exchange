package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/internal/settler"
	"github.com/yfbyek/arena-exchange/internal/testdb"
)

const adminKey = "test-admin"

// env is a whole exchange in one test: real ledger on arena_test, real engine and settler goroutines,
// and the Hertz server called in-process through ut.PerformRequest (no network).
// env 是测试里的一整个交易所：arena_test 上的真实账本、真实的引擎和结算 goroutine，Hertz 服务用 ut.PerformRequest 进程内调用（不走网络）。
type env struct {
	t    *testing.T
	h    *server.Hertz
	db   *sql.DB
	l    *ledger.Ledger
	eng  *engine.Engine
	hub  *Hub // running (every 20 ms) only when run is true 只有 run 为 true 时才运行（每 20 毫秒）
	deps Deps // what h was built with, to build a real-port server (stream tests) 构建 h 用的依赖，推送测试用它起真实端口的服务
	seq  int
}

// testHubConfig: fast ticks so stream tests don't wait; a small client limit. 周期很短，推送测试不用久等；客户端上限很小。
var testHubConfig = HubConfig{Interval: 20 * time.Millisecond, Buffer: 16, MaxClients: 4, PerIP: 4,
	Heartbeat: time.Minute, MaxLifetime: time.Hour, WriteTimeout: 2 * time.Second}

// newEnv starts engine + settler (unless run is false: then the engine is built with zero-size
// buffers and never runs, so every TrySubmit fails — the BUSY case).
// newEnv 启动引擎和结算（run 为 false 时引擎缓冲为 0 且不运行，每次 TrySubmit 都失败，用来测 BUSY）。
func newEnv(t *testing.T, run bool) *env {
	t.Helper()
	db := testdb.Open(t)
	l := ledger.New(db)
	var eng *engine.Engine
	var hub *Hub
	if run {
		eng = engine.New(ids.NewID, 64, 64)
		hub = NewHub(eng, l, testHubConfig)
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(3)
		go func() { defer wg.Done(); eng.Run(ctx) }()
		go func() { defer wg.Done(); settler.Run(ctx, eng.Events(), l, settler.DefaultBackoff) }()
		go func() { defer wg.Done(); hub.Run(ctx) }()
		// Cleanups run last-in first-out, so this runs before testdb closes the pool.
		// Cleanup 后进先出，所以这一步在 testdb 关闭连接池之前执行。
		t.Cleanup(func() { cancel(); wg.Wait() })
	} else {
		eng = engine.New(ids.NewID, 0, 0)
		hub = NewHub(eng, l, testHubConfig) // never runs 不运行
	}
	// Every in-process request comes from the same peer (0.0.0.0), and some tests register more users than
	// the default 5 per minute, so register gets a roomy limiter here; ratelimit_test.go tests the real one.
	// Orders keep the default limits. 进程内的请求都来自同一个对端（0.0.0.0），有的测试注册的用户超过默认每分钟 5 个，
	// 所以这里给注册一个宽松的限流器；真实限额在 ratelimit_test.go 里测。下单用默认限额。
	deps := Deps{DB: db, Ledger: l, Engine: eng, AdminKey: adminKey, Hub: hub,
		RegisterLimiter: NewIPLimiter(RateLimit{Rate: 1000, Burst: 1000}, nil),
		Now:             func() time.Time { return time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC) }}
	return &env{t: t, h: NewServer(":0", deps), db: db, l: l, eng: eng, hub: hub, deps: deps}
}

// do sends one request and returns status and body. do 发一个请求，返回状态码和响应体。
func (e *env) do(method, path, body string, headers ...ut.Header) (int, []byte) {
	e.t.Helper()
	var b *ut.Body
	if body != "" {
		b = &ut.Body{Body: strings.NewReader(body), Len: len(body)}
		headers = append(headers, ut.Header{Key: "Content-Type", Value: "application/json"})
	}
	w := ut.PerformRequest(e.h.Engine, method, path, b, headers...)
	return w.Code, w.Body.Bytes()
}

func key(k string) ut.Header  { return ut.Header{Key: "X-API-Key", Value: k} }
func idem(k string) ut.Header { return ut.Header{Key: "Idempotency-Key", Value: k} }

// user registers and funds (faucet) a new user and returns its API key. user 注册并领水，返回 API key。
func (e *env) user() string {
	e.t.Helper()
	e.seq++
	code, body := e.do("POST", "/v1/auth/register", fmt.Sprintf(`{"email":"u%d-%d@test.io"}`, e.seq, time.Now().UnixNano()))
	require.Equal(e.t, 201, code, string(body))
	var r struct {
		APIKey string `json:"api_key"`
	}
	require.NoError(e.t, json.Unmarshal(body, &r))
	code, body = e.do("POST", "/v1/faucet", "", key(r.APIKey))
	require.Equal(e.t, 200, code, string(body))
	return r.APIKey
}

// place submits an order and decodes it. place 下单并解析返回的订单。
func (e *env) place(k, side, price, qty, idemKey string) (int, orderJSON) {
	e.t.Helper()
	code, body := e.do("POST", "/v1/orders", fmt.Sprintf(`{"side":%q,"price":%q,"qty":%q}`, side, price, qty), key(k), idem(idemKey))
	var o orderJSON
	if code < 300 {
		require.NoError(e.t, json.Unmarshal(body, &o), string(body))
	}
	return code, o
}

func (e *env) balances(k string) map[string]balanceJSON {
	e.t.Helper()
	code, body := e.do("GET", "/v1/balances", "", key(k))
	require.Equal(e.t, 200, code, string(body))
	var bs []balanceJSON
	require.NoError(e.t, json.Unmarshal(body, &bs))
	out := map[string]balanceJSON{}
	for _, b := range bs {
		out[b.Asset] = b
	}
	return out
}

func (e *env) count(q string) int {
	e.t.Helper()
	var n int
	require.NoError(e.t, e.db.QueryRow(q).Scan(&n))
	return n
}

func (e *env) requireRecon() {
	e.t.Helper()
	code, body := e.do("GET", "/v1/admin/reconciliation", "", ut.Header{Key: "X-Admin-Key", Value: adminKey})
	require.Equal(e.t, 200, code)
	require.JSONEq(e.t, `{"ok":true,"mismatches":[]}`, string(body))
}

// ── happy paths 正常流程 ───────────────────────────────────────────────────

func TestRegister(t *testing.T) {
	e := newEnv(t, true)
	code, body := e.do("POST", "/v1/auth/register", `{"email":"reg@test.io"}`)
	require.Equal(t, 201, code)
	var r map[string]any
	require.NoError(t, json.Unmarshal(body, &r))
	require.IsType(t, "", r["user_id"]) // IDs are strings ID 是字符串
	require.True(t, strings.HasPrefix(r["api_key"].(string), "ak_"))

	code, body = e.do("POST", "/v1/auth/register", `{"email":"reg@test.io"}`)
	require.Equal(t, 409, code)
	require.Equal(t, "EMAIL_TAKEN", decodeError(t, body).Code)

	for _, bad := range []string{`{"email":"nope"}`, `{"email":""}`, `{}`, `not json`, `{"email":"A <a@b.io>"}`} {
		code, body = e.do("POST", "/v1/auth/register", bad)
		require.Equal(t, 400, code, bad)
		require.Equal(t, "INVALID_REQUEST", decodeError(t, body).Code, bad)
	}
}

func TestFaucetAndBalances(t *testing.T) {
	e := newEnv(t, true)
	k := e.user() // claims the faucet once 领过一次
	require.Equal(t, map[string]balanceJSON{
		"USDT": {Asset: "USDT", Available: "10000.000000", Held: "0.000000"},
		"BTC":  {Asset: "BTC", Available: "1.00000000", Held: "0.00000000"},
	}, e.balances(k))

	code, body := e.do("POST", "/v1/faucet", "", key(k))
	require.Equal(t, 409, code)
	require.Equal(t, "FAUCET_ALREADY_CLAIMED", decodeError(t, body).Code)
}

func TestFaucetReturnsBalances(t *testing.T) {
	e := newEnv(t, true)
	_, body := e.do("POST", "/v1/auth/register", `{"email":"f@test.io"}`)
	var r struct {
		APIKey string `json:"api_key"`
	}
	require.NoError(t, json.Unmarshal(body, &r))
	code, body := e.do("POST", "/v1/faucet", "", key(r.APIKey))
	require.Equal(t, 200, code)
	require.JSONEq(t, `{"balances":[{"asset":"USDT","available":"10000.000000","held":"0.000000"},
		{"asset":"BTC","available":"1.00000000","held":"0.00000000"}]}`, string(body))
}

func TestPlaceOrder(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	code, o := e.place(k, "buy", "50000.00", "0.1000", "k1")
	require.Equal(t, 201, code)
	require.Equal(t, "buy", o.Side)
	require.Equal(t, "50000.00", o.Price)
	require.Equal(t, "0.1000", o.Qty)
	require.Equal(t, "0.0000", o.FilledQty)
	require.Equal(t, "new", o.Status)
	require.Nil(t, o.ClientOrderID)
	_, err := time.Parse(time.RFC3339Nano, o.CreatedAt)
	require.NoError(t, err)
	require.Equal(t, balanceJSON{Asset: "USDT", Available: "5000.000000", Held: "5000.000000"}, e.balances(k)["USDT"])

	// Same key, different body → the original order, 200, nothing held twice (Review Focus 4).
	// 同一幂等键、不同请求体 → 返回原订单、200，不会重复冻结（第 4 条）。
	code, again := e.place(k, "sell", "60000.00", "0.2000", "k1")
	require.Equal(t, 200, code)
	require.Equal(t, o, again)
	require.Equal(t, "5000.000000", e.balances(k)["USDT"].Held)

	// client_order_id is echoed back. client_order_id 会原样返回。
	code, body := e.do("POST", "/v1/orders", `{"side":"sell","price":"70000.00","qty":"0.0100","client_order_id":"mine-1"}`, key(k), idem("k2"))
	require.Equal(t, 201, code, string(body))
	require.Contains(t, string(body), `"client_order_id":"mine-1"`)
	e.requireRecon()
}

func TestPlaceOrderRequiresIdemKey(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	code, body := e.do("POST", "/v1/orders", `{"side":"buy","price":"50000.00","qty":"0.1000"}`, key(k))
	require.Equal(t, 400, code)
	require.Equal(t, "MISSING_IDEMPOTENCY_KEY", decodeError(t, body).Code)
	require.Zero(t, e.count(`SELECT COUNT(*) FROM orders`))
}

// Review Focus 2: malformed numbers are 400 INVALID_REQUEST / OUT_OF_BOUNDS, never a panic or a
// silent 0, and nothing is written to the database. 第 2 条：格式错误的数字返回 400，不 panic、不当成 0，也不写库。
func TestPlaceOrderRejectsBadNumbers(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	journals := e.count(`SELECT COUNT(*) FROM journals`)

	bad := []string{"-1", "+1", " 1", "1e3", "1.", ".5", "1,000", "", "0"}
	for i, s := range bad {
		for _, field := range []string{"price", "qty"} {
			price, qty := "50000.00", "0.1000"
			if field == "price" {
				price = s
			} else {
				qty = s
			}
			code, body := e.do("POST", "/v1/orders", fmt.Sprintf(`{"side":"buy","price":%q,"qty":%q}`, price, qty),
				key(k), idem(fmt.Sprintf("bad-%s-%d", field, i)))
			require.Equal(t, 400, code, "%s=%q", field, s)
			require.Contains(t, []string{"INVALID_REQUEST", "OUT_OF_BOUNDS"}, decodeError(t, body).Code, "%s=%q", field, s)
		}
	}
	cases := []struct{ body, code string }{
		{`{"side":"buy","price":"50000.001","qty":"0.1000"}`, "INVALID_TICK"},
		{`{"side":"buy","price":"50000.00","qty":"0.00001"}`, "INVALID_LOT"},
		{`{"side":"buy","price":"1000000.01","qty":"0.1000"}`, "OUT_OF_BOUNDS"},
		{`{"side":"buy","price":"50000.00","qty":"100.0001"}`, "OUT_OF_BOUNDS"},
		{`{"side":"buy","price":"99999999999999999999","qty":"0.1000"}`, "INVALID_REQUEST"},
		{`{"side":"buy","price":50000,"qty":"0.1000"}`, "INVALID_REQUEST"},
		{`{"side":"hold","price":"50000.00","qty":"0.1000"}`, "INVALID_REQUEST"},
		{`{"price":"50000.00","qty":"0.1000"}`, "INVALID_REQUEST"},
		{`{"side":"buy","price":"50000.00","qty":"0.1000","client_order_id":"` + strings.Repeat("x", 65) + `"}`, "INVALID_REQUEST"},
		{`not json`, "INVALID_REQUEST"},
	}
	for i, c := range cases {
		code, body := e.do("POST", "/v1/orders", c.body, key(k), idem(fmt.Sprintf("case-%d", i)))
		require.Equal(t, 400, code, c.body)
		require.Equal(t, c.code, decodeError(t, body).Code, c.body)
	}
	// Idempotency-Key longer than 64 chars (openapi maxLength). 幂等键超过 64 个字符。
	code, body := e.do("POST", "/v1/orders", `{"side":"buy","price":"50000.00","qty":"0.1000"}`, key(k), idem(strings.Repeat("k", 65)))
	require.Equal(t, 400, code)
	require.Equal(t, "INVALID_REQUEST", decodeError(t, body).Code)

	require.Zero(t, e.count(`SELECT COUNT(*) FROM orders`))
	require.Equal(t, journals, e.count(`SELECT COUNT(*) FROM journals`))
}

func TestPlaceOrderInsufficientFunds(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	code, body := e.do("POST", "/v1/orders", `{"side":"buy","price":"50000.00","qty":"1.0000"}`, key(k), idem("big"))
	require.Equal(t, 422, code)
	require.Equal(t, "INSUFFICIENT_FUNDS", decodeError(t, body).Code)
}

func TestPlaceOrderClientOrderIDTaken(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	b := `{"side":"buy","price":"1000.00","qty":"0.0100","client_order_id":"c1"}`
	code, _ := e.do("POST", "/v1/orders", b, key(k), idem("a"))
	require.Equal(t, 201, code)
	code, body := e.do("POST", "/v1/orders", b, key(k), idem("b"))
	require.Equal(t, 409, code)
	require.Equal(t, "CLIENT_ORDER_ID_TAKEN", decodeError(t, body).Code)
}

// Engine queue full → 503 BUSY; the hold is released right away and the order is marked rejected.
// 引擎队列满 → 503 BUSY；冻结立刻解除，订单标为 rejected。
func TestPlaceOrderBusyReleasesHold(t *testing.T) {
	e := newEnv(t, false)
	k := e.user()
	code, body := e.do("POST", "/v1/orders", `{"side":"buy","price":"50000.00","qty":"0.1000"}`, key(k), idem("busy"))
	require.Equal(t, 503, code)
	require.Equal(t, "BUSY", decodeError(t, body).Code)
	require.Equal(t, balanceJSON{Asset: "USDT", Available: "10000.000000", Held: "0.000000"}, e.balances(k)["USDT"])
	require.Equal(t, 1, e.count(`SELECT COUNT(*) FROM orders WHERE status = 'rejected' AND held_remaining = 0`))
	e.requireRecon()
}

func TestListOrders(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	_, o1 := e.place(k, "buy", "1000.00", "0.0100", "l1")
	_, o2 := e.place(k, "sell", "90000.00", "0.0100", "l2")
	code, _ := e.do("DELETE", "/v1/orders/"+o1.ID, "", key(k))
	require.Equal(t, 200, code)

	list := func(q string) []orderJSON {
		code, body := e.do("GET", "/v1/orders"+q, "", key(k))
		require.Equal(t, 200, code, string(body))
		var os []orderJSON
		require.NoError(t, json.Unmarshal(body, &os))
		return os
	}
	open := list("")
	require.Len(t, open, 1)
	require.Equal(t, o2.ID, open[0].ID)
	require.Equal(t, open, list("?status=open"))
	all := list("?status=all")
	require.Len(t, all, 2)
	require.Equal(t, o2.ID, all[0].ID) // newest first 最新的在前

	code, body := e.do("GET", "/v1/orders?status=weird", "", key(k))
	require.Equal(t, 400, code)
	require.Equal(t, "INVALID_REQUEST", decodeError(t, body).Code)
}

// GET /v1/orders?limit=N (1..200): at most N orders, the newest that match ?status — the cut comes after
// the filter. Without limit, or with an empty one (?limit=), every matching order comes back as before.
// GET /v1/orders?limit=N（1..200）：最多 N 张，取符合 ?status 的最新几张，先过滤再截断。
// 不带 limit 或 limit 为空（?limit=）时和以前一样返回全部符合的订单。
func TestListOrdersLimit(t *testing.T) {
	e := newEnv(t, true)
	k, other := e.user(), e.user()
	_, o1 := e.place(k, "buy", "1000.00", "0.0100", "l1")
	_, o2 := e.place(k, "buy", "1001.00", "0.0100", "l2")
	_, o3 := e.place(k, "sell", "90000.00", "0.0100", "l3")
	// The newest order of all is someone else's, and k's newest (o3) is cancelled. So with ?limit=1 the
	// open list must still find o2: a limit taken before the filter would return nothing.
	// 全表最新的一张是别人的，k 最新的一张（o3）已撤。所以 ?limit=1 的挂单列表仍要找到 o2：先截断再过滤的话会什么都拿不到。
	code, _ := e.place(other, "buy", "1002.00", "0.0100", "x1")
	require.Equal(t, 201, code)
	code, _ = e.do("DELETE", "/v1/orders/"+o3.ID, "", key(k))
	require.Equal(t, 200, code)

	cases := []struct {
		name, query string
		want        []string // order IDs, newest first 订单号，最新的在前
	}{
		{"no limit, default status (open)", "", []string{o2.ID, o1.ID}},
		{"no limit, all", "?status=all", []string{o3.ID, o2.ID, o1.ID}},
		{"empty limit is the same as none", "?status=all&limit=", []string{o3.ID, o2.ID, o1.ID}},
		{"limit 1, default status: the newest open one", "?limit=1", []string{o2.ID}},
		{"limit 1, open", "?status=open&limit=1", []string{o2.ID}},
		{"limit 1, all: the newest", "?status=all&limit=1", []string{o3.ID}},
		{"limit 2, all", "?limit=2&status=all", []string{o3.ID, o2.ID}},
		{"limit 2, open: exactly as many as there are", "?status=open&limit=2", []string{o2.ID, o1.ID}},
		{"largest limit, more than there are", "?status=all&limit=200", []string{o3.ID, o2.ID, o1.ID}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, body := e.do("GET", "/v1/orders"+c.query, "", key(k))
			require.Equal(t, 200, code, string(body))
			var os []orderJSON
			require.NoError(t, json.Unmarshal(body, &os))
			got := []string{}
			for _, o := range os {
				got = append(got, o.ID)
			}
			require.Equal(t, c.want, got)
		})
	}
}

// An invalid ?limit= on GET /v1/orders is 400 INVALID_REQUEST in the §7 error format, and the request
// stops before the ledger. To prove the second part the handler gets a ledger on a closed pool: any query
// that reached it would answer 500 INTERNAL instead (the valid limit at the end shows that it does).
// The route is registered without RequireUser, because the key lookup needs the database too.
// GET /v1/orders 的 ?limit= 不合法时按 §7 格式回 400 INVALID_REQUEST，而且请求到不了账本。为了证明后一点，
// 这里给处理函数一个连接池已关闭的账本：只要有查询走到账本，响应就会变成 500 INTERNAL（最后用一个合法的 limit 证明确实如此）。
// 路由没有挂 RequireUser，因为查密钥也要用数据库。
func TestListOrdersRejectsBadLimit(t *testing.T) {
	db, err := sql.Open("mysql", testdb.DefaultDSN) // Open only parses the DSN, it does not connect 只解析 DSN，不建立连接
	require.NoError(t, err)
	require.NoError(t, db.Close())
	a := &handlers{Deps: Deps{DB: db, Ledger: ledger.New(db)}}
	h := server.New()
	h.Use(RequestID())
	h.GET("/v1/orders", a.listOrders)

	cases := []struct{ name, query string }{
		{"zero", "?limit=0"},
		{"one above the maximum", "?limit=201"},
		{"negative", "?limit=-1"},
		{"not a number", "?limit=abc"},
		{"decimal", "?limit=1.5"},
		{"exponent", "?limit=1e2"},
		{"too large for int64", "?limit=9223372036854775808"},
		{"far too large for an int", "?limit=99999999999999999999999999"},
		{"only a space", "?limit=%20"},
		{"bad limit with status=open", "?status=open&limit=0"},
		{"bad limit with status=all", "?limit=abc&status=all"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := ut.PerformRequest(h.Engine, "GET", "/v1/orders"+c.query, nil)
			require.Equal(t, 400, w.Code, w.Body.String())
			got := decodeError(t, w.Body.Bytes())
			require.Equal(t, "INVALID_REQUEST", got.Code)
			require.Equal(t, "limit must be an integer between 1 and 200", got.Message)
			require.NotEmpty(t, got.RequestID)
			require.Equal(t, w.Header().Get("X-Request-Id"), got.RequestID)
		})
	}

	// Control: a valid limit does reach the ledger, and the closed pool turns that into 500.
	// 对照：合法的 limit 会走到账本，连接池已关闭，所以是 500。
	w := ut.PerformRequest(h.Engine, "GET", "/v1/orders?limit=1", nil)
	require.Equal(t, 500, w.Code, w.Body.String())
	require.Equal(t, "INTERNAL", decodeError(t, w.Body.Bytes()).Code)
}

func TestCancelOrder(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	_, o := e.place(k, "buy", "40000.00", "0.1000", "c1")
	require.Equal(t, "4000.000000", e.balances(k)["USDT"].Held)

	code, body := e.do("DELETE", "/v1/orders/"+o.ID, "", key(k))
	require.Equal(t, 200, code, string(body))
	var got orderJSON
	require.NoError(t, json.Unmarshal(body, &got))
	require.Equal(t, o.ID, got.ID)
	require.Equal(t, "cancelled", got.Status)
	require.Equal(t, balanceJSON{Asset: "USDT", Available: "10000.000000", Held: "0.000000"}, e.balances(k)["USDT"])

	code, body = e.do("DELETE", "/v1/orders/"+o.ID, "", key(k))
	require.Equal(t, 409, code)
	require.Equal(t, "ORDER_NOT_OPEN", decodeError(t, body).Code)

	code, body = e.do("DELETE", "/v1/orders/abc", "", key(k))
	require.Equal(t, 400, code)
	require.Equal(t, "INVALID_REQUEST", decodeError(t, body).Code)
	e.requireRecon()
}

// Review Focus 3: someone else's order looks exactly like a missing one (404), and nothing moves.
// 第 3 条：别人的订单和不存在的订单一样返回 404，资金不动。
func TestCancelOtherUsersOrder(t *testing.T) {
	e := newEnv(t, true)
	alice, bob := e.user(), e.user()
	_, o := e.place(alice, "buy", "40000.00", "0.1000", "a1")

	for _, id := range []string{o.ID, "123456789"} {
		code, body := e.do("DELETE", "/v1/orders/"+id, "", key(bob))
		require.Equal(t, 404, code)
		require.Equal(t, "ORDER_NOT_FOUND", decodeError(t, body).Code)
	}
	require.Equal(t, "4000.000000", e.balances(alice)["USDT"].Held)
	code, body := e.do("GET", "/v1/orders", "", key(alice))
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"status":"new"`)
	e.requireRecon()
}

// A buy crosses a resting sell: both see the trade in /trades/mine, the book is empty again,
// balances follow TECH-SPEC §3.3c, recon is clean.
// 买单吃掉挂着的卖单：双方在 /trades/mine 都能看到成交，订单簿变空，余额符合 §3.3c，对账干净。
func TestTradesMine(t *testing.T) {
	e := newEnv(t, true)
	seller, buyer := e.user(), e.user()
	code, _ := e.place(seller, "sell", "49000.00", "0.1000", "s1")
	require.Equal(t, 201, code)
	code, _ = e.place(buyer, "buy", "50000.00", "0.1000", "b1")
	require.Equal(t, 201, code)

	var trades []tradeJSON
	require.Eventually(t, func() bool {
		code, body := e.do("GET", "/v1/trades/mine?limit=10", "", key(seller))
		require.Equal(t, 200, code)
		require.NoError(t, json.Unmarshal(body, &trades))
		return len(trades) == 1
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, "sell", trades[0].Side)
	require.Equal(t, "49000.00", trades[0].Price)
	require.Equal(t, "0.1000", trades[0].Qty)
	require.Equal(t, "4.900000", trades[0].Fee)

	code, body := e.do("GET", "/v1/trades/mine", "", key(buyer))
	require.Equal(t, 200, code)
	require.Contains(t, string(body), `"side":"buy"`)
	require.Contains(t, string(body), `"fee":"0.000000"`)

	require.Eventually(t, func() bool { return e.balances(buyer)["BTC"].Available == "1.10000000" }, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, balanceJSON{Asset: "USDT", Available: "5100.000000", Held: "0.000000"}, e.balances(buyer)["USDT"])
	require.Equal(t, balanceJSON{Asset: "USDT", Available: "14895.100000", Held: "0.000000"}, e.balances(seller)["USDT"])

	code, body = e.do("GET", "/v1/markets/BTC-USDT/book", "")
	require.Equal(t, 200, code)
	require.JSONEq(t, `{"bids":[],"asks":[]}`, string(body))

	for _, q := range []string{"?limit=0", "?limit=201", "?limit=x"} {
		code, _ := e.do("GET", "/v1/trades/mine"+q, "", key(buyer))
		require.Equal(t, 400, code, q)
	}
	e.requireRecon()
}

func TestBook(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	e.place(k, "buy", "40000.00", "0.1000", "b1")
	e.place(k, "buy", "40000.00", "0.0500", "b2")
	e.place(k, "buy", "39000.00", "0.0100", "b3")
	e.place(k, "sell", "60000.00", "0.2000", "s1")

	code, body := e.do("GET", "/v1/markets/BTC-USDT/book", "") // public: no key 公开接口：不需要密钥
	require.Equal(t, 200, code)
	require.JSONEq(t, `{"bids":[["40000.00","0.1500"],["39000.00","0.0100"]],"asks":[["60000.00","0.2000"]]}`, string(body))

	code, body = e.do("GET", "/v1/markets/BTC-USDT/book?depth=1", "")
	require.Equal(t, 200, code)
	require.JSONEq(t, `{"bids":[["40000.00","0.1500"]],"asks":[["60000.00","0.2000"]]}`, string(body))

	for _, q := range []string{"?depth=0", "?depth=51", "?depth=x"} {
		code, _ := e.do("GET", "/v1/markets/BTC-USDT/book"+q, "")
		require.Equal(t, 400, code, q)
	}
}

// Engine not answering → 504 TIMEOUT; engine queue full → 503 BUSY.
// 引擎不回复 → 504 TIMEOUT；引擎队列满 → 503 BUSY。
func TestBookBusyAndTimeout(t *testing.T) {
	prev := bookWait
	bookWait = 50 * time.Millisecond
	t.Cleanup(func() { bookWait = prev })

	busy := newEnv(t, false) // zero buffer, not running: TrySubmit fails 缓冲为 0 且不运行
	code, body := busy.do("GET", "/v1/markets/BTC-USDT/book", "")
	require.Equal(t, 503, code)
	require.Equal(t, "BUSY", decodeError(t, body).Code)

	db := testdb.Open(t)
	stalled := engine.New(ids.NewID, 1, 1) // accepts one command but nobody runs it 能收一条命令，但没人处理
	h := NewServer(":0", Deps{DB: db, Ledger: ledger.New(db), Engine: stalled})
	w := ut.PerformRequest(h.Engine, "GET", "/v1/markets/BTC-USDT/book", nil)
	require.Equal(t, 504, w.Code)
	require.Equal(t, "TIMEOUT", decodeError(t, w.Body.Bytes()).Code)
}

func TestUnauthorized(t *testing.T) {
	e := newEnv(t, true)
	routes := [][2]string{{"POST", "/v1/faucet"}, {"GET", "/v1/balances"}, {"POST", "/v1/orders"},
		{"GET", "/v1/orders"}, {"DELETE", "/v1/orders/1"}, {"GET", "/v1/trades/mine"}}
	for _, r := range routes {
		for _, hdr := range [][]ut.Header{nil, {key("ak_wrong")}} {
			code, body := e.do(r[0], r[1], "", hdr...)
			require.Equal(t, 401, code, r)
			require.Equal(t, "UNAUTHORIZED", decodeError(t, body).Code, r)
		}
	}
}

func TestAdminReconRequiresKey(t *testing.T) {
	e := newEnv(t, true)
	code, body := e.do("GET", "/v1/admin/reconciliation", "")
	require.Equal(t, 401, code)
	require.Equal(t, "UNAUTHORIZED", decodeError(t, body).Code)
	code, _ = e.do("GET", "/v1/admin/reconciliation", "", ut.Header{Key: "X-Admin-Key", Value: "wrong"})
	require.Equal(t, 401, code)
	code, _ = e.do("GET", "/v1/admin/reconciliation", "", key(e.user())) // a user key is not an admin key 用户密钥不是管理密钥
	require.Equal(t, 401, code)
	e.requireRecon()
}

// /v1/docs and /openapi.yaml serve the raw YAML (scripts/e2e.sh and the Playwright config poll /v1/docs at
// start-up); /docs serves the interactive HTML page, which loads /openapi.yaml.
// /v1/docs 和 /openapi.yaml 返回原始 YAML（scripts/e2e.sh 和 Playwright 配置在启动时轮询 /v1/docs）；/docs 返回交互式 HTML 页面，它会加载 /openapi.yaml。
func TestDocs(t *testing.T) {
	e := newEnv(t, true)
	for _, p := range []string{"/v1/docs", "/openapi.yaml"} {
		w := ut.PerformRequest(e.h.Engine, "GET", p, nil)
		require.Equal(t, 200, w.Code, p)
		require.True(t, strings.HasPrefix(w.Body.String(), "openapi: 3.0.3"), p)
		require.Contains(t, w.Header().Get("Content-Type"), "yaml")
	}
	w := ut.PerformRequest(e.h.Engine, "GET", "/docs", nil)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Header().Get("Content-Type"), "text/html")
	require.Contains(t, w.Body.String(), `url: "/openapi.yaml"`)
	require.Contains(t, w.Body.String(), `integrity="sha384-`)
}

// ── GET /healthz ────────────────────────────────────────────────────────────

// healthzAnswerWithin is how soon /healthz must answer, whatever the database does. The compose healthcheck
// (deploy/docker-compose.yml) allows its wget 3 s, so an answer within 2 s leaves it a full second.
// healthzAnswerWithin 是 /healthz 无论数据库怎样都必须应答的时限。compose 健康检查（deploy/docker-compose.yml）只给 wget 3 秒，
// 2 秒内应答就还给它留了整整 1 秒。
const healthzAnswerWithin = 2 * time.Second

// getHealthz sends GET /healthz (no API key unless one is passed) and fails the test when no answer comes
// within healthzAnswerWithin, instead of hanging until `go test` gives up.
// getHealthz 发 GET /healthz（不传就不带 API key），超过 healthzAnswerWithin 没应答就让测试失败，而不是一直挂到 go test 超时。
func getHealthz(t *testing.T, h *server.Hertz, headers ...ut.Header) *ut.ResponseRecorder {
	t.Helper()
	// Buffer 1, so the goroutine's send never blocks and it ends as soon as the handler answers. Only a
	// handler with no time limit at all keeps it alive (blocked on a silent database) until the test binary
	// exits, and that is the failure this helper reports.
	// 缓冲为 1，goroutine 的发送不会被卡住，处理函数一应答它就结束。只有完全没有时限的处理函数才会让它一直活着
	// （卡在不应答的数据库上）直到测试进程退出，而这正是这个辅助函数要报出来的失败。
	done := make(chan *ut.ResponseRecorder, 1)
	go func() { done <- ut.PerformRequest(h.Engine, "GET", "/healthz", nil, headers...) }()
	select {
	case w := <-done:
		return w
	case <-time.After(healthzAnswerWithin):
		t.Fatalf("GET /healthz did not answer within %s", healthzAnswerWithin)
		return nil
	}
}

// GET /healthz with the database up: 200 {"status":"ok"}. It is public (no key; a wrong key changes nothing)
// and not rate limited: both limiters hold a single token on a frozen clock, so a second request through
// either of them would be 429.
// 数据库正常时 GET /healthz 回 200 {"status":"ok"}。它是公开的（不需要密钥，带错的密钥也没影响），也不限流：
// 两个限流器都只有一个令牌、时钟冻结，所以只要经过其中任何一个，第二个请求就会是 429。
func TestHealthz(t *testing.T) {
	db := testdb.Open(t)
	frozen := func() time.Time { return time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC) }
	one := RateLimit{Rate: 1, Burst: 1}
	h := NewServer(":0", Deps{DB: db, OrderLimiter: NewLimiter(one, frozen), RegisterLimiter: NewIPLimiter(one, frozen)})

	cases := []struct {
		name    string
		headers []ut.Header
	}{
		{"no API key", nil},
		{"second request: not rate limited", nil},
		{"third request: not rate limited", nil},
		{"an unknown API key is ignored", []ut.Header{key("ak_wrong")}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := getHealthz(t, h, c.headers...)
			require.Equal(t, 200, w.Code, w.Body.String())
			require.Contains(t, w.Header().Get("Content-Type"), "application/json")
			require.JSONEq(t, `{"status":"ok"}`, w.Body.String())
			require.NotEmpty(t, w.Header().Get("X-Request-Id"))
		})
	}
}

// GET /healthz with the database down: 503 DB_UNAVAILABLE in the §7 error format, within the time limit.
// The client gets one fixed message; the real error (which can name host, port and user) goes to the
// server log only, on the line that carries the request_id. The password of the DSN is in neither.
// Three ways of being down: the pool is closed, nothing listens on the port, and a server that accepts
// the connection but never speaks, so the ping must be cut off by its own timeout.
// 数据库不可用时 GET /healthz 在时限内按 §7 格式回 503 DB_UNAVAILABLE。客户端只拿到一句固定的话；真实错误（可能带主机、端口、用户名）
// 只写进服务端日志，和 request_id 在同一行。DSN 里的密码两边都不出现。
// 三种「不可用」：连接池已关闭；端口上没有服务；服务接受了连接却一直不说话，这时只能靠 ping 自己的超时来结束。
func TestHealthzDatabaseDown(t *testing.T) {
	const password = "hz-s3cret-pw"
	// open builds a pool that points at addr with the password above. sql.Open only parses the DSN, it
	// does not connect. open 建一个指向 addr、用上面密码的连接池。sql.Open 只解析 DSN，不建立连接。
	open := func(t *testing.T, addr string) *sql.DB {
		t.Helper()
		db, err := sql.Open("mysql", fmt.Sprintf("probe:%s@tcp(%s)/arena_test", password, addr))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() }) // closing twice is harmless 重复关闭没有副作用
		return db
	}
	// listen opens a loopback port. Nobody ever calls Accept: the kernel still completes the TCP handshake,
	// so a client connects fine and then waits for a MySQL greeting that never comes.
	// listen 在回环地址上开一个端口。没有人调用 Accept：内核照样完成 TCP 握手，所以客户端能连上，然后一直等不到 MySQL 的问候包。
	listen := func(t *testing.T) net.Listener {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = ln.Close() }) // closing twice only returns an error 重复关闭只是返回错误
		return ln
	}

	cases := []struct {
		name string
		db   func(t *testing.T) (db *sql.DB, addr string)
		// realErr is a part of the real error: it must be in the log and not in the answer.
		// realErr 是真实错误的一部分：日志里必须有，响应里不能有。
		realErr string
	}{
		{"the pool is closed", func(t *testing.T) (*sql.DB, string) {
			db := open(t, "127.0.0.1:3307")
			require.NoError(t, db.Close())
			return db, "127.0.0.1:3307"
		}, "sql: database is closed"},
		{"nothing listens on the port", func(t *testing.T) (*sql.DB, string) {
			ln := listen(t)
			addr := ln.Addr().String()
			require.NoError(t, ln.Close()) // the port is free again: connecting to it is refused 端口空出来了，连它会被拒绝
			return open(t, addr), addr
		}, "connection refused"},
		{"the server never answers, so the ping times out", func(t *testing.T) (*sql.DB, string) {
			addr := listen(t).Addr().String()
			return open(t, addr), addr
		}, "context deadline exceeded"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logs := captureLog(t)
			db, addr := c.db(t)
			h := NewServer(":0", Deps{DB: db})

			w := getHealthz(t, h)
			require.Equal(t, 503, w.Code, w.Body.String())
			require.Contains(t, w.Header().Get("Content-Type"), "application/json")
			got := decodeError(t, w.Body.Bytes())
			require.Equal(t, "DB_UNAVAILABLE", got.Code)
			require.Equal(t, "database unavailable", got.Message) // fixed text, never the driver's 固定文字，绝不是驱动的错误
			require.NotEmpty(t, got.RequestID)
			require.Equal(t, w.Header().Get("X-Request-Id"), got.RequestID)
			_, port, err := net.SplitHostPort(addr)
			require.NoError(t, err)
			for _, leak := range []string{c.realErr, addr, port, "probe", password} {
				require.NotContains(t, w.Body.String(), leak)
			}

			// The real error is logged once, with the request_id; the password is not logged at all.
			// 真实错误带着 request_id 记一次日志；密码完全不进日志。
			var failures []string
			for line := range strings.SplitSeq(logs(), "\n") {
				if strings.Contains(line, "database ping failed") {
					failures = append(failures, line)
				}
			}
			require.Len(t, failures, 1, logs())
			require.Contains(t, failures[0], "level=ERROR")
			require.Contains(t, failures[0], c.realErr)
			require.Contains(t, failures[0], "request_id="+got.RequestID)
			require.NotContains(t, logs(), password)
		})
	}
}

// The ping of GET /healthz runs under the request's context: once the client is gone (Hertz then cancels
// the handler's ctx, see SenseClientDisconnection in server.go) the ping stops at once instead of holding
// a connection for the full timeout. The database here is up, so only a ping that follows the request's
// ctx can fail: with a context of its own the answer would be the 200 of the control request.
// GET /healthz 的 ping 跟随请求的 context：客户端一走（Hertz 这时会取消处理函数的 ctx，见 server.go 的 SenseClientDisconnection），
// ping 立刻停下，而不是占着连接等到超时。这里的数据库是正常的，所以只有跟随请求 ctx 的 ping 才会失败：
// 如果它用的是自己的 context，结果就会和对照请求一样是 200。
func TestHealthzFollowsRequestContext(t *testing.T) {
	db := testdb.Open(t)
	a := &handlers{Deps: Deps{DB: db}}
	build := func(clientGone bool) *server.Hertz {
		h := server.New()
		h.Use(RequestID(), func(ctx context.Context, c *app.RequestContext) {
			if clientGone {
				gone, cancel := context.WithCancel(ctx)
				cancel()
				ctx = gone
			}
			c.Next(ctx)
		})
		h.GET("/healthz", a.healthz)
		return h
	}

	w := getHealthz(t, build(false)) // control: same handler, same database 对照：同一个处理函数、同一个数据库
	require.Equal(t, 200, w.Code, w.Body.String())

	w = getHealthz(t, build(true))
	require.Equal(t, 503, w.Code, w.Body.String())
	require.Equal(t, "DB_UNAVAILABLE", decodeError(t, w.Body.Bytes()).Code)
}

// GET /markets/BTC-USDT/trades: public, settled trades only, newest first, limit 1..100.
// GET /markets/BTC-USDT/trades：公开接口，只有已结算的成交，最新在前，limit 1..100。
func TestMarketTrades(t *testing.T) {
	e := newEnv(t, true)
	code, body := e.do("GET", "/v1/markets/BTC-USDT/trades", "") // no key: public 不带密钥：公开接口
	require.Equal(t, 200, code)
	require.JSONEq(t, `{"trades":[]}`, string(body))

	seller, buyer := e.user(), e.user()
	e.place(seller, "sell", "49000.00", "0.0500", "s1")
	e.place(seller, "sell", "49500.00", "0.1000", "s2")
	e.place(buyer, "buy", "50000.00", "0.1500", "b1") // takes both levels 吃掉两档

	var got marketTradesResp
	require.Eventually(t, func() bool {
		code, body := e.do("GET", "/v1/markets/BTC-USDT/trades?limit=10", "")
		require.Equal(t, 200, code)
		require.NoError(t, json.Unmarshal(body, &got))
		return len(got.Trades) == 2
	}, 5*time.Second, 20*time.Millisecond)
	// Newest first: the second fill (at 49500) has the larger ID. 最新在前：第二笔（49500）的成交号更大。
	require.Equal(t, "49500.00", got.Trades[0].Price)
	require.Equal(t, "0.1000", got.Trades[0].Qty)
	require.Equal(t, "49000.00", got.Trades[1].Price)
	require.Greater(t, got.Trades[0].ID, got.Trades[1].ID) // same length, so string order = number order 位数相同，字符串顺序即数字顺序
	_, err := time.Parse(time.RFC3339Nano, got.Trades[0].Time)
	require.NoError(t, err)
	code, body = e.do("GET", "/v1/markets/BTC-USDT/trades", "")
	require.Equal(t, 200, code)
	require.NotContains(t, string(body), "user") // no user IDs in public data 公开数据里没有用户 ID
	require.NotContains(t, string(body), "fee")

	code, body = e.do("GET", "/v1/markets/BTC-USDT/trades?limit=1", "")
	require.Equal(t, 200, code)
	require.NoError(t, json.Unmarshal(body, &got))
	require.Len(t, got.Trades, 1)

	for _, q := range []string{"?limit=0", "?limit=101", "?limit=x"} {
		code, body := e.do("GET", "/v1/markets/BTC-USDT/trades"+q, "")
		require.Equal(t, 400, code, q)
		require.Equal(t, "INVALID_REQUEST", decodeError(t, body).Code, q)
	}
}
