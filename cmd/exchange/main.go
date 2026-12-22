// Command exchange runs the whole exchange in one process (TECH-SPEC §1): MySQL ledger, the matching
// engine goroutine, the settler goroutine and the Hertz HTTP API.
//
// Startup: env → open + ping MySQL → ledger → engine → load open orders into the book (recovery,
// §5.4) → start engine → start settler → start the market-stream hub → serve HTTP. Shutdown on
// SIGINT/SIGTERM (§8): stop HTTP (the hub is stopped first, which closes open streams; then wait for
// in-flight requests) → stop the engine → let the settler drain the events already emitted (≤10s)
// → close the DB.
//
// Env: DB_DSN (default the docker-compose `arena` DB on :3307), HTTP_ADDR (default 127.0.0.1:8080:
// loopback only, so a dev run is not reachable from the network; set :8080 to listen on every interface,
// as the API container does), ADMIN_KEY (default "change-me" with a warning — dev only), TRUSTED_PROXIES
// (default empty: comma-separated IPs/CIDRs of proxies exempt from the per-IP stream cap, TECH-SPEC §7.2),
// ORDER_RATE_PER_SEC / ORDER_BURST (default 20 / 40, per user on POST and DELETE /v1/orders) and
// REGISTER_RATE_PER_MIN / REGISTER_BURST (default 5 / 5, per client IP on register), TECH-SPEC §7.4;
// 0 or unset means the default.
//
// exchange 命令在一个进程里跑起整个交易所（技术方案 §1）：MySQL 账本、撮合引擎 goroutine、结算 goroutine 和 Hertz 接口。
// 启动：读环境变量 → 打开并 ping MySQL → 账本 → 引擎 → 把未完成订单装回订单簿（恢复，§5.4）→ 启动引擎 → 启动结算 → 启动行情推送 hub → 开放 HTTP。
// 收到 SIGINT/SIGTERM 时关闭（§8）：停 HTTP（先停 hub，关掉打开的推送；再等进行中的请求）→ 停引擎 → 让结算把已发出的事件处理完（最多 10 秒）→ 关数据库。
// 环境变量：DB_DSN（默认 docker-compose 的 arena 库，端口 3307）、HTTP_ADDR（默认 127.0.0.1:8080：只听本机回环地址，
// 开发时局域网连不上；要听所有网卡就设成 :8080，API 容器就是这么设的）、ADMIN_KEY（默认 change-me 并警告，仅限开发）、
// TRUSTED_PROXIES（默认为空：逗号分隔的代理 IP/CIDR，这些代理不受每 IP 推送限制，技术方案 §7.2）、
// ORDER_RATE_PER_SEC / ORDER_BURST（默认 20 / 40，按用户限制 POST 和 DELETE /v1/orders）和
// REGISTER_RATE_PER_MIN / REGISTER_BURST（默认 5 / 5，按客户端 IP 限制注册），技术方案 §7.4；0 或不设表示用默认值。
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/yfbyek/arena-exchange/internal/api"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ids"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/internal/settler"
)

// Defaults match .env.example. 默认值和 .env.example 一致。
const (
	defaultDSN      = "root:root@tcp(127.0.0.1:3307)/arena?parseTime=true&loc=UTC"
	defaultAddr     = "127.0.0.1:8080" // loopback only 只绑本机回环地址
	defaultAdminKey = "change-me"
	channelBuffer   = 4096             // engine command and event buffers (TECH-SPEC §8) 引擎命令和事件通道的缓冲
	settlerDrain    = 10 * time.Second // max wait for the settler at shutdown 关闭时最多等结算多久
)

func main() {
	os.Exit(run())
}

// run does the work and returns the exit code, so deferred cleanup runs before os.Exit.
// run 做实际工作并返回退出码，这样 defer 的清理会在 os.Exit 之前执行。
func run() int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	addr := envOr("HTTP_ADDR", defaultAddr)
	adminKey := os.Getenv("ADMIN_KEY")
	if adminKey == "" {
		adminKey = defaultAdminKey
		slog.Warn("ADMIN_KEY not set; using the dev default — set it outside local dev")
	}

	// TRUSTED_PROXIES (TECH-SPEC §7.2): proxies that carry many users, so the stream's per-IP cap skips
	// them (the global cap still applies). X-Forwarded-For is never read. Empty = exempt nobody, even on
	// loopback. A typo stops startup rather than exempting the wrong hosts.
	// TRUSTED_PROXIES（技术方案 §7.2）：带着很多用户的代理，推送的每 IP 限制跳过它们（总数限制照样生效）。从不读 X-Forwarded-For。
	// 为空 = 谁都不豁免，回环地址也不。写错就启动失败，而不是豁免错的主机。
	trusted, err := api.ParseTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	if err != nil {
		slog.Error("bad TRUSTED_PROXIES", "err", err)
		return 1
	}

	// Rate limits (TECH-SPEC §7.4). A bad value stops startup, like TRUSTED_PROXIES.
	// 限流（技术方案 §7.4）。值写错就启动失败，和 TRUSTED_PROXIES 一样。
	orderLimit, err := rateFromEnv("ORDER_RATE_PER_SEC", "ORDER_BURST", api.DefaultOrderLimit, time.Second)
	if err != nil {
		slog.Error("bad order rate limit", "err", err)
		return 1
	}
	registerLimit, err := rateFromEnv("REGISTER_RATE_PER_MIN", "REGISTER_BURST", api.DefaultRegisterLimit, time.Minute)
	if err != nil {
		slog.Error("bad register rate limit", "err", err)
		return 1
	}
	slog.Info("rate limits", "orders_per_sec", orderLimit.Rate, "orders_burst", orderLimit.Burst,
		"registers_per_min", registerLimit.Rate*60, "registers_burst", registerLimit.Burst)

	db, err := openDB(envOr("DB_DSN", defaultDSN))
	if err != nil {
		slog.Error("open database", "err", err) // the DSN is never logged: it has the password 不记录 DSN，里面有密码
		return 1
	}
	defer db.Close() // runs last, after the settler has stopped 最后执行，此时结算已经停了

	l := ledger.New(db)

	// ID floor: NewID only remembers IDs issued in this process. After a restart (or if the clock moved
	// back) it could reissue an ID already stored, so start above the largest order/trade ID in MySQL.
	// ID 下限：NewID 只记得本进程发过的 ID。重启后（或时钟回拨）可能发出库里已有的 ID，所以从库里最大的订单/成交 ID 之上开始。
	maxID, err := l.MaxID(context.Background())
	if err != nil {
		slog.Error("read max id", "err", err)
		return 1
	}
	ids.EnsureAbove(maxID)

	eng := engine.New(ids.NewID, channelBuffer, channelBuffer)

	// Recovery (TECH-SPEC §5.4): MySQL is the source of truth. Every accepted, still-open order goes back
	// on the book, in ID (= time) order, BEFORE HTTP opens, so no new order can jump the queue.
	// 恢复（技术方案 §5.4）：MySQL 是唯一可信来源。在开放 HTTP **之前**，把所有已接受且未完成的订单按订单号（即时间）顺序放回订单簿，新订单不会插队。
	open, err := l.OpenOrders(context.Background())
	if err != nil {
		slog.Error("load open orders", "err", err)
		return 1
	}
	book := make([]engine.Order, 0, len(open))
	for _, o := range open {
		book = append(book, api.ToEngineOrder(o)) // Remaining = qty − filled_qty
	}
	eng.Load(book)
	slog.Info("recovered open orders", "count", len(book))

	// Two separate contexts: the engine is stopped first; the settler keeps its own context so it can
	// finish the events the engine already emitted.
	// 两个独立的 context：先停引擎；结算用自己的 context，这样能把引擎已经发出的事件处理完。
	engineCtx, stopEngine := context.WithCancel(context.Background())
	defer stopEngine()
	settlerCtx, stopSettler := context.WithCancel(context.Background())
	defer stopSettler()

	engineDone := make(chan struct{})
	go func() { defer close(engineDone); eng.Run(engineCtx) }()
	settlerDone := make(chan struct{})
	go func() { defer close(settlerDone); settler.Run(settlerCtx, eng.Events(), l, settler.DefaultBackoff) }()

	// Market stream hub (TECH-SPEC §7.2): one goroutine polls the engine and MySQL and fans out changes
	// to every SSE client. Started before HTTP so the first state is usually ready for the first client.
	// 行情推送 hub（技术方案 §7.2）：一个 goroutine 轮询引擎和 MySQL，把变化分发给所有 SSE 客户端。在 HTTP 之前启动，第一个客户端来时通常已有状态。
	hub := api.NewHub(eng, l, api.DefaultHubConfig)
	hubCtx, stopHub := context.WithCancel(context.Background())
	defer stopHub()
	hubDone := make(chan struct{})
	go func() { defer close(hubDone); hub.Run(hubCtx) }()

	// The limiters' janitors delete idle buckets once a minute, so memory stays bounded; stopped after HTTP.
	// 限流器的清理 goroutine 每分钟删一次闲置的桶，内存不会一直涨；HTTP 停了之后再停它们。
	orderLimiter := api.NewLimiter(orderLimit, nil)
	registerLimiter := api.NewIPLimiter(registerLimit, nil)
	limitCtx, stopLimiters := context.WithCancel(context.Background())
	defer stopLimiters()
	var limitersDone sync.WaitGroup
	limitersDone.Go(func() { orderLimiter.Run(limitCtx) })
	limitersDone.Go(func() { registerLimiter.Run(limitCtx) })

	h := api.NewServer(addr, api.Deps{DB: db, Ledger: l, Engine: eng, AdminKey: adminKey, Hub: hub,
		TrustedProxies: trusted, OrderLimiter: orderLimiter, RegisterLimiter: registerLimiter, Now: time.Now})
	// A stream never ends by itself, and Hertz's graceful shutdown waits (up to 5 s) for running
	// handlers. So shutdown stops the hub at once; the hub closes every stream and their handlers return.
	// 推送自己永远不会结束，而 Hertz 优雅关闭会等进行中的处理函数（最多 5 秒）。所以关闭时立刻停 hub；hub 关掉所有推送，它们的处理函数随之返回。
	h.OnShutdown = append(h.OnShutdown, func(context.Context) { stopHub(); <-hubDone })
	// Our own signal waiter instead of Hertz's default, so a failed listen (port in use) becomes exit
	// code 1 instead of a silent return.
	// 用自己的信号等待函数代替 Hertz 默认的，这样监听失败（端口被占）会以退出码 1 结束，而不是悄悄返回。
	var listenErr error
	h.SetCustomSignalWaiter(func(errCh chan error) error {
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
		select {
		case s := <-sigs:
			slog.Info("shutting down", "signal", s.String())
			return nil // nil → Hertz shuts down gracefully, waiting for in-flight requests nil → Hertz 优雅关闭，等进行中的请求
		case err := <-errCh:
			listenErr = err
			return err
		}
	})
	h.Spin() // blocks until a signal (or a listen error); HTTP is stopped when it returns 阻塞到收到信号；返回时 HTTP 已停
	stopLimiters()
	limitersDone.Wait()

	// Stop the engine. Commands still queued are dropped; that's safe because each accepted order is in
	// MySQL and recovery puts it back next start (TECH-SPEC §9). Run then closes Events.
	// 停引擎。还在排队的命令会被丢掉；这是安全的，因为被接受的订单都在 MySQL 里，下次启动会恢复（技术方案 §9）。之后 Run 关闭 Events。
	stopEngine()
	<-engineDone

	// The settler finishes the events already in the channel, then returns when it is closed.
	// 结算把通道里已有的事件处理完，通道关闭后返回。
	select {
	case <-settlerDone:
	case <-time.After(settlerDrain):
		slog.Error("settler did not drain in time; unsettled trades will rematch after restart (TECH-SPEC §9)")
		stopSettler()
		<-settlerDone
	}
	slog.Info("stopped")
	if listenErr != nil {
		slog.Error("http server", "err", listenErr)
		return 1
	}
	return 0
}

// envOr returns the environment variable, or def when it is unset or empty. envOr 读环境变量，没设置或为空时返回 def。
func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// rateFromEnv reads one limit: rateKey is requests per `per` (a second or a minute), burstKey the bucket
// size. Unset or "0" keeps that field's default; anything else must be a positive whole number.
// rateFromEnv 读取一组限额：rateKey 是每 `per`（一秒或一分钟）多少个请求，burstKey 是桶的大小。
// 不设或 "0" 保留该项的默认值；其他值必须是正整数。
func rateFromEnv(rateKey, burstKey string, def api.RateLimit, per time.Duration) (api.RateLimit, error) {
	out := def
	rate, err := envCount(rateKey)
	if err != nil {
		return out, err
	}
	if rate > 0 {
		out.Rate = float64(rate) / per.Seconds() // tokens per second 每秒的令牌数
	}
	burst, err := envCount(burstKey)
	if err != nil {
		return out, err
	}
	if burst > 0 {
		out.Burst = burst
	}
	return out, nil
}

// envCount reads a non-negative whole number; unset or empty is 0. envCount 读一个非负整数；不设或为空就是 0。
func envCount(key string) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s=%q: want a whole number ≥ 0", key, v)
	}
	return n, nil
}

// openDB opens the pool and pings it so a wrong DSN or a stopped MySQL fails at startup, not on the
// first request. parseTime and UTC are forced: the ledger scans DATETIME columns into time.Time and
// stores UTC, so a DSN that forgot them must not quietly break that.
// openDB 打开连接池并 ping 一次，DSN 写错或 MySQL 没起会在启动时就失败，而不是等到第一个请求。
// 强制 parseTime 和 UTC：账本把 DATETIME 读成 time.Time 并按 UTC 存，DSN 忘了写也不能悄悄出错。
func openDB(dsn string) (*sql.DB, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DB_DSN: %w", err)
	}
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	// The driver puts each "?" argument into the SQL text itself, escaped, instead of a server-side
	// prepared statement. Prepared costs two round trips per statement (PREPARE, then EXECUTE); this
	// costs one, which roughly doubles how many statements per second one connection can run — the
	// settler's real limit (TECH-SPEC §6.4, docs/bench-k6.txt). Safe with our utf8mb4 connection; the
	// driver refuses it for the few multibyte charsets where escaping could be fooled.
	// 驱动把每个 "?" 参数转义后直接拼进 SQL 文本，而不是用服务端预处理语句。预处理每条语句要两次往返
	// （PREPARE 再 EXECUTE），这样只要一次，一个连接每秒能跑的语句数大约翻倍——这正是结算的真正瓶颈
	// （技术方案 §6.4、docs/bench-k6.txt）。我们的连接是 utf8mb4，安全；少数转义可能被绕过的多字节字符集，驱动会直接拒绝。
	cfg.InterpolateParams = true
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector) // no connection yet 此时还没连接
	db.SetMaxOpenConns(50)      // like mysql2 connectionLimit
	db.SetMaxIdleConns(50)
	db.SetConnMaxLifetime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil { // first real connection 第一次真正连接
		db.Close()
		return nil, fmt.Errorf("ping mysql: %w", err)
	}
	return db, nil
}
