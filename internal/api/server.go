package api

import (
	"database/sql"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ledger"
)

// Deps is everything the handlers need, built once in main and passed in (no globals), so tests can
// pass a test database, a stalled engine or a fixed clock.
// Deps 是处理函数需要的全部依赖，在 main 里建一次再传进来（不用全局变量），测试就能传测试库、卡住的引擎或固定时钟。
type Deps struct {
	DB       *sql.DB        // pool shared by all requests (auth lookups) 所有请求共用的连接池（鉴权查询）
	Ledger   *ledger.Ledger // every balance change 所有余额变动
	Engine   *engine.Engine // matching; reached only through TrySubmit + reply channels 撮合；只通过 TrySubmit 和回复通道访问
	AdminKey string         // X-Admin-Key for /admin/*; "" disables admin routes 为空则关闭管理接口
	Now      func() time.Time
}

// NewServer builds the Hertz server with every route of TECH-SPEC §7 / docs/openapi.yaml. It does not
// start listening: call Spin (main) or pass h.Engine to ut.PerformRequest (tests).
//
// Middleware order (TECH-SPEC §7): Hertz's panic recovery (from server.Default) → request ID →
// access log → auth (per group) → handler. Request ID comes before the log so every log line has it.
//
// NewServer 创建 Hertz 服务并注册技术方案 §7 / openapi.yaml 的所有路由。它不开始监听：main 里调用 Spin，测试里把 h.Engine 传给 ut.PerformRequest。
// 中间件顺序（技术方案 §7）：Hertz 的 panic 恢复（server.Default 自带）→ request ID → 访问日志 → 鉴权（按分组）→ 处理函数。
// request ID 在日志之前，所以每行日志都有它。
func NewServer(addr string, deps Deps) *server.Hertz {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	a := &handlers{Deps: deps}

	h := server.Default(server.WithHostPorts(addr))
	h.Use(RequestID(), AccessLog())

	// Public routes: register, book, docs. 公开路由：注册、订单簿、文档。
	v1 := h.Group("/v1")
	v1.POST("/auth/register", a.register)
	v1.GET("/markets/BTC-USDT/book", a.book) // one pair, so a fixed path instead of :pair 只有一个交易对，用固定路径
	v1.GET("/docs", a.docs)
	h.GET("/docs", a.docs) // also at the root, where people look first 根路径也放一份，大家习惯先看这里

	v1.GET("/admin/reconciliation", RequireAdmin(deps.AdminKey), a.recon)

	// Everything below needs X-API-Key. 下面的路由都需要 X-API-Key。
	authed := v1.Group("", RequireUser(deps.DB))
	authed.POST("/faucet", a.faucet)
	authed.GET("/balances", a.balances)
	authed.POST("/orders", a.placeOrder)
	authed.GET("/orders", a.listOrders)
	authed.DELETE("/orders/:id", a.cancelOrder)
	authed.GET("/trades/mine", a.myTrades)
	return h
}
