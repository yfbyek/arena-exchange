package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/docs"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/internal/testdb"
)

// Contract test (TECH-SPEC §7.3): docs/openapi.yaml is the single source of truth, and this test proves
// the real handlers keep to it. It drives every endpoint through its success and main error cases and
// validates each response — status, Content-Type and body — against the spec with kin-openapi. It fails
// when a handler answers something the spec doesn't describe (an undocumented status, a missing or extra
// field, a code not allowed for that status), when a route exists that the spec lacks, or when the spec
// lists an operation no case exercised.
// 契约测试（技术方案 §7.3）：docs/openapi.yaml 是唯一的约定来源，这个测试证明真实的处理函数遵守它。它把每个接口的成功和主要错误情况都跑一遍，
// 用 kin-openapi 拿规范校验每个响应的状态码、Content-Type 和响应体。处理函数返回了规范没写的东西（没写的状态码、缺字段或多字段、
// 该状态码不允许的错误码）、存在规范里没有的路由、或规范里的某个操作没有被任何用例覆盖，测试都会失败。

func init() {
	// The spec describes the non-JSON bodies (YAML, HTML, the event stream) as plain strings; tell the
	// validator to read them as text instead of parsing them.
	// 规范把非 JSON 的响应体（YAML、HTML、事件流）描述成普通字符串；让校验器按文本读取，不去解析。
	for _, ct := range []string{"application/yaml", "text/html", "text/event-stream"} {
		openapi3filter.RegisterBodyDecoder(ct, openapi3filter.PlainBodyDecoder)
	}
}

// contract holds the loaded spec and which operations the test has exercised.
// contract 持有加载好的规范，并记录测试覆盖了哪些操作。
type contract struct {
	t    *testing.T
	doc  *openapi3.T
	seen map[string]bool // "GET /v1/orders" → exercised 已覆盖
}

// loadContract parses docs/openapi.yaml (the bytes the server embeds) and validates the spec itself:
// broken $refs, examples that don't match their schema, and so on.
// loadContract 解析 docs/openapi.yaml（服务嵌入的同一份字节），并校验规范本身：$ref 断了、示例不符合结构等。
func loadContract(t *testing.T) *contract {
	t.Helper()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(docs.OpenAPI)
	require.NoError(t, err)
	require.NoError(t, doc.Validate(loader.Context), "docs/openapi.yaml is not a valid OpenAPI document")
	return &contract{t: t, doc: doc, seen: map[string]bool{}}
}

// check validates one response against the operation `method tpl` (tpl as written in the spec, e.g.
// /v1/orders/{id}). IncludeResponseStatus makes an undocumented status an error (kin allows it by default).
// The headers are checked too: a header the spec marks required (Retry-After on 429) must be there and match.
// check 按规范里的操作 `method tpl` 校验一个响应。IncludeResponseStatus 让没写进规范的状态码算错误（kin 默认放行）。
// 响应头也校验：规范里标为必需的头（429 的 Retry-After）必须存在且符合格式。
func (k *contract) check(method, tpl string, status int, header http.Header, body []byte) {
	k.t.Helper()
	item := k.doc.Paths.Value(tpl)
	require.NotNil(k.t, item, "path %s is not in docs/openapi.yaml", tpl)
	op := item.GetOperation(method)
	require.NotNil(k.t, op, "%s %s is not in docs/openapi.yaml", method, tpl)

	req, err := http.NewRequest(method, tpl, nil)
	require.NoError(k.t, err)
	input := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request: req,
			Route:   &routers.Route{Spec: k.doc, Path: tpl, PathItem: item, Method: method, Operation: op},
		},
		Status:  status,
		Header:  header,
		Options: &openapi3filter.Options{IncludeResponseStatus: true, MultiError: true},
	}
	input.SetBodyBytes(body)
	err = openapi3filter.ValidateResponse(context.Background(), input)
	require.NoError(k.t, err, "%s %s → %d %s\n%s", method, tpl, status, header.Get("Content-Type"), body)
	k.seen[method+" "+tpl] = true
}

// call sends a request in-process, requires the expected status, validates the response and returns the
// body. url may differ from tpl (a real ID or query string).
// call 在进程内发请求，要求状态码符合预期，校验响应并返回响应体。url 可以和 tpl 不同（真实 ID 或查询参数）。
func (k *contract) call(e *env, method, tpl, url, body string, want int, headers ...ut.Header) []byte {
	k.t.Helper()
	var b *ut.Body
	if body != "" {
		b = &ut.Body{Body: strings.NewReader(body), Len: len(body)}
		headers = append(headers, ut.Header{Key: "Content-Type", Value: "application/json"})
	}
	w := ut.PerformRequest(e.h.Engine, method, url, b, headers...)
	require.Equal(k.t, want, w.Code, "%s %s: %s", method, url, w.Body.String())
	header := http.Header{}
	w.Header().VisitAll(func(name, value []byte) { header.Add(string(name), string(value)) })
	k.check(method, tpl, w.Code, header, w.Body.Bytes())
	return w.Body.Bytes()
}

// specTemplate turns a Hertz route (/v1/orders/:id) into the spec's form (/v1/orders/{id}).
// specTemplate 把 Hertz 路由（/v1/orders/:id）转成规范里的写法（/v1/orders/{id}）。
func specTemplate(hertzPath string) string {
	parts := strings.Split(hertzPath, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, ":") {
			parts[i] = "{" + p[1:] + "}"
		}
	}
	return strings.Join(parts, "/")
}

func TestOpenAPIContract(t *testing.T) {
	k := loadContract(t)
	e := newEnv(t, true)
	admin := ut.Header{Key: "X-Admin-Key", Value: adminKey}

	// Every Hertz route must be in the spec. 每个 Hertz 路由都必须在规范里。
	for _, r := range e.h.Routes() {
		item := k.doc.Paths.Value(specTemplate(r.Path))
		require.NotNil(t, item, "route %s %s is missing from docs/openapi.yaml", r.Method, r.Path)
		require.NotNil(t, item.GetOperation(r.Method), "route %s %s is missing from docs/openapi.yaml", r.Method, r.Path)
	}

	// ── account ──
	k.call(e, "POST", "/v1/auth/register", "/v1/auth/register", `{"email":"c1@test.io"}`, 201)
	k.call(e, "POST", "/v1/auth/register", "/v1/auth/register", `{"email":"c1@test.io"}`, 409)
	k.call(e, "POST", "/v1/auth/register", "/v1/auth/register", `{"email":"nope"}`, 400)

	_, regBody := e.do("POST", "/v1/auth/register", `{"email":"c2@test.io"}`)
	fresh := key(jsonField(t, regBody, "api_key"))
	k.call(e, "POST", "/v1/faucet", "/v1/faucet", "", 200, fresh)
	k.call(e, "POST", "/v1/faucet", "/v1/faucet", "", 409, fresh)
	k.call(e, "POST", "/v1/faucet", "/v1/faucet", "", 401)

	k.call(e, "GET", "/v1/balances", "/v1/balances", "", 200, fresh)
	k.call(e, "GET", "/v1/balances", "/v1/balances", "", 401, key("ak_wrong"))

	// ── orders ──
	seller, buyer := key(e.user()), key(e.user())
	order := `{"side":"sell","price":"49000.00","qty":"0.1000","client_order_id":"c-1"}`
	placed := k.call(e, "POST", "/v1/orders", "/v1/orders", order, 201, seller, idem("o1"))
	k.call(e, "POST", "/v1/orders", "/v1/orders", order, 200, seller, idem("o1")) // replay 重放
	k.call(e, "POST", "/v1/orders", "/v1/orders", order, 409, seller, idem("o2")) // same client_order_id 同一 client_order_id
	for i, bad := range []string{
		`{"side":"buy","price":"50000.001","qty":"0.1000"}`, // INVALID_TICK
		`{"side":"buy","price":"50000.00","qty":"0.00001"}`, // INVALID_LOT
		`{"side":"buy","price":"0","qty":"0.1000"}`,         // OUT_OF_BOUNDS
		`{"side":"hold","price":"50000.00","qty":"0.1000"}`, // INVALID_REQUEST
	} {
		k.call(e, "POST", "/v1/orders", "/v1/orders", bad, 400, buyer, idem(fmt.Sprintf("bad-%d", i)))
	}
	k.call(e, "POST", "/v1/orders", "/v1/orders", order, 400, buyer) // MISSING_IDEMPOTENCY_KEY
	k.call(e, "POST", "/v1/orders", "/v1/orders", `{"side":"buy","price":"50000.00","qty":"1.0000"}`, 422, buyer, idem("big"))
	k.call(e, "POST", "/v1/orders", "/v1/orders", order, 401, idem("x"))

	k.call(e, "GET", "/v1/orders", "/v1/orders", "", 200, seller)
	k.call(e, "GET", "/v1/orders", "/v1/orders?status=all", "", 200, seller)
	k.call(e, "GET", "/v1/orders", "/v1/orders?status=all&limit=1", "", 200, seller)
	k.call(e, "GET", "/v1/orders", "/v1/orders?status=weird", "", 400, seller)
	k.call(e, "GET", "/v1/orders", "/v1/orders?limit=0", "", 400, seller)
	k.call(e, "GET", "/v1/orders", "/v1/orders", "", 401)

	// Cross: the buyer takes the resting sell. 成交：买方吃掉挂着的卖单。
	k.call(e, "POST", "/v1/orders", "/v1/orders", `{"side":"buy","price":"50000.00","qty":"0.1000"}`, 201, buyer, idem("b1"))
	require.Eventually(t, func() bool {
		_, body := e.do("GET", "/v1/trades/mine", "", buyer)
		return strings.Contains(string(body), `"side":"buy"`)
	}, 5*time.Second, 20*time.Millisecond)
	k.call(e, "GET", "/v1/trades/mine", "/v1/trades/mine?limit=10", "", 200, buyer)
	k.call(e, "GET", "/v1/trades/mine", "/v1/trades/mine?limit=0", "", 400, buyer)
	k.call(e, "GET", "/v1/trades/mine", "/v1/trades/mine", "", 401)

	// Cancel: a fresh resting order, then the error cases. 撤单：新挂一张单，再跑错误情况。
	rest := k.call(e, "POST", "/v1/orders", "/v1/orders", `{"side":"buy","price":"1000.00","qty":"0.0100"}`, 201, buyer, idem("r1"))
	restID := jsonField(t, rest, "id")
	k.call(e, "DELETE", "/v1/orders/{id}", "/v1/orders/"+restID, "", 404, seller) // someone else's 别人的
	k.call(e, "DELETE", "/v1/orders/{id}", "/v1/orders/"+restID, "", 200, buyer)
	k.call(e, "DELETE", "/v1/orders/{id}", "/v1/orders/"+restID, "", 409, buyer)                      // already cancelled 已撤
	k.call(e, "DELETE", "/v1/orders/{id}", "/v1/orders/"+jsonField(t, placed, "id"), "", 409, seller) // filled 已成交
	k.call(e, "DELETE", "/v1/orders/{id}", "/v1/orders/abc", "", 400, buyer)
	k.call(e, "DELETE", "/v1/orders/{id}", "/v1/orders/1", "", 401)

	// ── rate limits (429 RATE_LIMITED with Retry-After) ──
	k.checkRateLimited(t)

	// ── market ──
	k.call(e, "GET", "/v1/markets/BTC-USDT/book", "/v1/markets/BTC-USDT/book", "", 200)
	k.call(e, "GET", "/v1/markets/BTC-USDT/book", "/v1/markets/BTC-USDT/book?depth=0", "", 400)
	k.call(e, "GET", "/v1/markets/BTC-USDT/trades", "/v1/markets/BTC-USDT/trades?limit=5", "", 200)
	k.call(e, "GET", "/v1/markets/BTC-USDT/trades", "/v1/markets/BTC-USDT/trades?limit=101", "", 400)
	k.checkStream(e)

	// ── admin, docs ──
	k.call(e, "GET", "/v1/admin/reconciliation", "/v1/admin/reconciliation", "", 200, admin)
	k.call(e, "GET", "/v1/admin/reconciliation", "/v1/admin/reconciliation", "", 401)
	k.call(e, "GET", "/v1/docs", "/v1/docs", "", 200)
	k.call(e, "GET", "/openapi.yaml", "/openapi.yaml", "", 200)
	k.call(e, "GET", "/docs", "/docs", "", 200)

	// ── health (its 503 DB_UNAVAILABLE is in checkInternalErrors) 健康检查（503 在 checkInternalErrors 里）──
	k.call(e, "GET", "/healthz", "/healthz", "", 200)

	// ── engine BUSY / TIMEOUT, database down ──
	k.checkEngineFailures(t)
	k.checkInternalErrors(t)

	// Every operation in the spec was exercised. 规范里的每个操作都被覆盖到。
	var missing []string
	for path, item := range k.doc.Paths.Map() {
		for method := range item.Operations() {
			if !k.seen[method+" "+path] {
				missing = append(missing, method+" "+path)
			}
		}
	}
	sort.Strings(missing)
	require.Empty(t, missing, "operations in docs/openapi.yaml that no contract case exercised")
}

// TestListOrdersLimitMatchesSpec: docs/openapi.yaml and the handler must agree on ?limit= of GET /v1/orders.
// The spec declares an optional integer 1..200 with no default (without it every matching order is
// returned); the bounds are then read from the spec and sent to the real handler: both ends are accepted,
// one step outside is 400. The contract test above validates responses only, so this is what ties the
// request parameter to the spec.
// docs/openapi.yaml 和处理函数对 GET /v1/orders 的 ?limit= 必须一致。规范里它是可选整数 1..200、没有默认值（不带就返回全部符合的订单）；
// 然后从规范里读出上下界发给真实的处理函数：两端都接受，越界一步就是 400。上面的契约测试只校验响应，所以由这个测试把请求参数和规范对上。
func TestListOrdersLimitMatchesSpec(t *testing.T) {
	k := loadContract(t)
	p := k.doc.Paths.Value("/v1/orders").Get.Parameters.GetByInAndName("query", "limit")
	require.NotNil(t, p, "GET /v1/orders has no limit query parameter in docs/openapi.yaml")
	require.False(t, p.Required)
	s := p.Schema.Value
	require.True(t, s.Type.Is("integer"))
	require.NotNil(t, s.Min)
	require.NotNil(t, s.Max)
	require.Equal(t, []float64{1, 200}, []float64{*s.Min, *s.Max})
	require.Nil(t, s.Default, "no default: without limit every matching order is returned")

	e := newEnv(t, true)
	user := key(e.user())
	lo, hi := int(*s.Min), int(*s.Max)
	for _, c := range []struct{ limit, want int }{{lo, 200}, {hi, 200}, {lo - 1, 400}, {hi + 1, 400}} {
		k.call(e, "GET", "/v1/orders", fmt.Sprintf("/v1/orders?limit=%d", c.limit), "", c.want, user)
	}
}

// checkStream: the stream over a real connection (the body is cut after the first events, since a stream
// never ends), and 503 BUSY once the client limit is reached.
// checkStream：通过真实连接测推送（收到最初几个事件后就截断响应体，因为推送不会结束），以及达到客户端上限后的 503 BUSY。
func (k *contract) checkStream(e *env) {
	t := k.t
	waitHubReady(t, e.hub)
	_, base := serve(t, e.deps)
	res, events := openStream(t, base)
	var text strings.Builder
	for range 3 { // retry, book, trades
		ev := <-events
		fmt.Fprintf(&text, "%s: %s\n\n", ev.name, ev.data)
	}
	k.check("GET", "/v1/markets/BTC-USDT/stream", res.StatusCode, res.Header, []byte(text.String()))

	var subs []*subscriber
	for i := range testHubConfig.MaxClients - 1 { // the open stream already holds one slot 打开的推送已经占了一个名额
		_, s, err := e.hub.Subscribe(streamClient{ip: fmt.Sprintf("192.0.2.%d", i)})
		require.NoError(t, err)
		subs = append(subs, s)
	}
	k.call(e, "GET", "/v1/markets/BTC-USDT/stream", "/v1/markets/BTC-USDT/stream", "", 503)
	for _, s := range subs {
		e.hub.Unsubscribe(s)
	}
}

// checkRateLimited: buckets of one token and a frozen clock, so the second request of each limited
// route is 429 RATE_LIMITED; the spec requires a Retry-After header, which check verifies.
// checkRateLimited：桶只有一个令牌、时钟冻结，所以每个限流路由的第二个请求都是 429 RATE_LIMITED；规范要求带 Retry-After 头，check 会核对。
func (k *contract) checkRateLimited(t *testing.T) {
	e := newEnv(t, true)
	kb := key(e.user()) // registered through newEnv's roomy limiter 经 newEnv 的宽松限流器注册
	frozen := func() time.Time { return time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC) }
	one := RateLimit{Rate: 1, Burst: 1}
	e.deps.OrderLimiter, e.deps.RegisterLimiter = NewLimiter(one, frozen), NewIPLimiter(one, frozen)
	e.h = NewServer(":0", e.deps)

	order := `{"side":"buy","price":"1000.00","qty":"0.0100"}`
	body := k.call(e, "POST", "/v1/orders", "/v1/orders", order, 201, kb, idem("rl-1"))
	k.call(e, "POST", "/v1/orders", "/v1/orders", order, 429, kb, idem("rl-2"))
	k.call(e, "DELETE", "/v1/orders/{id}", "/v1/orders/"+jsonField(t, body, "id"), "", 429, kb) // same bucket 同一个桶
	k.call(e, "POST", "/v1/auth/register", "/v1/auth/register", `{"email":"rl1@test.io"}`, 201)
	k.call(e, "POST", "/v1/auth/register", "/v1/auth/register", `{"email":"rl2@test.io"}`, 429)
}

// checkEngineFailures: an engine whose queue is always full (BUSY) and one that never answers (TIMEOUT).
// checkEngineFailures：队列永远满的引擎（BUSY）和永远不回复的引擎（TIMEOUT）。
func (k *contract) checkEngineFailures(t *testing.T) {
	prevBook, prevCancel := bookWait, cancelWait
	bookWait, cancelWait = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { bookWait, cancelWait = prevBook, prevCancel })

	busy := newEnv(t, false) // zero buffers, nothing running 缓冲为 0，不运行
	kb := key(busy.user())
	k.call(busy, "POST", "/v1/orders", "/v1/orders", `{"side":"buy","price":"1000.00","qty":"0.0100"}`, 503, kb, idem("busy"))
	k.call(busy, "GET", "/v1/markets/BTC-USDT/book", "/v1/markets/BTC-USDT/book", "", 503)

	// A resting order in MySQL, so DELETE gets past the ownership check and reaches the engine.
	// MySQL 里放一张挂单，DELETE 才能通过归属检查、走到引擎那一步。
	stalled := newEnv(t, true)
	ks := key(stalled.user())
	body := k.call(stalled, "POST", "/v1/orders", "/v1/orders", `{"side":"buy","price":"1000.00","qty":"0.0100"}`, 201, ks, idem("s1"))
	id := jsonField(t, body, "id")
	stalled.h = NewServer(":0", Deps{DB: stalled.db, Ledger: stalled.l, Engine: engine.New(ids.NewID, 1, 1), Hub: stalled.hub})
	k.call(stalled, "GET", "/v1/markets/BTC-USDT/book", "/v1/markets/BTC-USDT/book", "", 504)
	stalled.h = NewServer(":0", Deps{DB: stalled.db, Ledger: stalled.l, Engine: engine.New(ids.NewID, 1, 1), Hub: stalled.hub})
	k.call(stalled, "DELETE", "/v1/orders/{id}", "/v1/orders/"+id, "", 504, ks)
	busy.h = NewServer(":0", Deps{DB: stalled.db, Ledger: stalled.l, Engine: engine.New(ids.NewID, 0, 0), Hub: stalled.hub})
	k.call(busy, "DELETE", "/v1/orders/{id}", "/v1/orders/"+id, "", 503, ks)
}

// checkInternalErrors: with the database pool closed, every endpoint that reads MySQL answers 500
// INTERNAL in the documented format (no SQL details), and GET /healthz, whose whole job is to report
// exactly this, answers 503 DB_UNAVAILABLE.
// checkInternalErrors：连接池关掉后，每个要读 MySQL 的接口都按规范格式回 500 INTERNAL（不带 SQL 细节）；
// 而 GET /healthz 的任务就是报告这种情况，它回 503 DB_UNAVAILABLE。
func (k *contract) checkInternalErrors(t *testing.T) {
	db := testdb.Open(t)
	down := &env{t: t, db: db, l: ledger.New(db)}
	down.h = NewServer(":0", Deps{DB: db, Ledger: down.l, Engine: engine.New(ids.NewID, 1, 1), AdminKey: adminKey})
	require.NoError(t, db.Close())
	user := key("ak_any") // the key lookup itself fails → 500, not 401 查密钥本身就失败 → 500，不是 401
	cases := []struct{ method, tpl, url, body string }{
		{"POST", "/v1/auth/register", "/v1/auth/register", `{"email":"down@test.io"}`},
		{"POST", "/v1/faucet", "/v1/faucet", ""},
		{"GET", "/v1/balances", "/v1/balances", ""},
		{"POST", "/v1/orders", "/v1/orders", `{"side":"buy","price":"1000.00","qty":"0.0100"}`},
		{"GET", "/v1/orders", "/v1/orders", ""},
		{"DELETE", "/v1/orders/{id}", "/v1/orders/1", ""},
		{"GET", "/v1/trades/mine", "/v1/trades/mine", ""},
		{"GET", "/v1/markets/BTC-USDT/trades", "/v1/markets/BTC-USDT/trades", ""},
		{"GET", "/v1/admin/reconciliation", "/v1/admin/reconciliation", ""},
	}
	for _, c := range cases {
		body := k.call(down, c.method, c.tpl, c.url, c.body, 500, user, idem("k"), ut.Header{Key: "X-Admin-Key", Value: adminKey})
		require.Equal(t, "INTERNAL", decodeError(t, body).Code)
	}
	body := k.call(down, "GET", "/healthz", "/healthz", "", 503)
	require.Equal(t, "DB_UNAVAILABLE", decodeError(t, body).Code)
}

// jsonField reads one top-level string field of a JSON body. jsonField 读取 JSON 响应体顶层的一个字符串字段。
func jsonField(t *testing.T, body []byte, name string) string {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(body, &m), string(body))
	v, ok := m[name].(string)
	require.True(t, ok, "no string field %q in %s", name, body)
	return v
}
