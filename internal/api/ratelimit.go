package api

import (
	"container/list"
	"context"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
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

// Memory bounds of one Limiter. A bucket unused for limiterIdle is deleted by the janitor, and at most
// limiterMaxKeys buckets exist at once (what happens when the map is full: see bucketFor).
// 一个 Limiter 的内存上限。闲置 limiterIdle 的桶由清理 goroutine 删除；同时最多 limiterMaxKeys 个桶（满了怎么办见 bucketFor）。
const (
	limiterIdle     = 10 * time.Minute
	limiterMaxKeys  = 100_000 // ~150 bytes each → ~15 MB at most 每个约 150 字节 → 最多约 15 MB
	janitorInterval = time.Minute
	fullLogEvery    = time.Minute  // "map full" is logged at most this often 「已满」最多这么久记一次日志
	overflowKey     = "(overflow)" // the shared bucket's name, for tests and logs 共享桶的名字，测试和日志用
)

// bucket is one key's state. tokens is a float because refill adds fractions (20/s → 0.02 per ms).
// No mutex here: the Limiter's mutex guards every bucket.
// bucket 是一个键的状态。tokens 是浮点数，因为补充的是零点几个（每秒 20 个 → 每毫秒 0.02 个）。这里不加锁：Limiter 的锁保护所有桶。
type bucket struct {
	key    string    // so the LRU list can find the map entry to delete 让 LRU 链表能找到要删的 map 项
	tokens float64   // tokens left after the last refill 上次补充后剩下的令牌
	last   time.Time // when tokens was last brought up to date (= last use) 上次更新 tokens 的时间（= 上次使用）
}

// Limiter is a set of token buckets, one per key, behind one mutex. One mutex is enough: Allow does a map
// lookup, a list move and a few float operations (well under a microsecond), far less than the DB
// transaction behind it. Besides the map, the buckets sit in a doubly linked list ordered by last use (front =
// newest): moving one to the front, or dropping the back one, is O(1). That is the classic LRU cache layout.
// Build it with NewLimiter; run Run in its own goroutine to evict idle buckets.
// Limiter 是一组令牌桶（每个键一个），由一把锁保护。一把锁就够：Allow 只做一次 map 查找、一次链表移动和几次浮点运算（远不到一微秒），
// 比后面的数据库事务轻得多。除了 map，桶还按最近使用顺序挂在一个双向链表上（前面 = 最新）：移到最前、删掉最后一个都是 O(1)。
// 这就是经典的 LRU 缓存结构。用 NewLimiter 创建；在单独的 goroutine 里跑 Run 来清理闲置的桶。
type Limiter struct {
	mu      sync.Mutex
	cfg     RateLimit
	now     func() time.Time // injectable clock for tests 测试可以注入的时钟
	idle    time.Duration    // a bucket unused this long is deleted 闲置这么久的桶会被删掉
	maxKeys int              // at most this many buckets 最多这么多个桶
	buckets map[string]*list.Element
	lru     *list.List // of *bucket, most recently used at the front 元素是 *bucket，最近用过的在前
	// overflow is ONE bucket shared by every new key while the map is full and nothing can be evicted. It has
	// the same limit as one client: a flood of new keys gets no more than one client's share, and clients
	// that already have a bucket are not affected.
	// overflow 是 map 满了又没有可挪走的桶时，所有新键共用的**一个**桶。限额和一个客户端一样：大量新键加起来也只拿一个客户端的份额，
	// 已经有桶的客户端不受影响。
	overflow *bucket
	logged   time.Time // when "map full" was last logged 上次记「已满」日志的时间
}

// NewLimiter builds a Limiter. now == nil means time.Now. The idle time is limiterIdle, or longer if the
// bucket takes longer than that to refill: deleting a bucket gives the key a FULL new one, so the janitor
// may only delete buckets that would be full by now anyway — otherwise eviction would be a free refill.
// NewLimiter 创建一个 Limiter。now 为 nil 时用 time.Now。闲置时间是 limiterIdle，如果桶补满需要更久就用更久：
// 删掉一个桶等于给这个键一个**满的**新桶，所以清理只能删那些反正已经补满的桶——否则清理就成了白送令牌。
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
		buckets: map[string]*list.Element{}, lru: list.New(),
		overflow: &bucket{key: overflowKey, tokens: float64(cfg.Burst), last: now()},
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
	b := l.bucketFor(key, now)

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

// bucketFor returns key's bucket, creating it if needed. When the map is full we must not grow it, and
// both easy answers are wrong:
//   - refuse every new key (fail closed): one source that can mint keys fills the map and locks out every
//     new honest client — a global denial of service;
//   - evict any old bucket: a client could churn keys until its own EMPTY bucket is evicted, then come back
//     with a full one — a bypass.
//
// So we evict only the least recently used bucket, and only if it would be full by now anyway (a new bucket
// starts full, so deleting it grants nothing). We look at that one bucket only (O(1)); scanning 100,000
// buckets on every request would be a denial of service of its own. If it isn't full yet, the new key goes
// to the shared overflow bucket until the janitor or time frees room.
// bucketFor 返回 key 的桶，没有就新建。map 满了就不能再加，两个简单做法都不对：
//   - 拒绝所有新键（收紧）：能造键的来源把 map 填满后，所有新来的正常客户端都进不来——全局拒绝服务；
//   - 随便挪走一个旧桶：客户端可以不停换键，直到自己那个**空**桶被挪走，再回来拿一个满桶——绕过限流。
//
// 所以只挪最久没用的那个桶，而且只有它此刻本来就会是满的才挪（新桶从满开始，删掉它不多给任何令牌）。只看这一个桶（O(1)）；
// 每个请求扫 10 万个桶本身就成了拒绝服务。它还没补满的话，新键就进共享的溢出桶，直到清理或时间腾出空位。
func (l *Limiter) bucketFor(key string, now time.Time) *bucket {
	if el := l.buckets[key]; el != nil {
		l.lru.MoveToFront(el) // just used 刚用过
		return el.Value.(*bucket)
	}
	if len(l.buckets) >= l.maxKeys {
		oldest := l.lru.Back()
		if !l.fullBy(oldest.Value.(*bucket), now) {
			l.logFull(now)
			return l.overflow
		}
		l.lru.Remove(oldest)
		delete(l.buckets, oldest.Value.(*bucket).key)
	}
	b := &bucket{key: key, tokens: float64(l.cfg.Burst), last: now} // a new key starts with a full bucket 新键从满桶开始
	l.buckets[key] = l.lru.PushFront(b)
	return b
}

// fullBy reports whether b would have refilled to Burst by now. fullBy 判断 b 到现在是否已经补满。
func (l *Limiter) fullBy(b *bucket, now time.Time) bool {
	return b.tokens+now.Sub(b.last).Seconds()*l.cfg.Rate >= float64(l.cfg.Burst)
}

// logFull warns that new keys share the overflow bucket, at most once a minute while it lasts.
// logFull 警告新键正在共用溢出桶，持续期间最多每分钟一次。
func (l *Limiter) logFull(now time.Time) {
	if now.Sub(l.logged) >= fullLogEvery {
		l.logged = now
		slog.Warn("rate limiter full: new clients share one overflow bucket until idle entries expire", "max_keys", l.maxKeys)
	}
}

// evictIdle deletes buckets unused for l.idle (by then they are full, so nothing is lost). The list is in
// order of last use, so it walks from the back and stops at the first bucket still in use.
// evictIdle 删掉闲置超过 l.idle 的桶（那时它们已经补满，所以不会丢任何信息）。链表按最近使用排序，所以从尾部往前走，遇到第一个还在用的就停。
func (l *Limiter) evictIdle() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for el := l.lru.Back(); el != nil; el = l.lru.Back() {
		b := el.Value.(*bucket)
		if now.Sub(b.last) < l.idle {
			return
		}
		l.lru.Remove(el)
		delete(l.buckets, b.key)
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

// has reports whether key has a bucket (tests). has 判断 key 是否有桶（测试用）。
func (l *Limiter) has(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buckets[key] != nil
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

// RateLimitIP limits per client, for routes without a user (register). It uses the same classify as the
// stream cap (proxies.go): X-Forwarded-For is never read, a trusted proxy is exempt (it carries many users,
// so limiting it would limit everyone behind it), and an unparsable peer shares one limited bucket. The
// bucket key is ipKey: the IPv4 address, or the /64 network of an IPv6 address.
// RateLimitIP 按客户端限流，用于没有用户的路由（注册）。和推送限制用同一个 classify（proxies.go）：从不读 X-Forwarded-For，
// 受信任的代理豁免（它带着很多用户，限它就是限它后面的所有人），解析不了的对端共用一个受限的桶。桶的键是 ipKey：
// IPv4 用地址本身，IPv6 用它所在的 /64 网段。
func RateLimitIP(l *Limiter, trusted TrustedProxies) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		client := trusted.classify(remoteIP(c))
		if !client.exempt {
			if ok, wait := l.Allow(ipKey(client.ip)); !ok {
				writeRateLimited(c, wait)
				return
			}
		}
		c.Next(ctx)
	}
}

// ipKey is the register bucket for a peer IP. An IPv6 host is normally given a whole /64 (2^64 addresses)
// and can pick any of them, so per-address buckets would give it endless fresh ones: we key IPv6 by its
// /64 network. IPv4 (and IPv4-mapped IPv6, already unmapped by classify) is one address, one bucket.
// unknownClient stays as it is.
// ipKey 是对端 IP 在注册限流里的桶。一台 IPv6 主机通常拿到整个 /64（2^64 个地址），可以随便换，按单个地址分桶就等于无限个新桶：
// 所以 IPv6 按 /64 网段分桶。IPv4（以及 IPv4 映射的 IPv6，classify 已经转回 IPv4）一个地址一个桶。unknownClient 保持原样。
func ipKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Is4() {
		return ip
	}
	return netip.PrefixFrom(addr, 64).Masked().String() // "2001:db8:1:2::/64"
}
