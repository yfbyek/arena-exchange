package settler

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ledger"
)

// SettleBatch makes fakeLedger behave like one transaction: it walks the ops in order through the
// same failN rules as the single calls; the first failure "rolls back" (nothing is kept in trades /
// releases) and returns an error. Every attempt is still recorded in calls, and each batch's keys are
// recorded in batches. beforeCommit, if set, runs just before a successful batch "commits".
// SettleBatch 让 fakeLedger 像一个事务那样工作：按顺序用和单个调用相同的 failN 规则走一遍 op；第一次失败就
// 「回滚」（trades / releases 里什么都不留）并返回错误。每次尝试仍记在 calls 里，每个批次的键记在 batches 里。
// 设置了 beforeCommit 的话，在批次「提交」成功前调用它。
func (f *fakeLedger) SettleBatch(_ context.Context, ops []ledger.BatchOp) error {
	var keys []string
	for _, op := range ops {
		if op.Trade != nil {
			keys = append(keys, fmt.Sprintf("t%d", op.Trade.ID))
		} else {
			keys = append(keys, fmt.Sprintf("c%d", op.Release.OrderID))
		}
	}
	f.mu.Lock()
	f.batches = append(f.batches, keys)
	f.mu.Unlock()
	for _, k := range keys {
		if err := f.record(k); err != nil {
			return fmt.Errorf("batch %v: %w", keys, err) // rolled back: nothing kept 回滚：什么都不留
		}
	}
	if f.beforeCommit != nil {
		f.beforeCommit()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, op := range ops {
		if op.Trade != nil {
			f.trades = append(f.trades, *op.Trade)
		} else {
			f.releases = append(f.releases, *op.Release)
		}
	}
	return nil
}

// batchesSnapshot copies the recorded batches under the lock. batchesSnapshot 在锁内复制记录的批次。
func (f *fakeLedger) batchesSnapshot() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]string(nil), f.batches...)
}

// committed lists what was kept, as keys, trades first then releases. committed 按键列出保留下来的结果，先成交后解冻。
func (f *fakeLedger) committed() (trades, releases []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.trades {
		trades = append(trades, fmt.Sprintf("t%d", t.ID))
	}
	for _, r := range f.releases {
		releases = append(releases, fmt.Sprintf("c%d", r.OrderID))
	}
	return trades, releases
}

// queued returns a closed channel holding evs, so Run sees them all queued at once.
// queued 返回一个装好 evs 并已关闭的通道，Run 会一次看到它们全部在排队。
func queued(evs ...engine.Event) chan engine.Event {
	ch := make(chan engine.Event, len(evs))
	for _, ev := range evs {
		ch <- ev
	}
	close(ch)
	return ch
}

func trade(id int64) engine.TradeEvent {
	return engine.TradeEvent{TradeID: id, BuyOrderID: id * 10, SellOrderID: id*10 + 1, BuyLimitPrice: 1, Price: 1, Qty: 1}
}

func cancel(orderID int64, reply chan engine.CancelResult) engine.CancelledEvent {
	return engine.CancelledEvent{OrderID: orderID, UserID: 1, Side: engine.Buy, LimitPrice: 1, RemainingQty: 1,
		Reason: "user", Reply: reply}
}

// requireOneReply asserts reply got exactly one successful CancelResult. requireOneReply 断言 reply 恰好收到一次成功结果。
func requireOneReply(t *testing.T, reply chan engine.CancelResult) {
	t.Helper()
	select {
	case res := <-reply:
		require.NoError(t, res.Err)
	default:
		t.Fatal("no reply sent")
	}
	select {
	case <-reply:
		t.Fatal("reply sent twice")
	default:
	}
}

// Queued trades and cancels are settled as ONE batch, in the engine's order, and the cancel is
// answered only after that batch committed (beforeCommit sees no reply yet).
// 排队的成交和撤单作为**一个**批次、按引擎顺序结算；撤单只在批次提交之后才回复（beforeCommit 时还看不到回复）。
func TestSettlerBatchesQueuedEvents(t *testing.T) {
	reply := make(chan engine.CancelResult, 1)
	f := &fakeLedger{}
	f.beforeCommit = func() { require.Len(t, reply, 0, "replied before commit") }
	events := queued(trade(1), cancel(2, reply), trade(3), cancel(4, nil), trade(5))

	waitDone(t, runAsync(context.Background(), events, f, noWait))

	require.Equal(t, [][]string{{"t1", "c2", "t3", "c4", "t5"}}, f.batchesSnapshot())
	trades, releases := f.committed()
	require.Equal(t, []string{"t1", "t3", "t5"}, trades)
	require.Equal(t, []string{"c2", "c4"}, releases)
	require.Equal(t, toTrade(trade(3)), f.trades[1], "fields mapped one to one")
	require.Equal(t, "buy", f.releases[0].Side)
	requireOneReply(t, reply)
}

// drain never takes more than MaxBatch events; the rest go in the next batch, order kept.
// drain 一次最多取 MaxBatch 个事件；剩下的进下一批，顺序不变。
func TestSettlerBatchCapped(t *testing.T) {
	var evs []engine.Event
	var want []string
	for i := range MaxBatch + 3 {
		evs = append(evs, trade(int64(i+1)))
		want = append(want, fmt.Sprintf("t%d", i+1))
	}
	f := &fakeLedger{}
	waitDone(t, runAsync(context.Background(), queued(evs...), f, noWait))

	b := f.batchesSnapshot()
	require.Len(t, b, 2)
	require.Len(t, b[0], MaxBatch)
	require.Len(t, b[1], 3)
	trades, _ := f.committed()
	require.Equal(t, want, trades)
}

// drain returns at once when nothing else is queued: a lone event is not held back waiting for
// company, and goes through the single-event path (no SettleBatch call).
// 没有别的事件排队时 drain 立即返回：单个事件不会为了凑批被扣住，而是走单个事件的路径（不调用 SettleBatch）。
func TestSettlerLoneEventNotBatched(t *testing.T) {
	f := &fakeLedger{}
	events := make(chan engine.Event) // unbuffered: one event at a time 无缓冲：一次一个
	done := runAsync(context.Background(), events, f, noWait)
	events <- trade(1)
	require.Eventually(t, func() bool { tr, _ := f.committed(); return len(tr) == 1 }, 2*time.Second, time.Millisecond)
	events <- trade(2)
	close(events)
	waitDone(t, done)
	require.Empty(t, f.batchesSnapshot())
	require.Equal(t, []string{"t1", "t2"}, f.snapshot())
}

// One bad event fails the batch; the settler then applies the same events one per transaction:
// t1 commits, t2 is retried (WARN) until it succeeds, c3 follows. Nothing is lost, skipped, reordered
// or applied twice, and the cancel is answered once, after its own commit.
// 一个坏事件让批次失败；结算接着把同样的事件一个事务一个地执行：t1 提交，t2 重试（WARN）直到成功，c3 跟上。
// 没有事件丢失、跳过、乱序或执行两次，撤单在自己提交之后只回复一次。
func TestSettlerBatchFallsBackOneByOne(t *testing.T) {
	logs := captureLogs(t)
	reply := make(chan engine.CancelResult, 1)
	f := &fakeLedger{failN: map[string]int{"t2": 2}}
	f.beforeCommit = func() { t.Error("the failing batch must not commit") }
	events := queued(trade(1), trade(2), cancel(3, reply))

	waitDone(t, runAsync(context.Background(), events, f, noWait))

	require.Equal(t, [][]string{{"t1", "t2", "c3"}}, f.batchesSnapshot())
	// Batch attempt (t1 ok, t2 fails → rollback), then one by one: t1, t2 ×2 more, c3.
	// 批次尝试（t1 成功、t2 失败 → 回滚），然后逐个：t1，t2 再两次，c3。
	require.Equal(t, []string{"t1", "t2", "t1", "t2", "t2", "c3"}, f.snapshot())
	trades, releases := f.committed()
	require.Equal(t, []string{"t1", "t2"}, trades, "each trade kept exactly once")
	require.Equal(t, []string{"c3"}, releases)
	requireOneReply(t, reply)
	out := logs()
	require.Equal(t, 1, strings.Count(out, "settler batch failed"))
	require.Equal(t, 1, strings.Count(out, "settler retry"), "the bad event surfaces as before")
}

// A permanently bad event: the events before it commit, it is logged as SETTLER_STUCK like today, and
// the events after it are neither applied nor answered — they wait, they are not dropped.
// 永久坏掉的事件：它前面的事件提交，它像现在一样记 SETTLER_STUCK，它后面的事件既不执行也不回复——是在等，不是被丢掉。
func TestSettlerBatchStuckEventBlocksTheRest(t *testing.T) {
	logs := captureLogs(t)
	reply := make(chan engine.CancelResult, 1)
	f := &fakeLedger{failN: map[string]int{"t2": -1}}
	ctx, stop := context.WithCancel(context.Background())
	done := runAsync(ctx, queued(trade(1), trade(2), cancel(3, reply)), f, noWait)

	require.Eventually(t, func() bool { return strings.Contains(logs(), "SETTLER_STUCK") }, 2*time.Second, time.Millisecond)
	stop()
	waitDone(t, done)

	trades, releases := f.committed()
	require.Equal(t, []string{"t1"}, trades)
	require.Empty(t, releases)
	require.Len(t, reply, 0, "c3 was never released, so never answered")
	require.NotContains(t, f.snapshot(), "c3")
}

// The fallback path also works for an event type the settler doesn't know: the batch is refused
// before any ledger call, and the one-by-one path reports it as before. Cancelling ctx stops it.
// 退回逐个路径对结算不认识的事件类型同样适用：批次在调用账本前就被拒绝，逐个路径照旧报告它。取消 ctx 后停止。
func TestSettlerBatchUnknownEvent(t *testing.T) {
	logs := captureLogs(t)
	f := &fakeLedger{}
	ctx, stop := context.WithCancel(context.Background())
	done := runAsync(ctx, queued(trade(1), unknownEvent{}), f, func(int) time.Duration { return time.Millisecond })
	require.Eventually(t, func() bool { return strings.Contains(logs(), "SETTLER_STUCK") }, 5*time.Second, time.Millisecond)
	stop()
	waitDone(t, done)
	require.Empty(t, f.batchesSnapshot(), "no SettleBatch call for a batch with an unknown event")
	trades, _ := f.committed()
	require.Equal(t, []string{"t1"}, trades)
	require.Contains(t, logs(), "unknown event type")
}

// unknownEvent is an Event type the settler doesn't handle. Embedding TradeEvent gives it the
// unexported isEvent method, so it satisfies engine.Event, but it is a different type in a switch.
// unknownEvent 是结算不处理的事件类型。内嵌 TradeEvent 让它获得未导出的 isEvent 方法，从而满足 engine.Event，
// 但在类型 switch 里它是另一种类型。
type unknownEvent struct{ engine.TradeEvent }

// captureLogs sends slog output to a buffer for the test and returns a reader for it.
// captureLogs 在测试期间把 slog 输出写进缓冲区，并返回读取函数。
func captureLogs(t *testing.T) func() string {
	t.Helper()
	var buf bytes.Buffer
	var mu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}
