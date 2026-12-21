// Package api is the Hertz HTTP layer: routes, validation, the §7 error format and middleware
// (request ID → access log → auth → handler, TECH-SPEC §7). It changes money only through the ledger.
//
// Package api 是 Hertz HTTP 层：路由、校验、§7 错误格式和中间件（request ID → 访问日志 → 鉴权 → 处理函数，技术方案 §7）。
// 它只通过账本改钱。
package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"log/slog"
	"net/http"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/yfbyek/arena-exchange/internal/auth"
)

// RequestID gives every request a fresh random ID (26 chars from crypto/rand), stores it for the
// handlers and the error body, and returns it in the X-Request-Id header so a user can quote it.
// We never reuse an ID the client sends: a client could otherwise fake log lines.
// RequestID 给每个请求一个新的随机 ID（crypto/rand 的 26 个字符），存起来给处理函数和错误体用，
// 并通过 X-Request-Id 响应头返回，用户报错时可以引用。不使用客户端传来的 ID，否则客户端能伪造日志。
func RequestID() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		id := rand.Text()
		c.Set(ctxRequestID, id)
		c.Header("X-Request-Id", id)
		c.Next(ctx)
	}
}

// AccessLog writes one log line per request AFTER the handler ran (code after c.Next runs last, like
// Koa's `await next()`), so it sees the final status and the latency. It logs method, path, status,
// ms, request_id and the request headers with secrets replaced by [REDACTED]. It never logs bodies:
// /auth/register returns a plaintext API key, and order bodies are nobody's business in a log.
// AccessLog 在处理函数执行**之后**写一行日志（c.Next 后面的代码最后执行，像 Koa 的 await next()），所以能拿到最终状态码和耗时。
// 记录方法、路径、状态码、毫秒数、request_id 和请求头（敏感头换成 [REDACTED]）。从不记录请求体或响应体：
// 注册接口会返回明文 API key，下单内容也不该进日志。
func AccessLog() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		start := time.Now()
		c.Next(ctx) // the handler runs here 处理函数在这里执行
		attrs := []any{
			"method", string(c.Method()), "path", string(c.Path()),
			"status", c.Response.StatusCode(), "ms", time.Since(start).Milliseconds(),
			"request_id", c.GetString(ctxRequestID),
		}
		c.Request.Header.VisitAll(func(k, v []byte) {
			attrs = append(attrs, "h."+string(k), redact(string(k), string(v)))
		})
		slog.Info("http", attrs...)
	}
}

// redact hides header values that are credentials. CanonicalHeaderKey makes the check case-insensitive
// ("x-api-key" → "X-Api-Key"), because clients may send any case.
// redact 隐藏属于凭据的请求头的值。CanonicalHeaderKey 让判断不区分大小写（客户端可能用任意大小写）。
func redact(key, value string) string {
	switch http.CanonicalHeaderKey(key) {
	case "X-Api-Key", "X-Admin-Key", "Authorization", "Cookie":
		return "[REDACTED]"
	}
	return value
}

// RequireUser checks X-API-Key and stores the user's ID as "user_id" for the handler
// (read it with c.GetInt64). Missing or unknown key → 401 UNAUTHORIZED, and the chain stops.
// RequireUser 校验 X-API-Key，把用户 ID 以 "user_id" 存起来给处理函数用（用 c.GetInt64 读）。缺失或无效 → 401，处理链停止。
func RequireUser(db *sql.DB) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		key := string(c.GetHeader("X-API-Key")) // headers come back as []byte 请求头读出来是 []byte
		if key == "" {
			writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "missing X-API-Key")
			return // writeError aborted the chain; return so nothing below runs 已中止链条；return 保证下面不再执行
		}
		userID, err := auth.Lookup(ctx, db, key)
		if err != nil {
			writeErr(c, err) // ErrInvalidKey → 401; a DB error → 500 无效密钥 → 401；数据库错误 → 500
			return
		}
		c.Set(ctxUserID, userID)
		c.Next(ctx)
	}
}

// RequireAdmin checks X-Admin-Key against the configured key with a constant-time compare (so response
// time doesn't leak how many leading characters were right). An empty configured key rejects everyone,
// so forgetting ADMIN_KEY can't open the admin routes.
// RequireAdmin 用恒定时间比较校验 X-Admin-Key（响应时间不会泄露前几位猜对了多少）。配置的密钥为空时一律拒绝，
// 忘了配 ADMIN_KEY 也不会把管理接口敞开。
func RequireAdmin(key string) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		got := c.GetHeader("X-Admin-Key")
		if key == "" || subtle.ConstantTimeCompare(got, []byte(key)) != 1 {
			writeError(c, http.StatusUnauthorized, "UNAUTHORIZED", "invalid X-Admin-Key")
			return
		}
		c.Next(ctx)
	}
}
