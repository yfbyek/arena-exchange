package api

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol/http1/resp"
)

// Market stream, part 2: the HTTP handler (TECH-SPEC §7.2). Server-Sent Events are plain text over one
// long HTTP response, so we write the frames ourselves (~40 lines) instead of adding hertz-contrib/sse:
// one dependency fewer, and every byte on the wire is visible in this file.
// 行情推送第二部分：HTTP 处理函数（技术方案 §7.2）。SSE 就是一个长 HTTP 响应里的纯文本，所以我们自己写帧（约 40 行），
// 不引入 hertz-contrib/sse：少一个依赖，线上的每个字节都在这个文件里看得到。

// SSE lines we send verbatim. "retry" tells EventSource to reconnect after 1 s instead of its default
// ~3 s; a line starting with ":" is a comment that EventSource ignores.
// 原样发送的 SSE 行。retry 让 EventSource 断线后 1 秒重连（默认约 3 秒）；以 ":" 开头的行是注释，EventSource 会忽略。
var (
	sseRetry = []byte("retry: 1000\n\n")
	ssePing  = []byte(": ping\n\n")
)

// stream: GET /v1/markets/BTC-USDT/stream, public. Sends the current state (`book`, then `trades`), then
// every change, and a heartbeat comment every 15 s. It ends when the client disconnects (ctx is cancelled:
// NewServer turns on Hertz's SenseClientDisconnection), when the hub drops it (too slow), when one write
// blocks longer than WriteTimeout, after MaxLifetime, or on shutdown. 503 BUSY when the server already has
// MaxClients streams or this IP has PerIP. The slot is given back only when this function returns.
// stream：公开接口。先发当前状态（book，然后 trades），之后每次变化都发，每 15 秒一行心跳注释。
// 以下情况结束：客户端断开（ctx 被取消：NewServer 打开了 Hertz 的 SenseClientDisconnection）、hub 断开它（太慢）、
// 一次写阻塞超过 WriteTimeout、超过 MaxLifetime、服务关闭。服务器已有 MaxClients 条推送或这个 IP 已有 PerIP 条时回 503 BUSY。
// 名额要等这个函数返回才归还。
func (a *handlers) stream(ctx context.Context, c *app.RequestContext) {
	if a.Hub == nil {
		writeError(c, http.StatusServiceUnavailable, "BUSY", "market stream is not running")
		return
	}
	initial, sub, err := a.Hub.Subscribe(remoteIP(c))
	if err != nil {
		writeError(c, http.StatusServiceUnavailable, "BUSY", err.Error())
		return
	}
	defer a.Hub.Unsubscribe(sub) // the slot is held until here 名额一直占到这里
	cfg := a.Hub.cfg

	c.SetStatusCode(http.StatusOK)
	c.Response.Header.Set("Content-Type", "text/event-stream")
	// no-transform: compression middlewares (e.g. the Next.js proxy's) must not buffer the stream to gzip
	// it. X-Accel-Buffering: the same request to nginx-style proxies.
	// no-transform：压缩中间件（比如 Next.js 代理的）不能为了 gzip 把推送攒起来。X-Accel-Buffering：对 nginx 类代理的同样要求。
	c.Response.Header.Set("Cache-Control", "no-cache, no-transform")
	c.Response.Header.Set("X-Accel-Buffering", "no")
	// Close the connection when the stream ends instead of keeping it alive for another request: no idle
	// connection left behind, and the write deadline below can't leak into a later response.
	// 推送结束时关闭连接，而不是留着给下一个请求复用：不留下空闲连接，下面设的写截止时间也不会影响之后的响应。
	c.Response.Header.SetConnectionClose(true)

	// HijackWriter: from now on the body goes straight to the connection as HTTP/1.1 chunks, instead of
	// being collected in memory and sent when the handler returns (Hertz's default).
	// HijackWriter：从这里开始，响应体按 HTTP/1.1 分块直接写到连接上，而不是像 Hertz 默认那样攒在内存里、处理函数返回时才发。
	w := resp.NewChunkedBodyWriter(&c.Response, c.GetWriter())
	c.Response.HijackWriter(w)

	// send writes and flushes one frame; false means the client is gone or not reading. Each write gets a
	// deadline, so a client that never reads (its TCP buffer full) cannot pin this goroutine forever.
	// send 写一帧并立刻发出；返回 false 说明客户端已经断开或不读。每次写都有截止时间，从不读取的客户端（TCP 缓冲已满）
	// 就不能永远占住这个 goroutine。
	conn := c.GetConn()
	send := func(frame []byte) bool {
		if err := conn.SetWriteTimeout(cfg.WriteTimeout); err != nil {
			return false
		}
		if _, err := w.Write(frame); err != nil {
			return false
		}
		return w.Flush() == nil
	}

	if !send(sseRetry) {
		return
	}
	for _, f := range initial {
		if !send(f) {
			return
		}
	}

	// The heartbeat keeps proxies from closing a quiet connection. The lifetime cap makes every stream end
	// eventually; EventSource reconnects by itself (after the 1 s retry) and gets the full state again.
	// 心跳让代理不会关掉安静的连接。寿命上限让每条推送最终都会结束；EventSource 会自己重连（1 秒后），重新拿到完整状态。
	heartbeat := time.NewTicker(cfg.Heartbeat)
	defer heartbeat.Stop()
	lifetime := time.NewTimer(cfg.MaxLifetime)
	defer lifetime.Stop()
	for {
		select {
		case f, ok := <-sub.frames:
			if !ok {
				return // dropped by the hub (too slow) or shutting down 被 hub 断开（太慢）或正在关闭
			}
			if !send(f) {
				return
			}
		case <-heartbeat.C:
			if !send(ssePing) {
				return
			}
		case <-ctx.Done():
			return // the client disconnected: free the slot now 客户端断开了：立刻归还名额
		case <-lifetime.C:
			return
		}
	}
}

// remoteIP is the IP of the TCP peer. We deliberately ignore X-Forwarded-For / X-Real-IP (which Hertz's
// c.ClientIP() would read): any client can set those headers to dodge the per-IP limit. Behind a proxy
// (the Next.js rewrite) every viewer therefore shares the proxy's IP — see TECH-SPEC §7.2.
// remoteIP 是 TCP 对端的 IP。故意不看 X-Forwarded-For / X-Real-IP（Hertz 的 c.ClientIP() 会读它们）：任何客户端都能伪造这些头来绕过每 IP 限制。
// 所以在代理后面（Next.js 的 rewrite）所有观看者共用代理的 IP —— 见技术方案 §7.2。
func remoteIP(c *app.RequestContext) string {
	addr := c.RemoteAddr().String()
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr // not host:port (e.g. a unix socket): use it whole 不是 host:port（比如 unix socket）：整个用
	}
	return host
}
