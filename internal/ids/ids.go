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

// NewEventID returns a 26-character random ID (Crockford base32) for outbox events.
// NewEventID 返回 26 位随机字符串（Crockford base32），用作 outbox 事件 ID。
func NewEventID() string {
	return rand.Text() // Go 1.24+: 26 chars of base32 from the OS's secure random source 来自系统安全随机源
}
