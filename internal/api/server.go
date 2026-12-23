package api

import (
	"database/sql"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/config"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ledger"
)

// Deps is everything the handlers need, built once in main and passed in (no globals), so tests can
// pass a test database, a stalled engine or a fixed clock.
// Deps 是处理函数需要的全部依赖，在 main 里建一次再传进来（不用全局变量），测试就能传测试库、卡住的引擎或固定时钟。
type Deps struct {
	DB       *sql.DB        // pool shared by all requests (auth lookups, the /healthz ping) 所有请求共用的连接池（鉴权查询、/healthz 的 ping）
	Ledger   *ledger.Ledger // every balance change 所有余额变动
	Engine   *engine.Engine // matching; reached only through TrySubmit + reply channels 撮合；只通过 TrySubmit 和回复通道访问
	AdminKey string         // X-Admin-Key for /admin/*; "" disables admin routes 为空则关闭管理接口
	Hub      *Hub           // market stream fan-out; nil → /stream answers 503 行情推送；为 nil 时 /stream 回 503
	// TrustedProxies: proxies exempt from the per-IP stream cap (TRUSTED_PROXIES; empty = nobody), see proxies.go.
	// TrustedProxies：不受每 IP 推送限制的代理（TRUSTED_PROXIES；为空 = 谁都不豁免），见 proxies.go。
	TrustedProxies TrustedProxies
	// Rate limits (TECH-SPEC §7.4). OrderLimiter: one bucket per user, shared by POST and DELETE /v1/orders.
	// RegisterLimiter: one bucket per TCP peer IP on POST /v1/auth/register (trusted proxies exempt).
	// Build RegisterLimiter with NewIPLimiter (per-network cap). nil → the default limits and no janitor;
	// main passes its own and runs their janitors.
	// 限流（技术方案 §7.4）。OrderLimiter：每个用户一个桶，POST 和 DELETE /v1/orders 共用。RegisterLimiter：注册接口每个 TCP 对端 IP
	// 一个桶（受信任代理豁免），用 NewIPLimiter 创建（有每网段上限）。为 nil → 默认限额、没有清理 goroutine；main 会传入自己的并运行清理。
	OrderLimiter    *Limiter
	RegisterLimiter *Limiter
	Now             func() time.Time
}

// NewServer builds the Hertz server with every route of TECH-SPEC §7 / docs/openapi.yaml. It does not
// start listening: call Spin (main) or pass h.Engine to ut.PerformRequest (tests). Extra opts are passed
// to Hertz after the address (tests use server.WithListener to get a free port).
//
// Middleware order (TECH-SPEC §7): Hertz's panic recovery (from server.Default) → request ID →
// access log → auth (per group) → rate limit (per route) → handler. Request ID comes before the log so
// every log line has it; the per-user rate limit comes after auth because it needs the user ID.
//
// NewServer 创建 Hertz 服务并注册技术方案 §7 / openapi.yaml 的所有路由。它不开始监听：main 里调用 Spin，测试里把 h.Engine 传给 ut.PerformRequest。
// 额外的 opts 在地址之后传给 Hertz（测试用 server.WithListener 拿一个空闲端口）。
// 中间件顺序（技术方案 §7）：Hertz 的 panic 恢复（server.Default 自带）→ request ID → 访问日志 → 鉴权（按分组）→ 限流（按路由）→ 处理函数。
// request ID 在日志之前，所以每行日志都有它；按用户的限流在鉴权之后，因为它要用户 ID。
func NewServer(addr string, deps Deps, opts ...config.Option) *server.Hertz {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.OrderLimiter == nil {
		deps.OrderLimiter = NewLimiter(DefaultOrderLimit, nil)
	}
	if deps.RegisterLimiter == nil {
		deps.RegisterLimiter = NewIPLimiter(DefaultRegisterLimit, nil)
	}
	a := &handlers{Deps: deps}

	// SenseClientDisconnection: cancel a handler's ctx when its client hangs up (like net/http does), so a
	// market stream frees its slot at once. Other handlers already stop on ctx: a cancelled order
	// transaction rolls back, and the client can retry with the same Idempotency-Key.
	// SenseClientDisconnection：客户端断开时取消处理函数的 ctx（和 net/http 一样），行情推送就能立刻归还名额。
	// 其他处理函数本来就会在 ctx 取消时停下：被取消的下单事务会回滚，客户端可以用同一个幂等键重试。
	base := []config.Option{server.WithHostPorts(addr), server.WithSenseClientDisconnection(true)}
	h := server.Default(append(base, opts...)...)
	h.Use(RequestID(), AccessLog())

	// Docs at the root, where people look first: /docs is the interactive page, /openapi.yaml the raw
	// spec it renders. 文档放在根路径，大家习惯先看这里：/docs 是交互式页面，/openapi.yaml 是它渲染的原始文件。
	h.GET("/docs", a.docsPage)
	h.GET("/openapi.yaml", a.spec)

	// Health check, also at the root: the compose healthcheck (deploy/docker-compose.yml) polls it. No API
	// key and no rate limit, so the probe is never turned away for a reason that says nothing about health.
	// 健康检查也放在根路径：compose 的健康检查（deploy/docker-compose.yml）轮询它。不要 API key、不限流，
	// 探测就不会因为和健康无关的原因被挡回去。
	h.GET("/healthz", a.healthz)

	// Public routes: register, market data, the raw spec. 公开路由：注册、行情、原始文档。
	v1 := h.Group("/v1")
	// Rate limits sit on the route, before the handler, so a limited request never reaches it: no
	// idempotency lookup, no hold, no insert (for orders only the auth lookup has run) — TECH-SPEC §7.4.
	// 限流挂在路由上、处理函数之前，被限流的请求根本到不了处理函数：不查幂等键、不冻结、不插入（下单只跑过鉴权查询），技术方案 §7.4。
	limitRegister := RateLimitIP(deps.RegisterLimiter, deps.TrustedProxies)
	limitOrders := RateLimitUser(deps.OrderLimiter) // one bucket per user for place AND cancel 下单和撤单共用每个用户的一个桶
	v1.POST("/auth/register", limitRegister, a.register)
	v1.GET("/markets/BTC-USDT/book", a.book) // one pair, so a fixed path instead of :pair 只有一个交易对，用固定路径
	v1.GET("/markets/BTC-USDT/trades", a.marketTrades)
	v1.GET("/markets/BTC-USDT/stream", a.stream) // Server-Sent Events, see stream.go 见 stream.go
	v1.GET("/docs", a.spec)                      // YAML: the e2e scripts poll it at start-up e2e 脚本启动时轮询它

	v1.GET("/admin/reconciliation", RequireAdmin(deps.AdminKey), a.recon)

	// Everything below needs X-API-Key. 下面的路由都需要 X-API-Key。
	authed := v1.Group("", RequireUser(deps.DB))
	authed.POST("/faucet", a.faucet)
	authed.GET("/balances", a.balances)
	authed.POST("/orders", limitOrders, a.placeOrder)
	authed.GET("/orders", a.listOrders)
	authed.DELETE("/orders/:id", limitOrders, a.cancelOrder)
	authed.GET("/trades/mine", a.myTrades)
	return h
}
