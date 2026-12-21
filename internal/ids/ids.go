// Package ids makes IDs without external dependencies.
// Package ids 生成 ID，不依赖第三方库。
package ids

import (
	"crypto/rand"
	"sync"
	"time"
)

var (
	mu     sync.Mutex
	lastMs int64
	seq    int64
)

// NewID returns a time-ordered int64 ID: (milliseconds since 2026-01-01) << 12 | sequence.
// Later calls always return larger IDs within this process, so an order ID doubles as its
// time priority in the matching engine (TECH-SPEC §5.1). Up to 4,096 IDs per millisecond;
// if a millisecond fills up we borrow the next one. Safe for concurrent use.
//
// NewID 返回按时间递增的 int64 ID：（自 2026-01-01 起的毫秒数）<< 12 | 序号。
// 同一进程里后取的 ID 一定更大，所以订单号就能当撮合引擎里的时间优先级（技术方案 §5.1）。
// 每毫秒最多 4,096 个，用完就借下一毫秒。可以并发调用。
func NewID() int64 {
	const epochMs = 1767225600000 // 2026-01-01T00:00:00Z
	mu.Lock()
	defer mu.Unlock()
	now := time.Now().UnixMilli() - epochMs
	if now <= lastMs { // same millisecond, or the clock went backwards: keep counting 同一毫秒或时钟回拨：继续计数
		seq++
		if seq >= 1<<12 {
			lastMs++
			seq = 0
		}
	} else {
		lastMs, seq = now, 0
	}
	return lastMs<<12 | seq
}

// EnsureAbove makes every later NewID return a value greater than id. Call it once at startup
// with the largest id already stored (ledger.MaxID): NewID only remembers ids inside this process,
// so after a restart a clock that went backwards — or a previous run that borrowed future
// milliseconds — could hand out an id that already exists, or one that sorts before older orders
// and breaks time priority. If id is already below what NewID would return next, nothing changes.
//
// EnsureAbove 让之后所有 NewID 的返回值都大于 id。启动时用库里已有的最大 id（ledger.MaxID）调用一次：
// NewID 只记得本进程里发过的 id，重启后如果时钟回拨，或者上次运行借用了未来的毫秒，就可能发出已存在的 id，
// 或者比旧订单还小、破坏时间优先级的 id。如果 id 本来就比下一个 NewID 小，则什么都不改。
func EnsureAbove(id int64) {
	mu.Lock()
	defer mu.Unlock()
	if id < lastMs<<12|seq {
		return // already ahead 已经比它大了
	}
	// Pretend id was the last one we issued: the next NewID either increments its sequence (same or
	// earlier millisecond on the clock) or starts a later millisecond — both are > id.
	// 假装 id 就是我们刚发出的最后一个：下一个 NewID 要么在它的序号上加一（时钟还在同一或更早的毫秒），
	// 要么进入更晚的毫秒，两种情况都大于 id。
	lastMs, seq = id>>12, id&(1<<12-1)
}

// NewEventID returns a 26-character random ID (Crockford base32) for outbox events.
// NewEventID 返回 26 位随机字符串（Crockford base32），用作 outbox 事件 ID。
func NewEventID() string {
	return rand.Text() // Go 1.24+: 26 chars of base32 from the OS's secure random source 来自系统安全随机源
}
