// Package settler applies the matching engine's events to the ledger in the exact order the engine
// produced them (TECH-SPEC §1, §6.2, §6.4, §8). It is the only reader of engine.Events(). When events
// queue up it settles up to MaxBatch of them in one transaction (group commit); otherwise one at a time.
//
// Package settler 把撮合引擎的事件写进账本，顺序和引擎产生的顺序完全一致（技术方案 §1、§6.2、§6.4、§8）。
// 它是 engine.Events() 唯一的读者。事件排队时，一个事务结算最多 MaxBatch 个（组提交）；不排队时一次一个。
package settler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/yfbyek/arena-exchange/internal/engine"
	"github.com/yfbyek/arena-exchange/internal/ledger"
)

// Ledger is the part of *ledger.Ledger the settler needs. An interface (not the concrete type) lets
// tests pass a fake that fails on purpose, without a database.
// Ledger 是结算需要的 *ledger.Ledger 的那部分方法。用接口而不是具体类型，测试就能传一个故意失败的假账本，不用数据库。
type Ledger interface {
	SettleTrade(ctx context.Context, t ledger.Trade) error
	ReleaseHold(ctx context.Context, r ledger.Release) error
	SettleBatch(ctx context.Context, ops []ledger.BatchOp) error
}

// MaxBatch is the most events settled in one transaction. Bigger batches share one commit among
// more events, but every row a batch touches stays locked until its commit, so a PlaceOrder on one of
// those accounts waits for the whole batch (about 1 s for a full batch under the k6 load). 256 beat 64
// in measured runs: fewer, bigger batches pay the per-batch lock waits less often (TECH-SPEC §6.4).
// MaxBatch 是一个事务最多结算的事件数。批次越大，越多事件分摊一次提交；但批次碰过的行要到提交才放锁，
// 这些账户上的下单要等整批做完（k6 负载下一个满批约 1 秒）。实测 256 比 64 好：批次少而大，每批的锁等待付得少（技术方案 §6.4）。
const MaxBatch = 256

// maxBackoff caps the wait between two attempts, so a recovered database is picked up within 5s.
// maxBackoff 是两次重试之间等待的上限，数据库恢复后最多 5 秒就能继续。
const maxBackoff = 5 * time.Second

// stuckAttempt is the attempt from which every failure is logged at ERROR as SETTLER_STUCK. By then
// the error is almost certainly not a blip but a bug or a long outage, and a human must look.
// stuckAttempt：从这一次起，每次失败都以 ERROR 级别记 SETTLER_STUCK。到这时基本不是抖动，而是 bug 或长时间故障，需要人看。
const stuckAttempt = 10

// DefaultBackoff doubles from 100ms (100ms, 200ms, 400ms, …) and stops growing at 5s.
// attempt starts at 1 (the wait after the first failure).
// DefaultBackoff 从 100ms 开始翻倍（100ms、200ms、400ms……），到 5 秒不再增长。attempt 从 1 开始（第一次失败后的等待）。
func DefaultBackoff(attempt int) time.Duration {
	if attempt > 6 { // 100ms << 6 = 6.4s, already above the cap; also avoids shift overflow 已超上限，也避免移位溢出
		return maxBackoff
	}
	return min(100*time.Millisecond<<(attempt-1), maxBackoff)
}

// capped applies maxBackoff to whatever backoff returns, so a bad backoff function can't stall the
// settler for an hour. capped 给退避函数的结果套上上限，写错的退避函数也不会让结算卡一小时。
func capped(backoff func(int) time.Duration, attempt int) time.Duration {
	return min(backoff(attempt), maxBackoff)
}

// Run reads events until the channel is closed (engine stopped) or ctx is cancelled, and applies each
// one to the ledger: TradeEvent → SettleTrade, CancelledEvent → ReleaseHold.
//
// Batching (TECH-SPEC §6.4): Run waits for one event, then also takes whatever is ALREADY queued, up to
// MaxBatch, without waiting (drain). One event → the single path below, exactly as before. Several →
// one SettleBatch transaction (see applyBatch). No timer is involved: Run never holds an event back to
// wait for company, so batching adds no delay and cannot reorder anything.
//
// Never skip, never reorder: if the ledger call fails, Run waits backoff(attempt) (capped at 5s) and
// retries the SAME event until it succeeds or ctx is done. Skipping would lose money — e.g. a cancel
// applied before an earlier trade would release funds that trade still needs. Retrying is safe because
// both ledger calls are idempotent (keys trade:<id> and release:<order_id>).
// From attempt 10 on, every failure is logged at ERROR with SETTLER_STUCK, the event and the error:
// a guard error from the ledger means a bug, and recon will flag the stuck hold too.
//
// For a CancelledEvent with a non-nil Reply, CancelResult{} is sent exactly once, after ReleaseHold
// succeeded — so the API only says "cancelled" once the money is really back. Reply has buffer 1
// (TECH-SPEC §5.2), so the send never blocks even if the API already gave up waiting.
//
// Run 读取事件，直到通道关闭（引擎已停）或 ctx 取消，并把每个事件写进账本：TradeEvent → SettleTrade，CancelledEvent → ReleaseHold。
// 批量（技术方案 §6.4）：Run 等到一个事件后，再不等待地把通道里**已经**排着的事件一起取走，最多 MaxBatch 个（drain）。
// 只有一个 → 走下面的单个路径，和以前完全一样；多个 → 一个 SettleBatch 事务（见 applyBatch）。不用定时器：
// Run 从不为了凑批而扣住事件，所以批量不增加延迟，也不可能打乱顺序。
// 绝不跳过、绝不乱序：账本调用失败就等 backoff(attempt)（上限 5 秒）后重试**同一个**事件，直到成功或 ctx 结束。
// 跳过会丢钱，比如撤单比前面的成交先执行，就会把那笔成交还要用的钱解冻掉。重试是安全的，因为两个账本操作都幂等
// （键 trade:<id> 和 release:<订单号>）。从第 10 次起每次失败都以 ERROR 级别记 SETTLER_STUCK、事件和错误：
// 账本的防护性错误意味着有 bug，对账也会发现那笔卡住的冻结。
// 对带 Reply 的 CancelledEvent，在解冻成功后只发一次 CancelResult{}，所以接口只在钱真正退回后才说「已撤」。
// Reply 缓冲为 1（技术方案 §5.2），即使接口已经不等了，发送也不会阻塞。
func Run(ctx context.Context, events <-chan engine.Event, l Ledger, backoff func(attempt int) time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return // engine closed the channel and it is drained 引擎关闭了通道且已读完
			}
			if !applyBatch(ctx, drain(events, ev), l, backoff) {
				return // ctx cancelled while applying ctx 在执行期间被取消
			}
		}
	}
}

// drain returns first plus every event already waiting in the channel, in channel order, at most
// MaxBatch in total. It never blocks: the select's default case fires as soon as nothing is queued.
// A closed channel also ends the batch; Run's next receive then sees it closed and returns.
// drain 返回 first 加上通道里已经在等的所有事件，按通道顺序，总数最多 MaxBatch。它从不阻塞：
// 一旦没有排队的事件，select 的 default 分支立刻执行。通道关闭也结束本批；Run 下一次接收会看到关闭并返回。
func drain(events <-chan engine.Event, first engine.Event) []engine.Event {
	batch := []engine.Event{first}
	for len(batch) < MaxBatch {
		select {
		case ev, ok := <-events:
			if !ok {
				return batch
			}
			batch = append(batch, ev)
		default: // nothing queued right now: settle what we have 现在没有排队的：先结算手上的
			return batch
		}
	}
	return batch
}

// applyBatch settles a drained batch and returns false only if ctx ended first.
//
//   - One event: applyWithRetry, the old one-event-per-transaction path, unchanged.
//   - Several: ONE SettleBatch transaction. After it commits, every CancelledEvent's Reply is answered,
//     in order — never before the commit, so the API only says "cancelled" once the money is back.
//   - If SettleBatch fails for any reason (a bad event, a database error, an unknown event type), the
//     whole batch has rolled back and nothing was answered. We then apply the same events one per
//     transaction with applyWithRetry: the good ones before the bad one commit, and the bad one gets
//     today's exact handling — retried with backoff, never skipped, SETTLER_STUCK from attempt 10 —
//     with the events after it waiting behind it. So one bad event can't lose or reorder the others.
//
// applyBatch 结算一个取出来的批次；只有 ctx 先结束时才返回 false。
//   - 一个事件：applyWithRetry，原来一个事件一个事务的路径，没有变化。
//   - 多个：**一个** SettleBatch 事务。提交之后按顺序回复每个 CancelledEvent 的 Reply，绝不在提交之前，
//     所以接口只在钱真正退回后才说「已撤」。
//   - SettleBatch 不管因为什么失败（坏事件、数据库错误、未知事件类型），整批都已回滚，也没回复任何人。
//     这时把同样的事件改成一个事件一个事务，用 applyWithRetry 执行：坏事件之前的正常提交，坏事件得到
//     和现在完全一样的处理（退避重试、绝不跳过、第 10 次起记 SETTLER_STUCK），它后面的事件排在它后面等。
//     所以一个坏事件不会让别的事件丢失或乱序。
func applyBatch(ctx context.Context, batch []engine.Event, l Ledger, backoff func(int) time.Duration) bool {
	if len(batch) == 1 {
		return applyWithRetry(ctx, batch[0], l, backoff)
	}
	err := settleBatch(ctx, batch, l)
	if err == nil {
		for _, ev := range batch {
			reply(ev) // after the commit, in event order 提交之后，按事件顺序
		}
		return true
	}
	if ctx.Err() != nil {
		return false // the error is just our own shutdown 错误只是因为我们自己在关闭
	}
	slog.Warn("settler batch failed; applying its events one by one", "size", len(batch), "err", err)
	for _, ev := range batch {
		if !applyWithRetry(ctx, ev, l, backoff) {
			return false
		}
	}
	return true
}

// settleBatch converts the events to ledger ops and runs them in one SettleBatch transaction.
// settleBatch 把事件转成账本 op，在一个 SettleBatch 事务里执行。
func settleBatch(ctx context.Context, batch []engine.Event, l Ledger) error {
	ops := make([]ledger.BatchOp, 0, len(batch))
	for _, ev := range batch {
		switch e := ev.(type) {
		case engine.TradeEvent:
			t := toTrade(e)
			ops = append(ops, ledger.BatchOp{Trade: &t})
		case engine.CancelledEvent:
			r := toRelease(e)
			ops = append(ops, ledger.BatchOp{Release: &r})
		default:
			return fmt.Errorf("unknown event type %T", ev) // the fallback path reports it 退回单个路径时会报出来
		}
	}
	return l.SettleBatch(ctx, ops)
}

// reply answers a CancelledEvent's waiting API request, if there is one. Call it only after the
// event's release has committed. Reply has buffer 1 (TECH-SPEC §5.2), so this never blocks.
// reply 回复等待撤单结果的接口请求（如果有）。只能在该事件的解冻提交之后调用。Reply 缓冲为 1，不会阻塞。
func reply(ev engine.Event) {
	if c, ok := ev.(engine.CancelledEvent); ok && c.Reply != nil {
		c.Reply <- engine.CancelResult{}
	}
}

// applyWithRetry applies one event, retrying until success. It returns false only if ctx ended first.
// applyWithRetry 执行一个事件，失败就重试直到成功。只有 ctx 先结束时才返回 false。
func applyWithRetry(ctx context.Context, ev engine.Event, l Ledger, backoff func(int) time.Duration) bool {
	for attempt := 1; ; attempt++ {
		err := apply(ctx, ev, l)
		if err == nil {
			// Success: now, and only now, answer a waiting cancel. 成功了，此时（也只有此时）回复等待中的撤单。
			reply(ev)
			return true
		}
		if ctx.Err() != nil {
			return false // the error is just our own shutdown 错误只是因为我们自己在关闭
		}
		if attempt >= stuckAttempt {
			slog.Error("SETTLER_STUCK", "attempt", attempt, "event", describe(ev), "err", err)
		} else {
			slog.Warn("settler retry", "attempt", attempt, "event", describe(ev), "err", err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(capped(backoff, attempt)):
		}
	}
}

// apply maps one engine event to one ledger call. Side becomes "buy"/"sell", the spelling the ledger uses.
// apply 把一个引擎事件映射成一次账本调用。Side 转成账本使用的 "buy"/"sell"。
func apply(ctx context.Context, ev engine.Event, l Ledger) error {
	switch e := ev.(type) {
	case engine.TradeEvent:
		return l.SettleTrade(ctx, toTrade(e))
	case engine.CancelledEvent:
		return l.ReleaseHold(ctx, toRelease(e))
	default:
		// Only the engine sends events, so another type is a bug. Returning an error (not panicking)
		// keeps it visible in the log as SETTLER_STUCK without crashing the exchange.
		// 只有引擎会发事件，出现别的类型就是 bug。返回错误而不是 panic：日志里会以 SETTLER_STUCK 出现，交易所不会崩。
		return fmt.Errorf("unknown event type %T", ev)
	}
}

// toTrade maps a TradeEvent field by field to the ledger's Trade. toTrade 把 TradeEvent 逐字段转成账本的 Trade。
func toTrade(e engine.TradeEvent) ledger.Trade {
	return ledger.Trade{
		ID: e.TradeID, BuyOrderID: e.BuyOrderID, SellOrderID: e.SellOrderID,
		BuyerUserID: e.BuyerUserID, SellerUserID: e.SellerUserID,
		MakerOrderID: e.MakerOrderID, TakerOrderID: e.TakerOrderID,
		BuyLimitPrice: e.BuyLimitPrice, Price: e.Price, Qty: e.Qty,
	}
}

// toRelease maps a CancelledEvent to the ledger's Release (Reply stays with the settler).
// toRelease 把 CancelledEvent 转成账本的 Release（Reply 留在结算 goroutine 手里）。
func toRelease(e engine.CancelledEvent) ledger.Release {
	return ledger.Release{
		OrderID: e.OrderID, UserID: e.UserID, Side: e.Side.String(),
		LimitPrice: e.LimitPrice, RemainingQty: e.RemainingQty, Reason: e.Reason,
	}
}

// describe renders an event for the log without the Reply channel (a channel prints as an address).
// describe 把事件转成日志用的文字，去掉 Reply 通道（通道只会打印成一个地址）。
func describe(ev engine.Event) string {
	switch e := ev.(type) {
	case engine.TradeEvent:
		return fmt.Sprintf("trade %d buy_order=%d sell_order=%d price=%d qty=%d buy_limit=%d",
			e.TradeID, e.BuyOrderID, e.SellOrderID, e.Price, e.Qty, e.BuyLimitPrice)
	case engine.CancelledEvent:
		return fmt.Sprintf("cancel order=%d user=%d side=%s limit=%d remaining=%d reason=%s",
			e.OrderID, e.UserID, e.Side, e.LimitPrice, e.RemainingQty, e.Reason)
	default:
		return fmt.Sprintf("%T", ev)
	}
}
