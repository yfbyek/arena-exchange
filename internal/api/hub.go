package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ledger"
)

// Market stream, part 1: the hub (TECH-SPEC §7.2). ONE goroutine polls the engine and MySQL a few times a
// second and fans out what changed to every connected client. N clients cost one snapshot + one query per
// tick, not N, and the engine and settler know nothing about streaming.
// 行情推送第一部分：hub（技术方案 §7.2）。**一个** goroutine 每秒查几次引擎和 MySQL，把变化分发给所有连着的客户端。
// N 个客户端每个周期也只花一次快照加一次查询，而不是 N 次；引擎和结算完全不知道推送的存在。

// Limits that keep a public, unauthenticated stream from being used to exhaust the server
// (TECH-SPEC §7.2 "Abuse limits"). 让公开、无需登录的推送不能被用来耗尽服务器的限制（技术方案 §7.2「防滥用限制」）。
const (
	maxStreams         = 1000             // concurrent streams in total 总并发推送数
	maxStreamsPerIP    = 5                // concurrent streams per remote IP 每个远端 IP 的并发推送数
	streamMaxLifetime  = 30 * time.Minute // then the server ends it; EventSource reconnects 到时服务器结束它；EventSource 会重连
	streamWriteTimeout = 10 * time.Second // one write may block this long, then the client is cut off 一次写最多阻塞这么久，然后断开客户端
)

// HubConfig tunes the hub and its streams. Fields are plain numbers so tests can make them small and fast.
// HubConfig 是 hub 和推送的参数。都是普通数字，测试可以调小调快。
type HubConfig struct {
	Interval     time.Duration // how often to look for changes 多久检查一次变化
	Buffer       int           // frames a client may fall behind before it is dropped 客户端最多落后几帧，再多就断开它
	MaxClients   int           // more concurrent streams → 503 BUSY 同时连接超过这个数 → 503 BUSY
	PerIP        int           // more concurrent streams from one IP → 503 BUSY 同一 IP 超过这个数 → 503 BUSY
	Heartbeat    time.Duration // an idle stream sends ": ping" this often 空闲的推送每隔这么久发一次 ": ping"
	MaxLifetime  time.Duration // a stream is ended after this long 推送最长持续这么久
	WriteTimeout time.Duration // deadline for each write to a client 每次写客户端的截止时间
}

// DefaultHubConfig: 200 ms keeps the page within ~0.2 s of the engine for 5 snapshots/s, whatever the
// number of viewers. DefaultHubConfig：200 毫秒让页面和引擎的差距在约 0.2 秒内，每秒 5 次快照，与观看人数无关。
var DefaultHubConfig = HubConfig{
	Interval: 200 * time.Millisecond, Buffer: 64, MaxClients: maxStreams, PerIP: maxStreamsPerIP,
	Heartbeat: 15 * time.Second, MaxLifetime: streamMaxLifetime, WriteTimeout: streamWriteTimeout,
}

const (
	snapshotWait  = time.Second // how long a tick waits for the engine's snapshot 每个周期等引擎快照多久
	streamDepth   = 10          // levels per side in a `book` event = GET /book's default 每边档数，和 GET /book 默认值一样
	streamRecent  = 50          // trades a new client gets first = GET /trades' default 新客户端先拿到的成交数
	tradesPerPoll = 100         // max new trades read per tick; the rest come next tick 每个周期最多读多少条新成交，剩下的下个周期再读
)

// Errors Subscribe can return; the handler answers all of them with 503 BUSY.
// Subscribe 可能返回的错误；处理函数都回 503 BUSY。
var (
	errTooManyStreams = errors.New("too many market stream clients, retry later")
	errTooManyFromIP  = errors.New("too many market streams from your address, close one first")
	errHubClosed      = errors.New("market stream is shutting down")
)

// subscriber is one connected client. frames is buffered; the hub never blocks on it, and closes it when
// it drops the client (too slow) or shuts down. ip and released belong to the slot accounting.
// subscriber 是一个连着的客户端。frames 有缓冲；hub 从不阻塞在它上面，断开客户端（太慢）或关闭时会关掉它。ip 和 released 用于名额计数。
type subscriber struct {
	frames   chan []byte
	ip       string // remote IP, for the per-IP limit 远端 IP，用于每 IP 限制
	released bool   // its slot was given back (guarded by Hub.mu) 名额已归还（由 Hub.mu 保护）
}

// Hub owns the latest market state and the set of clients. Build it with NewHub, start Run in its own
// goroutine, and pass it in Deps.Hub.
// Hub 持有最新的行情状态和客户端集合。用 NewHub 创建，在单独的 goroutine 里跑 Run，并放进 Deps.Hub。
type Hub struct {
	eng    *engine.Engine
	ledger *ledger.Ledger
	cfg    HubConfig

	// Used only by the Run goroutine, so no lock. 只有 Run 所在的 goroutine 用，所以不加锁。
	lastTradeID  int64 // newest trade already sent 已经发出的最新成交号
	tradesLoaded bool  // the first query (latest 50) is done 第一次查询（最近 50 条）已完成
	failing      bool  // last poll failed (log only on change) 上次轮询失败（只在状态变化时记日志）

	mu sync.Mutex // guards everything below 保护下面所有字段
	// clients get broadcasts; a dropped client leaves this map at once. 收广播的客户端；被断开的客户端立刻离开这个 map。
	clients map[*subscriber]struct{}
	// Slots are counted from Subscribe until the handler calls Unsubscribe, NOT until drop: a dropped
	// client may still hold its connection for a moment, and must keep counting against the limits.
	// 名额从 Subscribe 算到处理函数调用 Unsubscribe，**不是**到 drop：被断开的客户端可能还占着连接一会儿，必须继续计入限制。
	slots       int
	slotsByIP   map[string]int
	bookFrame   []byte            // last `book` frame sent; nil until the first snapshot 最近发出的 book 帧
	recent      []marketTradeJSON // latest trades, newest first, ≤ streamRecent 最近成交，最新在前
	tradesFrame []byte            // `trades` frame of recent, for new clients; nil until loaded 给新客户端的 trades 帧
	closed      bool
}

// NewHub builds a hub; nothing runs until Run. NewHub 创建 hub；调用 Run 之前什么都不跑。
func NewHub(eng *engine.Engine, l *ledger.Ledger, cfg HubConfig) *Hub {
	return &Hub{eng: eng, ledger: l, cfg: cfg, clients: map[*subscriber]struct{}{}, slotsByIP: map[string]int{}}
}

// sseFrame encodes one Server-Sent Event: "event: <name>\ndata: <json>\n\n". json.Marshal never emits a
// newline, so the data fits on one "data:" line. Encoded once per change, then written to every client.
// sseFrame 编码一个 SSE 事件。json.Marshal 不会输出换行，所以数据正好放在一行 data: 里。每次变化只编码一次，再写给所有客户端。
func sseFrame(event string, v any) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return fmt.Appendf(nil, "event: %s\ndata: %s\n\n", event, data), nil
}

// Subscribe registers client c and takes one slot, which the caller MUST give back with Unsubscribe (defer
// it). It returns the frames that describe the current state (send them first) and the subscriber whose
// channel carries every later change. Both happen under one lock, so a change is either already in the
// initial frames or arrives on the channel: never lost, never doubled.
// Subscribe 登记客户端 c 并占用一个名额，调用方**必须**用 Unsubscribe 归还（用 defer）。返回描述当前状态的帧（先发它们），
// 以及之后每次变化都会送达的订阅者。两件事在同一把锁里完成，所以一次变化要么已经在初始帧里，要么会从通道送来：不丢、不重。
func (h *Hub) Subscribe(c streamClient) ([][]byte, *subscriber, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, errHubClosed
	}
	if h.slots >= h.cfg.MaxClients {
		return nil, nil, errTooManyStreams
	}
	// Fail closed: an empty IP is never "no limit", it shares the capped unknown bucket. Only a trusted
	// proxy (classify in proxies.go) skips the per-IP cap.
	// 收紧：空 IP 绝不等于「不限」，它和其他未知客户端共用一个受限的桶。只有受信任的代理（proxies.go 的 classify）不受每 IP 限制。
	if c.ip == "" {
		c.ip = unknownClient
	}
	if !c.exempt && h.slotsByIP[c.ip] >= h.cfg.PerIP {
		return nil, nil, errTooManyFromIP
	}
	h.slots++
	h.slotsByIP[c.ip]++
	s := &subscriber{frames: make(chan []byte, h.cfg.Buffer), ip: c.ip}
	h.clients[s] = struct{}{}
	var initial [][]byte
	for _, f := range [][]byte{h.bookFrame, h.tradesFrame} {
		if f != nil {
			initial = append(initial, f)
		}
	}
	return initial, s, nil
}

// Unsubscribe is called once the client's handler is finished with the connection: it stops broadcasts
// (if the hub hadn't dropped it already) and gives the slot back. Calling it twice is harmless.
// Unsubscribe 在客户端的处理函数用完连接后调用：停止广播（如果 hub 还没断开它）并归还名额。调两次也无害。
func (h *Hub) Unsubscribe(s *subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop(s)
	if s.released {
		return
	}
	s.released = true
	h.slots--
	if h.slotsByIP[s.ip]--; h.slotsByIP[s.ip] == 0 {
		delete(h.slotsByIP, s.ip) // keep the map from growing forever 防止 map 无限增长
	}
}

// drop stops broadcasts to s and closes its channel, which tells its handler to return. The slot stays
// taken until that handler calls Unsubscribe. Caller holds h.mu. The map check makes it idempotent: a
// channel must never be closed twice (that panics).
// drop 停止给 s 广播并关闭它的通道，通知它的处理函数返回。名额要等那个处理函数调用 Unsubscribe 才归还。调用方持有 h.mu。
// 先查 map 保证只关一次：通道关两次会 panic。
func (h *Hub) drop(s *subscriber) {
	if _, ok := h.clients[s]; ok {
		delete(h.clients, s)
		close(s.frames)
	}
}

// broadcast offers frame to every client without waiting. A client whose buffer is full is dropped:
// waiting would let one slow phone stall everybody, and skipping frames would leave gaps in its trades.
// Its browser reconnects (EventSource does that by itself) and starts again from the full state.
// Caller holds h.mu.
// broadcast 不等待地把帧交给每个客户端。缓冲满了的客户端被断开：等它会让一个慢手机拖住所有人，跳过帧又会让它的成交缺一段。
// 它的浏览器会自动重连（EventSource 自带），从完整状态重新开始。调用方持有 h.mu。
func (h *Hub) broadcast(frame []byte) {
	for s := range h.clients { // deleting while ranging over a map is allowed in Go 遍历 map 时删除是允许的
		select {
		case s.frames <- frame:
		default:
			slog.Warn("market stream: client too slow, disconnecting")
			h.drop(s)
		}
	}
}

// Run polls every cfg.Interval until ctx is cancelled, then closes every client so their handlers
// return and graceful shutdown is not held up by open streams.
// Run 每隔 cfg.Interval 轮询一次，直到 ctx 取消；然后关闭所有客户端，让它们的处理函数返回，优雅关闭不会被打开的推送拖住。
func (h *Hub) Run(ctx context.Context) {
	defer h.close()
	ticker := time.NewTicker(h.cfg.Interval)
	defer ticker.Stop()
	for {
		err := h.poll(ctx)
		if ctx.Err() != nil {
			return // shutting down: a failed last poll is expected 正在关闭：最后一次轮询失败是正常的
		}
		h.report(err)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// close marks the hub closed and drops every client. close 把 hub 标为已关闭并断开所有客户端。
func (h *Hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.clients {
		h.drop(s)
	}
}

// report logs only when polling starts or stops failing, not 5 times a second during an outage.
// report 只在轮询开始失败或恢复时记日志，故障期间不会每秒刷 5 行。
func (h *Hub) report(err error) {
	if err != nil && !h.failing {
		slog.Warn("market stream: poll failed, retrying every tick", "err", err)
	}
	if err == nil && h.failing {
		slog.Info("market stream: poll recovered")
	}
	h.failing = err != nil
}

// poll checks the book and the trades once. A failed half doesn't stop the other half.
// poll 检查一次订单簿和成交。一半失败不影响另一半。
func (h *Hub) poll(ctx context.Context) error {
	return errors.Join(h.pollBook(ctx), h.pollTrades(ctx))
}

// pollBook asks the engine for a snapshot (the same SnapshotCmd as GET /book) and broadcasts a `book`
// event only if the encoded JSON differs from the last one sent.
// pollBook 向引擎要一份快照（和 GET /book 同一个 SnapshotCmd），编码后的 JSON 和上次发的不同时才广播 book 事件。
func (h *Hub) pollBook(ctx context.Context) error {
	reply := make(chan engine.BookView, 1)
	view, err := ask(ctx, h.eng, engine.SnapshotCmd{Depth: streamDepth, Reply: reply}, reply, snapshotWait)
	if err != nil {
		return fmt.Errorf("book snapshot: %w", err) // BUSY or TIMEOUT: try again next tick 下个周期再试
	}
	frame, err := sseFrame("book", toBookResp(view))
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if bytes.Equal(frame, h.bookFrame) {
		return nil // nothing changed: send nothing 没变化：什么都不发
	}
	h.bookFrame = frame
	h.broadcast(frame)
	return nil
}

// pollTrades reads trades settled since the last tick (WHERE id > lastTradeID) and broadcasts them,
// newest first, as one `trades` event. The very first call loads the latest 50 instead.
// Only rows in the trades table count, i.e. trades the ledger has settled.
// pollTrades 读取上个周期以来结算的成交（WHERE id > lastTradeID），按最新在前作为一个 trades 事件广播。
// 第一次调用改为读取最近 50 条。只算 trades 表里的行，也就是账本已经结算的成交。
func (h *Hub) pollTrades(ctx context.Context) error {
	var ts []ledger.MarketTrade
	var err error
	if !h.tradesLoaded {
		ts, err = h.ledger.RecentTrades(ctx, streamRecent) // newest first 最新在前
	} else {
		ts, err = h.ledger.TradesAfter(ctx, h.lastTradeID, tradesPerPoll) // oldest first 最早在前
		slices.Reverse(ts)                                                // → newest first 变成最新在前
	}
	if err != nil {
		return fmt.Errorf("trades: %w", err)
	}
	first := !h.tradesLoaded
	if !first && len(ts) == 0 {
		return nil // no new trades 没有新成交
	}
	h.tradesLoaded = true
	if len(ts) > 0 {
		h.lastTradeID = ts[0].ID
	}
	fresh := toMarketTrades(ts)

	h.mu.Lock()
	defer h.mu.Unlock()
	h.recent = append(fresh, h.recent...) // fresh is a new slice, so this never overwrites recent fresh 是新切片，不会覆盖 recent
	h.recent = h.recent[:min(len(h.recent), streamRecent)]
	if h.tradesFrame, err = sseFrame("trades", marketTradesResp{Trades: h.recent}); err != nil {
		return err
	}
	// The first load is sent even when empty: a client that connected before it still gets `book` then
	// `trades`, like everybody else. 第一次加载即使为空也发：在它之前连上的客户端也和其他人一样先收到 book 再收到 trades。
	if len(fresh) > 0 || first {
		frame, err := sseFrame("trades", marketTradesResp{Trades: fresh})
		if err != nil {
			return err
		}
		h.broadcast(frame)
	}
	return nil
}
