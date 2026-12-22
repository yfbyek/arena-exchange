package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// These tests drive a hub by calling poll directly (Interval is an hour, so Run's ticker never fires),
// which makes every step deterministic. The exchange underneath is real (newEnv: engine + settler + MySQL).
// 这些测试直接调用 poll 来驱动 hub（Interval 设成一小时，Run 的定时器不会触发），每一步都是确定的。底下的交易所是真的。

const (
	emptyBookFrame   = "event: book\ndata: {\"bids\":[],\"asks\":[]}\n\n"
	emptyTradesFrame = "event: trades\ndata: {\"trades\":[]}\n\n"
)

// manualHub builds a hub on e's engine and ledger that only moves when the test calls poll.
// manualHub 在 e 的引擎和账本上建一个 hub，只有测试调用 poll 时它才动。
func manualHub(e *env, buffer, maxClients int) *Hub {
	return NewHub(e.eng, e.l, HubConfig{Interval: time.Hour, Buffer: buffer, MaxClients: maxClients})
}

// requireNoFrame fails if a frame is waiting for s. requireNoFrame：s 有待收的帧就失败。
func requireNoFrame(t *testing.T, s *subscriber) {
	t.Helper()
	select {
	case f := <-s.frames:
		t.Fatalf("unexpected frame %q", f)
	default:
	}
}

// pollUntilFrame polls until s has a frame (the engine and settler work asynchronously) and returns it.
// pollUntilFrame 反复 poll 直到 s 收到帧（引擎和结算是异步的），返回这一帧。
func pollUntilFrame(t *testing.T, h *Hub, s *subscriber) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		require.NoError(t, h.poll(context.Background()))
		select {
		case f := <-s.frames:
			return string(f)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatal("no frame within 5s")
	return ""
}

// First poll → book + trades; nothing changed → nothing sent; a change → one `book` event;
// a new subscriber gets the current state first.
// 第一次 poll → book + trades；没变化 → 什么都不发；有变化 → 一个 book 事件；新订阅者先拿到当前状态。
func TestHubSendsStateThenOnlyChanges(t *testing.T) {
	e := newEnv(t, true)
	h := manualHub(e, 8, 10)
	ctx := context.Background()

	initial, s, err := h.Subscribe()
	require.NoError(t, err)
	require.Empty(t, initial) // nothing polled yet 还没轮询过

	require.NoError(t, h.poll(ctx))
	require.Equal(t, emptyBookFrame, string(<-s.frames))
	require.Equal(t, emptyTradesFrame, string(<-s.frames))

	require.NoError(t, h.poll(ctx))
	requireNoFrame(t, s) // same book, no trades: silence 订单簿没变、没有成交：不发

	k := e.user()
	e.place(k, "buy", "40000.00", "0.1000", "b1")
	require.Equal(t, "event: book\ndata: {\"bids\":[[\"40000.00\",\"0.1000\"]],\"asks\":[]}\n\n", pollUntilFrame(t, h, s))
	require.NoError(t, h.poll(ctx))
	requireNoFrame(t, s)

	initial, _, err = h.Subscribe()
	require.NoError(t, err)
	require.Len(t, initial, 2)
	require.Equal(t, "event: book\ndata: {\"bids\":[[\"40000.00\",\"0.1000\"]],\"asks\":[]}\n\n", string(initial[0]))
	require.Equal(t, emptyTradesFrame, string(initial[1]))
}

// New trades arrive once, newest first, and later polls don't repeat them; new subscribers get them in
// their initial `trades` frame. 新成交只发一次、最新在前，之后的 poll 不会重复；新订阅者在初始 trades 帧里拿到它们。
func TestHubTrades(t *testing.T) {
	e := newEnv(t, true)
	h := manualHub(e, 16, 10)
	ctx := context.Background()
	require.NoError(t, h.poll(ctx))
	_, s, err := h.Subscribe()
	require.NoError(t, err)

	seller, buyer := e.user(), e.user()
	e.place(seller, "sell", "49000.00", "0.0500", "s1")
	e.place(seller, "sell", "49500.00", "0.1000", "s2")
	e.place(buyer, "buy", "50000.00", "0.1500", "b1")

	// Collect `trades` events (book events come too) until both fills arrived. Each event is newest
	// first and a later event holds newer trades, so put each new event's trades in front.
	// 收集 trades 事件（也会有 book 事件）直到两笔都到。每个事件内部最新在前，后来的事件成交更新，所以把新事件的成交放到前面。
	var seen []marketTradeJSON
	for len(seen) < 2 {
		f := pollUntilFrame(t, h, s)
		if data, ok := strings.CutPrefix(f, "event: trades\ndata: "); ok {
			var got marketTradesResp
			require.NoError(t, json.Unmarshal([]byte(data), &got))
			seen = append(got.Trades, seen...)
		}
	}
	require.Len(t, seen, 2) // each trade exactly once 每笔成交恰好一次
	require.Equal(t, "49500.00", seen[0].Price)
	require.Equal(t, "49000.00", seen[1].Price)

	// The frame equals GET /trades for the same trades. 帧和 GET /trades 对同样成交的结果一致。
	code, body := e.do("GET", "/v1/markets/BTC-USDT/trades", "")
	require.Equal(t, 200, code)
	initial, _, err := h.Subscribe()
	require.NoError(t, err)
	require.Equal(t, "event: trades\ndata: "+string(body)+"\n\n", string(initial[1]))

	// Drain the empty-book event, then nothing more. 收掉订单簿变空的事件，之后什么都没有。
	for range 3 {
		require.NoError(t, h.poll(ctx))
	}
	for len(s.frames) > 0 {
		require.Contains(t, string(<-s.frames), "event: book")
	}
	requireNoFrame(t, s)
}

// A client that stops reading is dropped once its buffer is full; the others keep getting frames.
// 不再读取的客户端在缓冲满了之后被断开；其他客户端照常收帧。
func TestHubDropsSlowClient(t *testing.T) {
	e := newEnv(t, true)
	h := manualHub(e, 2, 10)
	ctx := context.Background()
	_, slow, err := h.Subscribe()
	require.NoError(t, err)
	_, fast, err := h.Subscribe()
	require.NoError(t, err)

	require.NoError(t, h.poll(ctx)) // book + trades: both buffers (2) are now full 两个缓冲（2）都满了
	<-fast.frames
	<-fast.frames

	k := e.user()
	e.place(k, "buy", "40000.00", "0.1000", "b1")
	require.Contains(t, pollUntilFrame(t, h, fast), "40000.00")

	// slow still has its 2 old frames, then its channel is closed. slow 还留着 2 个旧帧，然后通道被关闭。
	<-slow.frames
	<-slow.frames
	_, open := <-slow.frames
	require.False(t, open)
	h.mu.Lock()
	require.Len(t, h.clients, 1)
	h.mu.Unlock()
	h.Unsubscribe(slow) // already dropped: must not panic (no double close) 已断开：不能 panic（不能关两次）
}

// At MaxClients, Subscribe says no; Unsubscribe frees a slot. 到达 MaxClients 时 Subscribe 拒绝；Unsubscribe 腾出名额。
func TestHubMaxClients(t *testing.T) {
	e := newEnv(t, true)
	h := manualHub(e, 1, 2)
	_, a, err := h.Subscribe()
	require.NoError(t, err)
	_, _, err = h.Subscribe()
	require.NoError(t, err)
	_, _, err = h.Subscribe()
	require.ErrorIs(t, err, errTooManyStreams)
	h.Unsubscribe(a)
	h.Unsubscribe(a) // twice is fine 调两次也没问题
	_, _, err = h.Subscribe()
	require.NoError(t, err)
}

// Cancelling Run's context closes every client (so handlers return and shutdown isn't held up) and
// refuses new ones. 取消 Run 的 context 会关闭所有客户端（处理函数随之返回，关闭不会被拖住），并拒绝新客户端。
func TestHubRunClosesClientsOnShutdown(t *testing.T) {
	e := newEnv(t, true)
	h := NewHub(e.eng, e.l, testHubConfig)
	_, s, err := h.Subscribe()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); h.Run(ctx) }()

	require.Equal(t, emptyBookFrame, string(<-s.frames)) // Run polls at once Run 一启动就轮询
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return")
	}
	for range s.frames { // drain what was buffered; the loop ends because the channel is closed 收完缓冲；通道关闭所以循环会结束
	}
	_, _, err = h.Subscribe()
	require.ErrorIs(t, err, errHubClosed)
}
