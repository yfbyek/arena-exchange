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

// testIP is the remote IP hub tests subscribe from. hub 测试订阅时用的远端 IP。
const testIP = "192.0.2.1"

const (
	emptyBookFrame   = "event: book\ndata: {\"bids\":[],\"asks\":[]}\n\n"
	emptyTradesFrame = "event: trades\ndata: {\"trades\":[]}\n\n"
)

// manualHub builds a hub on e's engine and ledger that only moves when the test calls poll.
// manualHub 在 e 的引擎和账本上建一个 hub，只有测试调用 poll 时它才动。
func manualHub(e *env, buffer, maxClients int) *Hub {
	cfg := testHubConfig
	cfg.Interval, cfg.Buffer, cfg.MaxClients, cfg.PerIP = time.Hour, buffer, maxClients, maxClients
	return NewHub(e.eng, e.l, cfg)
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

	initial, s, err := h.Subscribe(streamClient{ip: testIP})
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

	initial, _, err = h.Subscribe(streamClient{ip: testIP})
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
	_, s, err := h.Subscribe(streamClient{ip: testIP})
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
	initial, _, err := h.Subscribe(streamClient{ip: testIP})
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
	_, slow, err := h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
	_, fast, err := h.Subscribe(streamClient{ip: testIP})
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
	_, a, err := h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
	_, _, err = h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
	_, _, err = h.Subscribe(streamClient{ip: testIP})
	require.ErrorIs(t, err, errTooManyStreams)
	h.Unsubscribe(a)
	h.Unsubscribe(a) // twice is fine 调两次也没问题
	_, _, err = h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
}

// Cancelling Run's context closes every client (so handlers return and shutdown isn't held up) and
// refuses new ones. 取消 Run 的 context 会关闭所有客户端（处理函数随之返回，关闭不会被拖住），并拒绝新客户端。
func TestHubRunClosesClientsOnShutdown(t *testing.T) {
	e := newEnv(t, true)
	h := NewHub(e.eng, e.l, testHubConfig)
	_, s, err := h.Subscribe(streamClient{ip: testIP})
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
	_, _, err = h.Subscribe(streamClient{ip: testIP})
	require.ErrorIs(t, err, errHubClosed)
}

// Security review fix: a client the hub dropped still counts against the limits until its handler
// calls Unsubscribe, so dropping never lets a client that ignores us exceed the cap.
// 安全审查修复：被 hub 断开的客户端在它的处理函数调用 Unsubscribe 之前仍然计入限制，断开不会让无视我们的客户端突破上限。
func TestHubDroppedClientKeepsSlotUntilUnsubscribe(t *testing.T) {
	e := newEnv(t, true)
	h := manualHub(e, 1, 1)
	_, s, err := h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
	require.NoError(t, h.poll(context.Background())) // book fills the buffer (1), trades → dropped book 填满缓冲（1），trades → 被断开
	h.mu.Lock()
	require.Empty(t, h.clients) // no more broadcasts to it 不再给它广播
	h.mu.Unlock()

	_, _, err = h.Subscribe(streamClient{ip: "198.51.100.7"})
	require.ErrorIs(t, err, errTooManyStreams) // its slot is still taken 它的名额还占着
	h.Unsubscribe(s)                           // its handler returns 它的处理函数返回
	_, _, err = h.Subscribe(streamClient{ip: "198.51.100.7"})
	require.NoError(t, err)
}

// At most PerIP streams per remote IP; other IPs are unaffected; the per-IP entry is removed at zero.
// 每个远端 IP 最多 PerIP 条推送；不影响其他 IP；计数归零时删除该 IP 的记录。
func TestHubPerIPLimit(t *testing.T) {
	e := newEnv(t, true)
	h := manualHub(e, 4, 10)
	h.cfg.PerIP = 2
	_, a1, err := h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
	_, a2, err := h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
	_, _, err = h.Subscribe(streamClient{ip: testIP})
	require.ErrorIs(t, err, errTooManyFromIP)
	_, b, err := h.Subscribe(streamClient{ip: "198.51.100.7"})
	require.NoError(t, err)

	h.Unsubscribe(a1)
	_, a3, err := h.Subscribe(streamClient{ip: testIP})
	require.NoError(t, err)
	for _, s := range []*subscriber{a2, a3, b} {
		h.Unsubscribe(s)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Zero(t, h.slots)
	require.Empty(t, h.slotsByIP)
}

// Fail closed: an empty IP is never "no limit"; it shares the capped unknown bucket. Only an explicit
// trusted proxy skips the per-IP cap, and even it stays under the global cap.
// 收紧：空 IP 绝不等于「不限」，它共用受限的 unknown 桶。只有明确的受信任代理才跳过每 IP 限制，而且它仍受总数限制。
func TestHubEmptyIPCappedProxyExempt(t *testing.T) {
	e := newEnv(t, true)
	h := manualHub(e, 4, 4)
	h.cfg.PerIP = 2
	for range 2 {
		_, _, err := h.Subscribe(streamClient{ip: ""})
		require.NoError(t, err)
	}
	_, _, err := h.Subscribe(streamClient{ip: ""})
	require.ErrorIs(t, err, errTooManyFromIP)
	_, _, err = h.Subscribe(streamClient{ip: unknownClient})
	require.ErrorIs(t, err, errTooManyFromIP, "same bucket as empty 和空 IP 同一个桶")

	proxy := streamClient{ip: "172.29.40.10", exempt: true}
	for range 2 { // 2 more than PerIP would allow… 比 PerIP 允许的多 2 条……
		_, _, err := h.Subscribe(proxy)
		require.NoError(t, err)
	}
	_, _, err = h.Subscribe(proxy) // …until the global cap (4) 直到总数上限（4）
	require.ErrorIs(t, err, errTooManyStreams)
}
