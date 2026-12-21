package engine

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// counter returns a deterministic trade-ID function: 1, 2, 3, … Only the engine goroutine calls it.
// counter 返回一个确定的成交号函数：1、2、3……只有引擎 goroutine 会调用它。
func counter() func() int64 {
	var n int64
	return func() int64 { n++; return n }
}

// runEngine loads `load`, runs the engine, sends every command in order, then closes the input and
// collects every event until the engine closes Events. After it returns the engine goroutine has
// finished, so the test may read e.book directly without a race.
// runEngine 先加载 load，启动引擎，按顺序发送所有命令，然后关闭输入并收集事件直到引擎关闭 Events。
// 返回时引擎 goroutine 已经结束，测试可以直接读 e.book 而不会有数据竞争。
func runEngine(t *testing.T, load []Order, cmds ...any) ([]Event, *Engine) {
	t.Helper()
	e := New(counter(), 16, 16)
	e.Load(load)
	done := make(chan struct{})
	go func() {
		e.Run(context.Background())
		close(done)
	}()
	var events []Event
	collected := make(chan struct{})
	go func() {
		for ev := range e.Events() {
			events = append(events, ev)
		}
		close(collected)
	}()
	for _, c := range cmds {
		e.Commands() <- c
	}
	close(e.Commands())
	<-done
	<-collected
	return events, e
}

// place is shorthand for a PlaceCmd. place 是 PlaceCmd 的简写。
func place(id, user int64, side Side, price, qty int64) PlaceCmd {
	return PlaceCmd{Order: Order{ID: id, UserID: user, Side: side, Price: price, Remaining: qty}}
}

// trades keeps only the TradeEvents. trades 只保留成交事件。
func trades(evs []Event) []TradeEvent {
	var out []TradeEvent
	for _, ev := range evs {
		if tr, ok := ev.(TradeEvent); ok {
			out = append(out, tr)
		}
	}
	return out
}

// TestPriceTimePriority: better price fills first; at one price the smaller ID fills first, even when it
// arrived later.
// TestPriceTimePriority：价格更优的先成交；同价时订单号小的先成交，即使它晚到。
func TestPriceTimePriority(t *testing.T) {
	evs, _ := runEngine(t, nil,
		place(1, 10, Sell, 101, 1),
		place(6, 11, Sell, 100, 1), // ID 6 arrives before ID 5 at the same price 同价 6 号先到
		place(5, 12, Sell, 100, 1),
		place(9, 20, Buy, 101, 3),
	)
	tr := trades(evs)
	require.Len(t, tr, 3)
	require.Equal(t, []int64{5, 6, 1}, []int64{tr[0].MakerOrderID, tr[1].MakerOrderID, tr[2].MakerOrderID})
	require.Equal(t, []int64{100, 100, 101}, []int64{tr[0].Price, tr[1].Price, tr[2].Price})
	require.Equal(t, []int64{1, 2, 3}, []int64{tr[0].TradeID, tr[1].TradeID, tr[2].TradeID})
}

// TestTradesAtMakerPrice: the trade price is the resting (maker) order's price, and BuyLimitPrice is the
// buy order's own limit whichever side is the taker.
// TestTradesAtMakerPrice：成交价是挂单（maker）的价格；BuyLimitPrice 永远是买单自己的限价，不管谁是 taker。
func TestTradesAtMakerPrice(t *testing.T) {
	// buy taker above a resting ask: trades at 100, buy limit 105. 买单吃卖单：成交价 100，买单限价 105。
	evs, _ := runEngine(t, nil, place(1, 10, Sell, 100, 4), place(2, 20, Buy, 105, 4))
	require.Equal(t, []Event{TradeEvent{
		TradeID: 1, MakerOrderID: 1, TakerOrderID: 2, BuyOrderID: 2, SellOrderID: 1,
		BuyerUserID: 20, SellerUserID: 10, BuyLimitPrice: 105, Price: 100, Qty: 4,
	}}, evs)

	// sell taker below a resting bid: trades at 105, buy limit 105. 卖单吃买单：成交价 105，买单限价 105。
	evs, _ = runEngine(t, nil, place(1, 10, Buy, 105, 4), place(2, 20, Sell, 100, 4))
	require.Equal(t, []Event{TradeEvent{
		TradeID: 1, MakerOrderID: 1, TakerOrderID: 2, BuyOrderID: 1, SellOrderID: 2,
		BuyerUserID: 10, SellerUserID: 20, BuyLimitPrice: 105, Price: 105, Qty: 4,
	}}, evs)
}

// TestPartialFillRests: a maker partly filled keeps its place with less Remaining; a taker partly filled
// rests the remainder at its own limit.
// TestPartialFillRests：maker 部分成交后保留原位、剩余减少；taker 部分成交后剩余按自己的限价挂单。
func TestPartialFillRests(t *testing.T) {
	_, e := runEngine(t, nil, place(1, 10, Sell, 100, 10), place(2, 20, Buy, 100, 4))
	require.Equal(t, BookView{Bids: []LevelView{}, Asks: []LevelView{{Price: 100, Qty: 6}}}, e.book.View(5))

	evs, e := runEngine(t, nil, place(1, 10, Sell, 100, 10), place(2, 20, Buy, 101, 15))
	require.Len(t, trades(evs), 1)
	require.Equal(t, int64(10), trades(evs)[0].Qty)
	require.Equal(t, BookView{Bids: []LevelView{{Price: 101, Qty: 5}}, Asks: []LevelView{}}, e.book.View(5))
	requireBookConsistent(t, e.book)
}

// TestTakerSweepsLevels: one taker walks through several price levels, each at that level's price,
// stops at its limit and rests the rest.
// TestTakerSweepsLevels：一张 taker 连续吃掉多个价格档，每档按该档价格成交，到自己的限价为止，剩下的挂单。
func TestTakerSweepsLevels(t *testing.T) {
	evs, e := runEngine(t, nil,
		place(1, 10, Sell, 100, 1),
		place(2, 10, Sell, 101, 1),
		place(3, 10, Sell, 102, 1),
		place(4, 10, Sell, 104, 1),
		place(5, 20, Buy, 102, 5),
	)
	tr := trades(evs)
	require.Len(t, tr, 3)
	for i, want := range []int64{100, 101, 102} {
		require.Equal(t, want, tr[i].Price)
		require.Equal(t, int64(1), tr[i].Qty)
		require.Equal(t, int64(102), tr[i].BuyLimitPrice)
	}
	require.Equal(t, BookView{
		Bids: []LevelView{{Price: 102, Qty: 2}},
		Asks: []LevelView{{Price: 104, Qty: 1}},
	}, e.book.View(5))
	requireBookConsistent(t, e.book)
}

// TestCancelEmitsEvent: cancelling a partly filled order emits CancelledEvent after the trade, with the
// remaining qty and the caller's Reply channel; the engine itself does not answer (the settler will).
// TestCancelEmitsEvent：撤一张部分成交的单，在成交事件之后发 CancelledEvent，带剩余数量和调用方的 Reply；
// 引擎自己不回复（由结算 goroutine 回复）。
func TestCancelEmitsEvent(t *testing.T) {
	reply := make(chan CancelResult, 1)
	evs, e := runEngine(t, nil,
		place(1, 10, Buy, 100, 10),
		place(2, 20, Sell, 100, 3),
		CancelCmd{OrderID: 1, UserID: 10, Reply: reply},
	)
	require.Len(t, evs, 2)
	require.IsType(t, TradeEvent{}, evs[0], "trade first, then cancel: one ordered channel")
	require.Equal(t, CancelledEvent{
		OrderID: 1, UserID: 10, Side: Buy, LimitPrice: 100, RemainingQty: 7, Reason: "user", Reply: reply,
	}, evs[1])
	require.Empty(t, reply, "engine must not answer a successful cancel")
	require.Nil(t, e.book.best(Buy))
	require.Empty(t, e.book.byID)
}

// TestCancelOtherUserNotFound: cancelling someone else's order, or an unknown one, answers ErrNotFound
// directly, emits nothing and leaves the book alone (Review Focus 3: don't reveal it exists).
// TestCancelOtherUserNotFound：撤别人的单或不存在的单，引擎直接回复 ErrNotFound，不发事件、不动订单簿（评审重点 3：不暴露订单存在）。
func TestCancelOtherUserNotFound(t *testing.T) {
	other := make(chan CancelResult, 1)
	unknown := make(chan CancelResult, 1)
	evs, e := runEngine(t, nil,
		place(1, 10, Buy, 100, 10),
		CancelCmd{OrderID: 1, UserID: 99, Reply: other},
		CancelCmd{OrderID: 42, UserID: 10, Reply: unknown},
	)
	require.Empty(t, evs)
	require.ErrorIs(t, (<-other).Err, ErrNotFound)
	require.ErrorIs(t, (<-unknown).Err, ErrNotFound)
	require.Equal(t, []LevelView{{Price: 100, Qty: 10}}, e.book.View(5).Bids)
}

// TestSelfTradeCancelsTaker: when the best maker belongs to the taker's own user, the taker's remainder
// is cancelled (Reason "self_trade", Reply nil) and nothing rests; earlier fills against other users stand.
// TestSelfTradeCancelsTaker：最优 maker 属于 taker 同一个用户时，taker 剩余部分被撤（原因 self_trade，Reply 为 nil），
// 不挂单；之前和别的用户的成交照常有效。
func TestSelfTradeCancelsTaker(t *testing.T) {
	evs, e := runEngine(t, nil,
		place(1, 20, Sell, 100, 3), // another user, fills first 别的用户，先成交
		place(2, 10, Sell, 100, 5), // same user as the taker 和 taker 同一用户
		place(3, 30, Sell, 101, 5),
		place(4, 10, Buy, 101, 10),
	)
	require.Len(t, evs, 2)
	tr := evs[0].(TradeEvent)
	require.Equal(t, int64(1), tr.MakerOrderID)
	require.Equal(t, int64(3), tr.Qty)
	require.Equal(t, CancelledEvent{
		OrderID: 4, UserID: 10, Side: Buy, LimitPrice: 101, RemainingQty: 7, Reason: "self_trade", Reply: nil,
	}, evs[1])
	_, rested := e.book.byID[4]
	require.False(t, rested, "taker remainder must not rest")
	require.Equal(t, []LevelView{{Price: 100, Qty: 5}, {Price: 101, Qty: 5}}, e.book.View(5).Asks)
	require.Empty(t, e.book.View(5).Bids)
}

// randomCmds builds n random commands from a seed: mostly places around a mid price, some cancels
// (sometimes by the wrong user), IDs mostly increasing with the odd late smaller ID. Few users, so
// self-trades happen. Each call returns fresh Reply channels.
// randomCmds 用种子生成 n 条随机命令：多数是围绕中间价的下单，一部分撤单（有时是错的用户），订单号大体递增、偶尔有晚到的小号。
// 用户很少，所以会出现自成交。每次调用都新建 Reply 通道。
func randomCmds(seed uint64, n int) (cmds []any, qty map[int64]int64) {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	qty = make(map[int64]int64)
	var ids []int64
	owner := make(map[int64]int64)
	nextID, pending := int64(1), int64(0)
	for len(cmds) < n {
		if len(ids) > 0 && r.IntN(10) < 3 {
			id := ids[r.IntN(len(ids))]
			user := owner[id]
			if r.IntN(10) == 0 {
				user = 99 // wrong user → ErrNotFound 错的用户
			}
			cmds = append(cmds, CancelCmd{OrderID: id, UserID: user, Reply: make(chan CancelResult, 1)})
			continue
		}
		var id int64
		switch {
		case pending != 0: // the held-back smaller ID arrives late 之前留下的小号晚到
			id, pending = pending, 0
		case r.IntN(20) == 0: // take the bigger of two IDs now, hold back the smaller 先用两个号里大的，留下小的
			id, pending = nextID+1, nextID
			nextID += 2
		default:
			id = nextID
			nextID++
		}
		side := Buy
		if r.IntN(2) == 0 {
			side = Sell
		}
		o := Order{
			ID: id, UserID: int64(1 + r.IntN(5)), Side: side,
			Price: 1000 + int64(r.IntN(21)-10), Remaining: int64(1 + r.IntN(10)),
		}
		qty[id] = o.Remaining
		owner[id] = o.UserID
		ids = append(ids, id)
		cmds = append(cmds, PlaceCmd{Order: o})
	}
	return cmds, qty
}

// withoutReplies blanks Reply so events from two runs (with different channels) can be compared.
// withoutReplies 把 Reply 清空，两次运行（通道不同）的事件才能比较。
func withoutReplies(evs []Event) []Event {
	out := make([]Event, len(evs))
	for i, ev := range evs {
		if c, ok := ev.(CancelledEvent); ok {
			c.Reply = nil
			ev = c
		}
		out[i] = ev
	}
	return out
}

// TestDeterminism: the same 500 commands with the same trade-ID function give exactly the same events.
// TestDeterminism：同样的 500 条命令、同样的成交号函数，产生完全一样的事件。
func TestDeterminism(t *testing.T) {
	cmdsA, _ := randomCmds(7, 500)
	cmdsB, _ := randomCmds(7, 500)
	evsA, _ := runEngine(t, nil, cmdsA...)
	evsB, _ := runEngine(t, nil, cmdsB...)
	require.NotEmpty(t, trades(evsA), "the random stream should produce trades")
	require.Equal(t, withoutReplies(evsA), withoutReplies(evsB))
}

// TestPropertyNeverCrossed: 10,000 random commands. After each one the book is not crossed
// (best bid < best ask). At the end every order's qty is fully accounted for:
// traded + cancelled + still resting == original qty, so nothing is over-filled.
// TestPropertyNeverCrossed：10,000 条随机命令。每条之后订单簿都不交叉（最高买价 < 最低卖价）。
// 最后每张单的数量都对得上：已成交 + 已撤 + 仍挂着 == 原始数量，所以不会超额成交。
func TestPropertyNeverCrossed(t *testing.T) {
	cmds, qty := randomCmds(42, 10_000)
	e := New(counter(), 16, 16)
	done := make(chan struct{})
	go func() { e.Run(context.Background()); close(done) }()
	var events []Event
	collected := make(chan struct{})
	go func() {
		for ev := range e.Events() {
			events = append(events, ev)
		}
		close(collected)
	}()

	snap := make(chan BookView, 1)
	for i, c := range cmds {
		e.Commands() <- c
		// The engine handles commands in order, so this snapshot reflects every command so far.
		// 引擎按顺序处理命令，所以这个快照反映了之前所有命令的结果。
		e.Commands() <- SnapshotCmd{Depth: 1, Reply: snap}
		v := <-snap
		if len(v.Bids) > 0 && len(v.Asks) > 0 {
			require.Less(t, v.Bids[0].Price, v.Asks[0].Price, "crossed after command %d", i)
		}
	}
	close(e.Commands())
	<-done
	<-collected

	accounted := make(map[int64]int64)
	cancelled := make(map[int64]int)
	selfTrades := 0
	for _, ev := range events {
		switch ev := ev.(type) {
		case TradeEvent:
			require.Positive(t, ev.Qty)
			accounted[ev.BuyOrderID] += ev.Qty
			accounted[ev.SellOrderID] += ev.Qty
		case CancelledEvent:
			cancelled[ev.OrderID]++
			accounted[ev.OrderID] += ev.RemainingQty
			if ev.Reason == "self_trade" {
				selfTrades++
			}
		}
	}
	for id, o := range e.book.byID {
		accounted[id] += o.Remaining
	}
	for id, q := range qty {
		require.Equal(t, q, accounted[id], "order %d: traded+cancelled+resting must equal its qty", id)
		require.LessOrEqual(t, cancelled[id], 1, "order %d cancelled twice", id)
	}
	require.NotEmpty(t, cancelled, "the random stream should cancel something")
	require.Positive(t, selfTrades, "the random stream should hit self-trade prevention")
	requireBookConsistent(t, e.book)
}

// TestLoadDoesNotMatch: recovery rests orders as they are, even ones that would cross; no events.
// TestLoadDoesNotMatch：恢复时原样挂单，就算会交叉也不撮合，不发事件。
func TestLoadDoesNotMatch(t *testing.T) {
	load := []Order{
		{ID: 2, UserID: 10, Side: Buy, Price: 105, Remaining: 3},
		{ID: 1, UserID: 20, Side: Sell, Price: 100, Remaining: 4},
		{ID: 3, UserID: 30, Side: Buy, Price: 105, Remaining: 1},
	}
	evs, e := runEngine(t, load)
	require.Empty(t, evs)
	require.Equal(t, BookView{
		Bids: []LevelView{{Price: 105, Qty: 4}},
		Asks: []LevelView{{Price: 100, Qty: 4}},
	}, e.book.View(5))
	require.Equal(t, []int64{2, 3}, orderIDs(e.book.Bids[0]))

	// Load copies the orders: changing the caller's slice later must not change the book.
	// Load 会复制订单：之后改调用方的切片不能影响订单簿。
	load[0].Remaining = 999
	require.Equal(t, int64(3), e.book.byID[2].Remaining)
}

// TestTrySubmitFullReturnsFalse: with nobody reading, the command buffer fills and TrySubmit returns
// false instead of blocking (the API turns that into 503 BUSY).
// TestTrySubmitFullReturnsFalse：没人读时命令缓冲会满，TrySubmit 返回 false 而不是阻塞（接口把它变成 503 BUSY）。
func TestTrySubmitFullReturnsFalse(t *testing.T) {
	e := New(counter(), 2, 2)
	require.True(t, e.TrySubmit(place(1, 10, Buy, 100, 1)))
	require.True(t, e.TrySubmit(place(2, 10, Buy, 100, 1)))
	require.False(t, e.TrySubmit(place(3, 10, Buy, 100, 1)))
}

// TestRunStopsOnContextCancel: Run returns when its context is cancelled and then closes Events,
// so the settler's range loop ends.
// TestRunStopsOnContextCancel：上下文取消时 Run 返回并关闭 Events，结算 goroutine 的 range 循环随之结束。
func TestRunStopsOnContextCancel(t *testing.T) {
	e := New(counter(), 1, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	_, open := <-e.Events()
	require.False(t, open, "Events must be closed")
}

// BenchmarkPlace measures place throughput with random limit orders around a mid price
// (BTC-USDT units: tick 10_000, lot 10_000). "book" calls the matcher directly; "channels" goes through
// Commands() and Events() like the real exchange does.
// BenchmarkPlace 用围绕中间价的随机限价单测下单吞吐（BTC-USDT 单位：tick 10_000、lot 10_000）。
// "book" 直接调撮合函数；"channels" 像真实交易所一样经过 Commands() 和 Events()。
func BenchmarkPlace(b *testing.B) {
	const mid = 60_000_000_000 // 60,000 USDT in micro-USDT 六万 USDT（微 USDT）
	r := rand.New(rand.NewPCG(1, 2))
	tmpl := make([]Order, 1<<16)
	for i := range tmpl {
		side := Buy
		if r.IntN(2) == 0 {
			side = Sell
		}
		tmpl[i] = Order{
			UserID: int64(1 + r.IntN(1000)), Side: side,
			Price:     mid + int64(r.IntN(201)-100)*10_000,
			Remaining: int64(1+r.IntN(100)) * 10_000,
		}
	}

	b.Run("book", func(b *testing.B) {
		e := New(counter(), 1, 1)
		// Drain events on a side goroutine so emit never blocks the measured loop.
		// 另起 goroutine 读事件，emit 就不会卡住被测循环。
		go func() {
			for range e.Events() {
			}
		}()
		ctx := context.Background()
		var id int64
		for b.Loop() {
			o := tmpl[id&(1<<16-1)]
			id++
			o.ID = id
			e.handle(ctx, PlaceCmd{Order: o})
		}
		b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "orders/s")
		close(e.events)
	})

	b.Run("channels", func(b *testing.B) {
		e := New(counter(), 4096, 4096)
		go e.Run(context.Background())
		drained := make(chan struct{})
		go func() {
			for range e.Events() {
			}
			close(drained)
		}()
		var id int64
		for b.Loop() {
			o := tmpl[id&(1<<16-1)]
			id++
			o.ID = id
			e.Commands() <- PlaceCmd{Order: o}
		}
		close(e.Commands())
		<-drained
		b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "orders/s")
	})
}
