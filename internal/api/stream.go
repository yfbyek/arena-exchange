package api

import (
	"context"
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
// every change, and a heartbeat comment every 15 s. Ends when the client goes away, when the hub drops
// it (too slow) or on shutdown; 503 BUSY when there are already MaxClients streams.
// stream：公开接口。先发当前状态（book，然后 trades），之后每次变化都发，每 15 秒一行心跳注释。
// 客户端离开、hub 断开它（太慢）或关闭时结束；已有 MaxClients 条推送时回 503 BUSY。
func (a *handlers) stream(ctx context.Context, c *app.RequestContext) {
	if a.Hub == nil {
		writeError(c, http.StatusServiceUnavailable, "BUSY", "market stream is not running")
		return
	}
	initial, sub, err := a.Hub.Subscribe()
	if err != nil {
		writeError(c, http.StatusServiceUnavailable, "BUSY", err.Error())
		return
	}
	defer a.Hub.Unsubscribe(sub)

	c.SetStatusCode(http.StatusOK)
	c.Response.Header.Set("Content-Type", "text/event-stream")
	// no-transform: compression middlewares (e.g. the Next.js proxy's) must not buffer the stream to gzip
	// it. X-Accel-Buffering: the same request to nginx-style proxies.
	// no-transform：压缩中间件（比如 Next.js 代理的）不能为了 gzip 把推送攒起来。X-Accel-Buffering：对 nginx 类代理的同样要求。
	c.Response.Header.Set("Cache-Control", "no-cache, no-transform")
	c.Response.Header.Set("X-Accel-Buffering", "no")

	// HijackWriter: from now on the body goes straight to the connection as HTTP/1.1 chunks, instead of
	// being collected in memory and sent when the handler returns (Hertz's default).
	// HijackWriter：从这里开始，响应体按 HTTP/1.1 分块直接写到连接上，而不是像 Hertz 默认那样攒在内存里、处理函数返回时才发。
	w := resp.NewChunkedBodyWriter(&c.Response, c.GetWriter())
	c.Response.HijackWriter(w)

	// send writes and flushes one frame; false means the client is gone. send 写一帧并立刻发出；返回 false 说明客户端已经断开。
	send := func(frame []byte) bool {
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

	// The heartbeat keeps proxies from closing a quiet connection, and it is how we notice a client that
	// went away: the write fails. 心跳让代理不会关掉安静的连接，也是我们发现客户端已经离开的方式：写会失败。
	heartbeat := time.NewTicker(a.Hub.cfg.Heartbeat)
	defer heartbeat.Stop()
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
		}
	}
}
