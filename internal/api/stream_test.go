package api

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/config"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/stretchr/testify/require"
)

// testClient closes each connection after its response, so an idle keep-alive connection never makes
// a test's server Shutdown wait. testClient 每个响应后都关闭连接，空闲的长连接就不会让测试里的 Shutdown 干等。
var testClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// Stream tests need a real TCP connection: ut.PerformRequest collects the whole body before returning,
// and a stream never ends. serve starts the routes on a free 127.0.0.1 port.
// 推送测试需要真实的 TCP 连接：ut.PerformRequest 要等整个响应体收完才返回，而推送永远不会结束。serve 在空闲的 127.0.0.1 端口上启动路由。
func serve(t *testing.T, deps Deps, opts ...config.Option) (*server.Hertz, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0") // port 0: the OS picks a free one 端口 0：由系统挑一个空闲端口
	require.NoError(t, err)
	h := NewServer("", deps, append([]config.Option{server.WithListener(ln)}, opts...)...)
	go func() { _ = h.Run() }()
	base := "http://" + ln.Addr().String()
	require.Eventually(t, func() bool {
		res, err := testClient.Get(base + "/v1/docs")
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == 200
	}, 5*time.Second, 10*time.Millisecond)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = h.Shutdown(ctx) // an error if the test already shut it down: fine 测试自己已经关过时会报错：没关系
	})
	return h, base
}

// sseEvent is one parsed event; a comment line comes through as name ":". sseEvent 是解析出的一个事件；注释行的 name 为 ":"。
type sseEvent struct{ name, data string }

// openStream connects and returns the response plus a channel of parsed events, closed when the body ends.
// openStream 建立连接，返回响应和解析好的事件通道，响应体结束时通道关闭。
func openStream(t *testing.T, base string) (*http.Response, <-chan sseEvent) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/v1/markets/BTC-USDT/stream", nil)
	require.NoError(t, err)
	res, err := testClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { cancel(); res.Body.Close() })

	events := make(chan sseEvent, 64)
	go func() {
		defer close(events)
		sc := bufio.NewScanner(res.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "": // a blank line ends the event 空行表示事件结束
				if ev != (sseEvent{}) {
					events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, ":"):
				ev = sseEvent{name: ":", data: strings.TrimSpace(line[1:])}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			case strings.HasPrefix(line, "retry: "):
				ev = sseEvent{name: "retry", data: strings.TrimPrefix(line, "retry: ")}
			}
		}
	}()
	return res, events
}

// nextEvent waits for the next event called name, skipping others. nextEvent 等下一个叫 name 的事件，跳过其他事件。
func nextEvent(t *testing.T, events <-chan sseEvent, name string) sseEvent {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			require.True(t, ok, "stream ended while waiting for %q", name)
			if ev.name == name {
				return ev
			}
		case <-timeout:
			t.Fatalf("no %q event within 5s", name)
		}
	}
}

// waitHubReady waits until the running hub has polled once, so the first events are deterministic.
// waitHubReady 等运行中的 hub 至少轮询一次，这样最先收到的事件是确定的。
func waitHubReady(t *testing.T, h *Hub) {
	t.Helper()
	require.Eventually(t, func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.bookFrame != nil && h.tradesFrame != nil
	}, 5*time.Second, 5*time.Millisecond)
}

// The contract with the web page: headers, then retry + book + trades, then a `book` event whose data is
// byte-for-byte GET /book?depth=10, and a `trades` event equal to GET /trades.
// 和网页的约定：响应头，然后 retry + book + trades，然后 data 和 GET /book?depth=10 逐字节相同的 book 事件，以及和 GET /trades 相同的 trades 事件。
func TestStreamSendsStateAndChanges(t *testing.T) {
	e := newEnv(t, true)
	waitHubReady(t, e.hub)
	_, base := serve(t, e.deps)

	res, events := openStream(t, base)
	require.Equal(t, 200, res.StatusCode)
	require.Equal(t, "text/event-stream", res.Header.Get("Content-Type"))
	require.Equal(t, "no-cache, no-transform", res.Header.Get("Cache-Control"))
	require.NotEmpty(t, res.Header.Get("X-Request-Id"))

	require.Equal(t, sseEvent{"retry", "1000"}, <-events)
	require.Equal(t, sseEvent{"book", `{"bids":[],"asks":[]}`}, <-events)
	require.Equal(t, sseEvent{"trades", `{"trades":[]}`}, <-events)

	seller, buyer := e.user(), e.user()
	e.place(seller, "sell", "49000.00", "0.1000", "s1")
	ev := nextEvent(t, events, "book")
	_, book := e.do("GET", "/v1/markets/BTC-USDT/book?depth=10", "")
	require.Equal(t, string(book), ev.data) // exactly the same JSON 完全相同的 JSON
	require.Equal(t, `{"bids":[],"asks":[["49000.00","0.1000"]]}`, ev.data)

	// The cross empties the book at once (engine) and adds a trade after settlement (ledger), so the
	// empty `book` usually comes first; accept either order. Both must arrive within a second.
	// 成交立刻清空订单簿（引擎），结算后才多一条成交（账本），所以空的 book 通常先到；两种顺序都接受。两者都要在一秒内到达。
	start := time.Now()
	e.place(buyer, "buy", "50000.00", "0.1000", "b1")
	got := map[string]string{}
	for got["trades"] == "" || got["book"] != `{"bids":[],"asks":[]}` {
		select {
		case ev, ok := <-events:
			require.True(t, ok, "stream ended")
			got[ev.name] = ev.data
		case <-time.After(5 * time.Second):
			t.Fatalf("missing events, got %v", got)
		}
	}
	require.Less(t, time.Since(start), time.Second) // live within a second 一秒内送达
	_, trades := e.do("GET", "/v1/markets/BTC-USDT/trades", "")
	require.Equal(t, string(trades), got["trades"])
	require.Contains(t, got["trades"], `"price":"49000.00","qty":"0.1000"`)
}

// An idle stream sends ": ping" comments. 空闲的推送会发送 ": ping" 注释。
func TestStreamHeartbeat(t *testing.T) {
	e := newEnv(t, true)
	cfg := testHubConfig
	cfg.Heartbeat = 30 * time.Millisecond
	deps := e.deps
	deps.Hub = NewHub(e.eng, e.l, cfg) // not running: no events, only pings 不运行：没有事件，只有心跳
	_, base := serve(t, deps)

	_, events := openStream(t, base)
	require.Equal(t, sseEvent{":", "ping"}, nextEvent(t, events, ":"))
}

// Too many clients, or no hub at all → 503 BUSY in the normal JSON error format (not a stream).
// 客户端太多，或者根本没有 hub → 503 BUSY，用普通 JSON 错误格式（不是推送）。
func TestStreamBusy(t *testing.T) {
	e := newEnv(t, true)
	for i := range testHubConfig.MaxClients {
		_, _, err := e.hub.Subscribe(streamClient{ip: fmt.Sprintf("192.0.2.%d", i)})
		require.NoError(t, err)
	}
	code, body := e.do("GET", "/v1/markets/BTC-USDT/stream", "")
	require.Equal(t, 503, code)
	require.Equal(t, "BUSY", decodeError(t, body).Code)

	deps := e.deps
	deps.Hub = nil
	w := ut.PerformRequest(NewServer(":0", deps).Engine, "GET", "/v1/markets/BTC-USDT/stream", nil)
	require.Equal(t, 503, w.Code)
	require.Equal(t, "BUSY", decodeError(t, w.Body.Bytes()).Code)
}

// The hub drops a client that can't keep up: its stream ends (the browser would reconnect).
// hub 断开跟不上的客户端：它的推送结束（浏览器会自动重连）。
func TestStreamEndsWhenHubDropsClient(t *testing.T) {
	e := newEnv(t, true)
	waitHubReady(t, e.hub)
	_, base := serve(t, e.deps)
	_, events := openStream(t, base)
	nextEvent(t, events, "trades") // connected and subscribed 已连接并订阅

	e.hub.mu.Lock()
	require.Len(t, e.hub.clients, 1)
	for s := range e.hub.clients {
		e.hub.drop(s) // what broadcast does to a slow client 就是 broadcast 对慢客户端做的事
	}
	e.hub.mu.Unlock()

	select {
	case _, ok := <-events:
		for ok { // drain until the body ends 读到响应体结束
			_, ok = <-events
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not end")
	}
}

// Graceful shutdown is not held up by an open stream: main stops the hub in an OnShutdown hook, the hub
// closes every stream, and Shutdown returns well before Hertz's 5 s wait. Same wiring as cmd/exchange.
// 优雅关闭不会被打开的推送拖住：main 在 OnShutdown 钩子里停 hub，hub 关掉所有推送，Shutdown 远早于 Hertz 的 5 秒等待就返回。和 cmd/exchange 的接法相同。
func TestStreamShutdownClosesStreams(t *testing.T) {
	e := newEnv(t, true)
	hub := NewHub(e.eng, e.l, testHubConfig)
	ctx, stopHub := context.WithCancel(context.Background())
	hubDone := make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	deps := e.deps
	deps.Hub = hub
	h, base := serve(t, deps)
	h.OnShutdown = append(h.OnShutdown, func(context.Context) { stopHub(); <-hubDone })

	_, events := openStream(t, base)
	nextEvent(t, events, "book")

	start := time.Now()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = h.Shutdown(shutdownCtx)
	require.Less(t, time.Since(start), 2*time.Second)
	for range events { // the body ends: the channel closes 响应体结束：通道关闭
	}
}

// slotsInUse reads the hub's slot count. slotsInUse 读取 hub 已占用的名额数。
func slotsInUse(h *Hub) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.slots
}

// A second stream from the same IP over PerIP → 503 BUSY (the remote address, not X-Forwarded-For).
// 同一 IP 超过 PerIP 的第二条推送 → 503 BUSY（看远端地址，不看 X-Forwarded-For）。
func TestStreamPerIPLimit(t *testing.T) {
	e := newEnv(t, true)
	cfg := testHubConfig
	cfg.PerIP = 1
	deps := e.deps
	deps.Hub = NewHub(e.eng, e.l, cfg)
	_, base := serve(t, deps)

	_, events := openStream(t, base)
	require.Equal(t, "retry", (<-events).name)

	req, err := http.NewRequest("GET", base+"/v1/markets/BTC-USDT/stream", nil)
	require.NoError(t, err)
	req.Header.Set("X-Forwarded-For", "203.0.113.9") // a forged header must not help 伪造的头没有用
	res, err := testClient.Do(req)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, 503, res.StatusCode)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, "BUSY", decodeError(t, body).Code)
	require.Contains(t, decodeError(t, body).Message, "your address")
}

// When the client hangs up, the handler sees ctx cancelled and gives the slot back at once, long before
// the next heartbeat (a minute here) would have noticed.
// 客户端挂断时，处理函数看到 ctx 被取消并立刻归还名额，远早于下一次心跳（这里是一分钟）才能发现。
func TestStreamDisconnectFreesSlot(t *testing.T) {
	e := newEnv(t, true)
	_, base := serve(t, e.deps)
	res, events := openStream(t, base)
	require.Equal(t, "retry", (<-events).name)
	require.Equal(t, 1, slotsInUse(e.hub))

	res.Body.Close() // the browser tab closes 浏览器标签页关闭
	require.Eventually(t, func() bool { return slotsInUse(e.hub) == 0 }, 2*time.Second, 10*time.Millisecond)
}

// Every stream ends after MaxLifetime (EventSource would reconnect), and its slot is given back.
// 每条推送在 MaxLifetime 后结束（EventSource 会重连），名额随之归还。
func TestStreamMaxLifetime(t *testing.T) {
	e := newEnv(t, true)
	cfg := testHubConfig
	cfg.MaxLifetime = 100 * time.Millisecond
	deps := e.deps
	deps.Hub = NewHub(e.eng, e.l, cfg) // not running: the stream would stay silent forever 不运行：推送本会一直安静
	_, base := serve(t, deps)
	_, events := openStream(t, base)

	ended := make(chan struct{})
	go func() {
		for range events { // until the body ends 直到响应体结束
		}
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("stream outlived MaxLifetime")
	}
	require.Eventually(t, func() bool { return slotsInUse(deps.Hub) == 0 }, 2*time.Second, 10*time.Millisecond)
}

// A client that connects but never reads: once the kernel buffers are full a write blocks, the write
// deadline (WriteTimeout) fails it, and the handler gives the slot back instead of hanging forever.
// 只连接、从不读取的客户端：内核缓冲满了以后写会阻塞，写截止时间（WriteTimeout）让它失败，处理函数归还名额，而不是永远挂着。
func TestStreamWriteTimeoutCutsOffNonReader(t *testing.T) {
	e := newEnv(t, true)
	cfg := testHubConfig
	cfg.WriteTimeout = 200 * time.Millisecond
	cfg.Buffer = 64
	deps := e.deps
	deps.Hub = NewHub(e.eng, e.l, cfg) // not running: the test feeds frames itself 不运行：测试自己塞帧
	_, base := serve(t, deps)

	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte("GET /v1/markets/BTC-USDT/stream HTTP/1.1\r\nHost: test\r\n\r\n"))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return slotsInUse(deps.Hub) == 1 }, 2*time.Second, 5*time.Millisecond)

	// 64 MB of frames into its channel; the client reads none of it. 往它的通道里塞 64 MB 的帧；客户端一个字节都不读。
	big := []byte("event: book\ndata: " + strings.Repeat("x", 1<<20) + "\n\n")
	deps.Hub.mu.Lock()
	for s := range deps.Hub.clients {
		for range cfg.Buffer {
			s.frames <- big
		}
	}
	deps.Hub.mu.Unlock()
	require.Eventually(t, func() bool { return slotsInUse(deps.Hub) == 0 }, 5*time.Second, 10*time.Millisecond)
}
