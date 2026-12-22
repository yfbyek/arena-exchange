package api

import (
	"context"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
)

// Rate limiting (TECH-SPEC §7.4): a token bucket per key. Each key (a user, or a client IP) owns a bucket
// that holds at most Burst tokens and refills at Rate tokens per second. A request takes one token; an empty
// bucket means 429 RATE_LIMITED. So a client may send Burst requests at once, then Rate per second for ever.
// We wrote the bucket ourselves (~30 lines) instead of using golang.org/x/time/rate: no new dependency, the
// clock can be injected for tests, and the refill and "seconds until the next token" (Retry-After) are plain
// arithmetic you can read here.
// 限流（技术方案 §7.4）：每个键一个令牌桶。每个键（一个用户，或一个客户端 IP）有一个桶，最多装 Burst 个令牌，每秒补 Rate 个。
// 每个请求拿走一个令牌；桶空了就回 429 RATE_LIMITED。所以客户端可以一下子发 Burst 个请求，之后一直每秒 Rate 个。
// 桶是自己写的（约 30 行），没有用 golang.org/x/time/rate：不加依赖，测试可以注入时钟，补令牌和「还要几秒才有下一个令牌」
// （Retry-After）都是这里看得见的普通算术。

// RateLimit is one bucket's shape: Burst tokens at most, refilled at Rate tokens per second.
// RateLimit 是一个桶的规格：最多 Burst 个令牌，每秒补 Rate 个。
type RateLimit struct {
	Rate  float64 // tokens added per second (> 0) 每秒补多少令牌（> 0）
	Burst int     // bucket size = how many requests may arrive at once (≥ 1) 桶的大小 = 一次最多来多少请求（≥ 1）
}

// Defaults (TECH-SPEC §7.4). Orders: a person clicking, or a bot quoting a few orders a second, never notices
// 20/s with bursts of 40; a script hammering the API does. Register: 5 per minute per client IP, because each
// call creates a user row and a hashed key, and nobody needs more accounts than that.
// 默认值（技术方案 §7.4）。下单：手动点击、或每秒挂几张单的机器人都碰不到每秒 20、突发 40；狂刷接口的脚本才会碰到。
// 注册：每个客户端 IP 每分钟 5 次，因为每次都会建用户行和哈希密钥，正常人不需要更多账号。
var (
	DefaultOrderLimit    = RateLimit{Rate: 20, Burst: 40}
	DefaultRegisterLimit = RateLimit{Rate: 5.0 / 60, Burst: 5}
)

// Memory bounds of one Limiter. A bucket unused for limiterIdle is deleted by the janitor; at most
// limiterMaxKeys buckets exist at once (an attacker can make up user IDs or come from many IPs).
// 一个 Limiter 的内存上限。闲置 limiterIdle 的桶由清理 goroutine 删除；同时最多 limiterMaxKeys 个桶（攻击者可以换很多 IP）。
const (
	limiterIdle     = 10 * time.Minute
	limiterMaxKeys  = 100_000 // ~100 bytes each → ~10 MB at most 每个约 100 字节 → 最多约 10 MB
	janitorInterval = time.Minute
)

// bucket is one key's state. tokens is a float because refill adds fractions (20/s → 0.02 per ms).
// No mutex here: the Limiter's mutex guards every bucket.
// bucket 是一个键的状态。tokens 是浮点数，因为补充的是零点几个（每秒 20 个 → 每毫秒 0.02 个）。这里不加锁：Limiter 的锁保护所有桶。
type bucket struct {
	tokens float64   // tokens left after the last refill 上次补充后剩下的令牌
	last   time.Time // when tokens was last brought up to date 上次更新 tokens 的时间
}

// Limiter is a set of token buckets, one per key, behind one mutex. One mutex is enough: Allow does a map
// lookup and a few float operations (well under a microsecond), far less than the DB transaction behind it.
// Build it with NewLimiter; run Run in its own goroutine to evict idle buckets.
// Limiter 是一组令牌桶（每个键一个），由一把锁保护。一把锁就够：Allow 只做一次 map 查找和几次浮点运算（远不到一微秒），
// 比后面的数据库事务轻得多。用 NewLimiter 创建；在单独的 goroutine 里跑 Run 来清理闲置的桶。
type Limiter struct {
	mu      sync.Mutex
	cfg     RateLimit
	now     func() time.Time // injectable clock for tests 测试可以注入的时钟
	idle    time.Duration    // a bucket unused this long is deleted 闲置这么久的桶会被删掉
	maxKeys int              // at most this many buckets 最多这么多个桶
	buckets map[string]*bucket
	full    bool // the map is full; logged once until there is room again 桶已满；只记一次日志，直到又有空位
}

// NewLimiter builds a Limiter. now == nil means time.Now. The idle time is limiterIdle, or longer if the
// bucket takes longer than that to refill: deleting a bucket gives the key a FULL new one, so we may only
// delete buckets that would be full by now anyway — otherwise eviction would be a free refill.
// NewLimiter 创建一个 Limiter。now 为 nil 时用 time.Now。闲置时间是 limiterIdle，如果桶补满需要更久就用更久：
// 删掉一个桶等于给这个键一个**满的**新桶，所以只能删那些反正已经补满的桶——否则清理就成了白送令牌。
func NewLimiter(cfg RateLimit, now func() time.Time) *Limiter {
	if cfg.Rate <= 0 || cfg.Burst < 1 {
		panic("api.NewLimiter: Rate must be > 0 and Burst ≥ 1") // a programming error, caught at startup 编程错误，启动时就暴露
	}
	if now == nil {
		now = time.Now
	}
	refill := time.Duration(float64(cfg.Burst) / cfg.Rate * float64(time.Second)) // empty → full 从空到满
	return &Limiter{
		cfg: cfg, now: now, idle: max(limiterIdle, refill), maxKeys: limiterMaxKeys,
		buckets: map[string]*bucket{},
	}
}

// Allow takes one token from key's bucket. It never blocks: when the bucket is empty it returns false and
// how long until the next token, so the handler can answer 429 at once with Retry-After. (That is "Allow"
// in x/time/rate terms; "Wait" would park the request until a token arrives, which keeps a spammer's
// connections and goroutines alive on our server — the opposite of what we want.)
// Allow 从 key 的桶里拿一个令牌。它从不阻塞：桶空时返回 false 和「还要多久才有下一个令牌」，处理函数立刻回 429 并带上
// Retry-After。（这就是 x/time/rate 里的 Allow；Wait 会让请求一直等到有令牌，刷接口的人的连接和 goroutine 就一直占着我们的服务器——正好相反。）
func (l *Limiter) Allow(key string) (ok bool, retryAfter time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= l.maxKeys {
			// Fail closed: under a flood of new keys we refuse new keys rather than grow without bound.
			// Known keys keep working. The janitor frees room within a minute.
			// 收紧：大量新键涌来时，宁可拒绝新键也不让内存无限增长。已有的键照常工作。清理 goroutine 一分钟内会腾出空位。
			if !l.full {
				l.full = true
				slog.Warn("rate limiter full: new clients are limited until idle entries expire", "max_keys", l.maxKeys)
			}
			return false, janitorInterval
		}
		b = &bucket{tokens: float64(l.cfg.Burst), last: now} // a new key starts with a full bucket 新键从满桶开始
		l.buckets[key] = b
	}

	// Refill for the time since the last call, capped at Burst. 按距上次调用的时间补令牌，最多补到 Burst。
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 { // a clock that steps back adds nothing 时钟回拨时不补
		b.tokens = math.Min(float64(l.cfg.Burst), b.tokens+elapsed*l.cfg.Rate)
		b.last = now
	}
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	// Missing (1 − tokens) tokens, arriving at Rate per second. 还差 (1 − tokens) 个令牌，每秒来 Rate 个。
	return false, time.Duration((1 - b.tokens) / l.cfg.Rate * float64(time.Second))
}

// evictIdle deletes buckets unused for l.idle (by then they are full, so nothing is lost).
// evictIdle 删掉闲置超过 l.idle 的桶（那时它们已经补满，所以不会丢任何信息）。
func (l *Limiter) evictIdle() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, b := range l.buckets { // deleting during range is allowed in Go 在 range 里删除是合法的
		if now.Sub(b.last) >= l.idle {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) < l.maxKeys {
		l.full = false
	}
}

// Run is the janitor: it calls evictIdle every minute until ctx is cancelled (main stops it on shutdown).
// Run 是清理 goroutine：每分钟调用一次 evictIdle，直到 ctx 被取消（main 在关闭时停掉它）。
func (l *Limiter) Run(ctx context.Context) {
	t := time.NewTicker(janitorInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.evictIdle()
		}
	}
}

// size is how many buckets exist (tests). size 返回现有桶的数量（测试用）。
func (l *Limiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// writeRateLimited answers 429 RATE_LIMITED with Retry-After in whole seconds, rounded UP and at least 1
// (HTTP's Retry-After has no fractions, and "0" would invite an immediate retry that fails again).
// writeRateLimited 回 429 RATE_LIMITED，Retry-After 用整秒，向上取整且至少 1（HTTP 的 Retry-After 没有小数，"0" 会招来马上重试又失败）。
func writeRateLimited(c *app.RequestContext, retryAfter time.Duration) {
	secs := max(1, int(math.Ceil(retryAfter.Seconds())))
	c.Header("Retry-After", strconv.Itoa(secs))
	writeError(c, http.StatusTooManyRequests, "RATE_LIMITED", "too many requests, retry after "+strconv.Itoa(secs)+" s")
}

// RateLimitUser limits per authenticated user, so it must come AFTER RequireUser (it reads "user_id").
// Keyed by user ID, not by API key string: one bucket per account whatever key text is sent, and a made-up
// key never gets this far (RequireUser answers 401 first). It runs before the handler, so a limited request
// does no idempotency lookup, no hold and no DB write; only the auth lookup has run.
// RateLimitUser 按已登录用户限流，所以必须放在 RequireUser **之后**（它读 "user_id"）。按用户 ID 而不是 API key 字符串分桶：
// 一个账号一个桶；编造的密钥根本到不了这里（RequireUser 先回 401）。它在处理函数之前执行，所以被限流的请求不查幂等键、
// 不冻结资金、不写库；只有鉴权查询已经跑过。
func RateLimitUser(l *Limiter) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		key := strconv.FormatInt(c.GetInt64(ctxUserID), 10)
		if ok, wait := l.Allow(key); !ok {
			writeRateLimited(c, wait)
			return
		}
		c.Next(ctx)
	}
}

// RateLimitIP limits per TCP peer IP, for routes without a user (register). It uses the same classify as
// the stream cap (proxies.go): X-Forwarded-For is never read, a trusted proxy is exempt (it carries many
// users, so limiting it would limit everyone behind it), and an unparsable peer shares one limited bucket.
// RateLimitIP 按 TCP 对端 IP 限流，用于没有用户的路由（注册）。和推送限制用同一个 classify（proxies.go）：从不读 X-Forwarded-For，
// 受信任的代理豁免（它带着很多用户，限它就是限它后面的所有人），解析不了的对端共用一个受限的桶。
func RateLimitIP(l *Limiter, trusted TrustedProxies) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		client := trusted.classify(remoteIP(c))
		if !client.exempt {
			if ok, wait := l.Allow(client.ip); !ok {
				writeRateLimited(c, wait)
				return
			}
		}
		c.Next(ctx)
	}
}
