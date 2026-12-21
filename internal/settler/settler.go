// Package settler applies the matching engine's events to the ledger, one at a time, in the exact
// order the engine produced them (TECH-SPEC §1, §6.2, §8). It is the only reader of engine.Events().
//
// Package settler 把撮合引擎的事件逐个写进账本，顺序和引擎产生的顺序完全一致（技术方案 §1、§6.2、§8）。
// 它是 engine.Events() 唯一的读者。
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
}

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
			if !applyWithRetry(ctx, ev, l, backoff) {
				return // ctx cancelled while retrying ctx 在重试期间被取消
			}
		}
	}
}

// applyWithRetry applies one event, retrying until success. It returns false only if ctx ended first.
// applyWithRetry 执行一个事件，失败就重试直到成功。只有 ctx 先结束时才返回 false。
func applyWithRetry(ctx context.Context, ev engine.Event, l Ledger, backoff func(int) time.Duration) bool {
	for attempt := 1; ; attempt++ {
		err := apply(ctx, ev, l)
		if err == nil {
			// Success: now, and only now, answer a waiting cancel. 成功了，此时（也只有此时）回复等待中的撤单。
			if c, ok := ev.(engine.CancelledEvent); ok && c.Reply != nil {
				c.Reply <- engine.CancelResult{}
			}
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
		return l.SettleTrade(ctx, ledger.Trade{
			ID: e.TradeID, BuyOrderID: e.BuyOrderID, SellOrderID: e.SellOrderID,
			BuyerUserID: e.BuyerUserID, SellerUserID: e.SellerUserID,
			MakerOrderID: e.MakerOrderID, TakerOrderID: e.TakerOrderID,
			BuyLimitPrice: e.BuyLimitPrice, Price: e.Price, Qty: e.Qty,
		})
	case engine.CancelledEvent:
		return l.ReleaseHold(ctx, ledger.Release{
			OrderID: e.OrderID, UserID: e.UserID, Side: e.Side.String(),
			LimitPrice: e.LimitPrice, RemainingQty: e.RemainingQty, Reason: e.Reason,
		})
	default:
		// Only the engine sends events, so another type is a bug. Returning an error (not panicking)
		// keeps it visible in the log as SETTLER_STUCK without crashing the exchange.
		// 只有引擎会发事件，出现别的类型就是 bug。返回错误而不是 panic：日志里会以 SETTLER_STUCK 出现，交易所不会崩。
		return fmt.Errorf("unknown event type %T", ev)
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
