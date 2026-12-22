package settler

import (
	"bytes"
	"context"
	"errors"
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

// fakeLedger records every call in order and fails the first failN[key] calls for a key.
// Keys look like "t1" (SettleTrade of trade 1) or "c2" (ReleaseHold of order 2).
// fakeLedger 按顺序记录每次调用，并让某个键的前 failN[key] 次调用失败。键形如 "t1"（结算成交 1）、"c2"（解冻订单 2）。
type fakeLedger struct {
	mu       sync.Mutex
	calls    []string
	failN    map[string]int
	releases []ledger.Release
	trades   []ledger.Trade

	// For SettleBatch (batch_test.go). SettleBatch 用（batch_test.go）。
	batches      [][]string
	beforeCommit func()
}

func (f *fakeLedger) record(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, key)
	if f.failN[key] != 0 {
		if f.failN[key] > 0 {
			f.failN[key]--
		}
		return errors.New("db down")
	}
	return nil
}

func (f *fakeLedger) SettleTrade(_ context.Context, t ledger.Trade) error {
	err := f.record(fmt.Sprintf("t%d", t.ID))
	if err == nil {
		f.mu.Lock()
		f.trades = append(f.trades, t)
		f.mu.Unlock()
	}
	return err
}

func (f *fakeLedger) ReleaseHold(_ context.Context, r ledger.Release) error {
	err := f.record(fmt.Sprintf("c%d", r.OrderID))
	if err == nil {
		f.mu.Lock()
		f.releases = append(f.releases, r)
		f.mu.Unlock()
	}
	return err
}

func (f *fakeLedger) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// noWait is a backoff that never sleeps, so retry tests run instantly. noWait 不睡眠的退避，让重试测试瞬间跑完。
func noWait(int) time.Duration { return 0 }

// runAsync starts Run in a goroutine and returns a channel closed when Run returns.
// runAsync 在 goroutine 里启动 Run，Run 返回时关闭返回的通道。
func runAsync(ctx context.Context, events <-chan engine.Event, l Ledger, b func(int) time.Duration) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, events, l, b)
	}()
	return done
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("settler did not return")
	}
}

// Review Focus 5: a failing trade is retried until it succeeds, and the cancel that came after it
// is not applied before it. 第 5 条：失败的成交会一直重试到成功，排在它后面的撤单不会提前执行。
func TestSettlerRetriesInOrder(t *testing.T) {
	f := &fakeLedger{failN: map[string]int{"t1": 2}}
	events := make(chan engine.Event, 2)
	events <- engine.TradeEvent{TradeID: 1, BuyOrderID: 10, SellOrderID: 11, BuyerUserID: 1, SellerUserID: 2,
		MakerOrderID: 11, TakerOrderID: 10, BuyLimitPrice: 50_000_000_000, Price: 49_000_000_000, Qty: 10_000}
	events <- engine.CancelledEvent{OrderID: 2, UserID: 1, Side: engine.Buy, LimitPrice: 50_000_000_000,
		RemainingQty: 10_000, Reason: "self_trade"}
	close(events)

	waitDone(t, runAsync(context.Background(), events, f, noWait))

	require.Equal(t, []string{"t1", "t1", "t1", "c2"}, f.snapshot())
	// Fields are mapped one to one. 字段一一对应。
	require.Equal(t, ledger.Trade{ID: 1, BuyOrderID: 10, SellOrderID: 11, BuyerUserID: 1, SellerUserID: 2,
		MakerOrderID: 11, TakerOrderID: 10, BuyLimitPrice: 50_000_000_000, Price: 49_000_000_000, Qty: 10_000}, f.trades[0])
	require.Equal(t, ledger.Release{OrderID: 2, UserID: 1, Side: "buy", LimitPrice: 50_000_000_000,
		RemainingQty: 10_000, Reason: "self_trade"}, f.releases[0])
}

// The cancel reply is sent exactly once, only after ReleaseHold succeeded (not once per retry).
// 撤单回复只发一次，而且是在解冻成功之后（不是每次重试都发）。
func TestSettlerRepliesCancel(t *testing.T) {
	f := &fakeLedger{failN: map[string]int{"c7": 2}}
	reply := make(chan engine.CancelResult, 1)
	events := make(chan engine.Event, 2)
	events <- engine.CancelledEvent{OrderID: 7, UserID: 3, Side: engine.Sell, LimitPrice: 50_000_000_000,
		RemainingQty: 20_000, Reason: "user", Reply: reply}
	events <- engine.TradeEvent{TradeID: 8, BuyLimitPrice: 1, Price: 1, Qty: 1}
	close(events)

	waitDone(t, runAsync(context.Background(), events, f, noWait))

	require.Equal(t, []string{"c7", "c7", "c7", "t8"}, f.snapshot())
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
	require.Equal(t, "sell", f.releases[0].Side)
}

// Cancelling ctx stops Run even while it is retrying an event that keeps failing, and also while
// it is waiting for the next event. ctx 取消后 Run 会返回：无论是在重试一直失败的事件，还是在等下一个事件。
func TestSettlerStopsOnCtx(t *testing.T) {
	t.Run("while retrying", func(t *testing.T) {
		f := &fakeLedger{failN: map[string]int{"t1": -1}} // -1: fail forever 永远失败
		events := make(chan engine.Event, 1)
		events <- engine.TradeEvent{TradeID: 1}
		ctx, cancel := context.WithCancel(context.Background())
		done := runAsync(ctx, events, f, func(int) time.Duration { return time.Millisecond })
		require.Eventually(t, func() bool { return len(f.snapshot()) >= 3 }, 2*time.Second, time.Millisecond)
		cancel()
		waitDone(t, done)
	})
	t.Run("while idle", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		done := runAsync(ctx, make(chan engine.Event), &fakeLedger{}, noWait)
		cancel()
		waitDone(t, done)
	})
	t.Run("events closed", func(t *testing.T) {
		events := make(chan engine.Event)
		close(events)
		waitDone(t, runAsync(context.Background(), events, &fakeLedger{}, noWait))
	})
}

// From attempt 10 on every failure is logged at ERROR with SETTLER_STUCK; earlier ones are WARN.
// 从第 10 次起每次失败都以 ERROR 级别记 SETTLER_STUCK；之前的是 WARN。
func TestSettlerLogsStuck(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&lockedWriter{w: &buf, mu: &mu}, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	f := &fakeLedger{failN: map[string]int{"t1": 11}}
	events := make(chan engine.Event, 1)
	events <- engine.TradeEvent{TradeID: 1}
	close(events)
	waitDone(t, runAsync(context.Background(), events, f, noWait))

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	require.Equal(t, 12, len(f.snapshot()))                  // 11 failures + 1 success 11 次失败 + 1 次成功
	require.Equal(t, 2, strings.Count(out, "SETTLER_STUCK")) // attempts 10 and 11 第 10、11 次
	require.Equal(t, 9, strings.Count(out, "level=WARN"))
	require.Equal(t, 2, strings.Count(out, "level=ERROR"))
}

// Backoff is capped at 5s whatever the backoff function says. 不管退避函数返回多少，都封顶 5 秒。
func TestCapBackoff(t *testing.T) {
	require.Equal(t, 5*time.Second, capped(func(int) time.Duration { return time.Hour }, 3))
	require.Equal(t, 10*time.Millisecond, capped(func(int) time.Duration { return 10 * time.Millisecond }, 1))
	require.Equal(t, 5*time.Second, DefaultBackoff(100))
	require.Equal(t, 100*time.Millisecond, DefaultBackoff(1))
	require.Equal(t, 200*time.Millisecond, DefaultBackoff(2))
}

// lockedWriter makes a bytes.Buffer safe to write from the settler goroutine while the test reads it.
// lockedWriter 让结算 goroutine 写、测试读同一个 bytes.Buffer 时不发生数据竞争。
type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
