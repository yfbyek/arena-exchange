package api

import (
	"cmp"
	"container/list"
	"context"
	"hash/maphash"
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
// limiterMaxKeys buckets exist at once (what happens when there is no room: see bucketFor).
// 一个 Limiter 的内存上限。闲置 limiterIdle 的桶由清理 goroutine 删除；同时最多 limiterMaxKeys 个桶（没有空位时怎么办见 bucketFor）。
const (
	limiterIdle     = 10 * time.Minute
	limiterMaxKeys  = 100_000 // ~150 bytes each → ~15 MB at most 每个约 150 字节 → 最多约 15 MB
	janitorInterval = time.Minute
	fullLogEvery    = time.Minute // "no room" is logged at most this often 「没有空位」最多这么久记一次日志
	// maxPerNetwork: one IPv4 /24 or IPv6 /48 may hold at most this many buckets, so one source can't fill the
	// map alone. 256 = a whole /24 one address each. 一个 IPv4 /24 或 IPv6 /48 最多占这么多个桶，单个来源填不满 map。256 = 整个 /24 每个地址一个。
	maxPerNetwork = 256
	// overflowLanes: buckets shared by keys that get no slot of their own. A keyed hash picks the lane, so a
	// flood spreads over all lanes and an honest newcomer rarely shares one with the attacker.
	// 没拿到自己桶的键共用的桶数。用带密钥的哈希选桶，洪水被摊到所有桶上，正常的新客户端很少和攻击者共用一个。
	overflowLanes = 64
)

// bucket is one key's state. tokens is a float because refill adds fractions (20/s → 0.02 per ms).
// No mutex here: the Limiter's mutex guards every bucket.
// bucket 是一个键的状态。tokens 是浮点数，因为补充的是零点几个（每秒 20 个 → 每毫秒 0.02 个）。这里不加锁：Limiter 的锁保护所有桶。
type bucket struct {
	key    string    // so the LRU list can find the map entry to delete 让 LRU 链表能找到要删的 map 项
	net    string    // its network for the per-network cap ("" = not counted) 每网段上限用的网段（"" = 不计数）
	tokens float64   // tokens left after the last refill 上次补充后剩下的令牌
	last   time.Time // when tokens was last brought up to date (= last use) 上次更新 tokens 的时间（= 上次使用）
}

// Limiter is a set of token buckets, one per key, behind one mutex. One mutex is enough: Allow does a map
// lookup, a list move and a few float operations (well under a microsecond), far less than the DB
// transaction behind it. Besides the map, the buckets sit in a doubly linked list ordered by last use (front =
// newest): moving one to the front, or dropping the back one, is O(1). That is the classic LRU cache layout.
// Build it with NewLimiter (keys = user IDs) or NewIPLimiter (keys = ipKey); run Run to evict idle buckets.
// Limiter 是一组令牌桶（每个键一个），由一把锁保护。一把锁就够：Allow 只做一次 map 查找、一次链表移动和几次浮点运算（远不到一微秒），
// 比后面的数据库事务轻得多。除了 map，桶还按最近使用顺序挂在一个双向链表上（前面 = 最新）：移到最前、删掉最后一个都是 O(1)。
// 这就是经典的 LRU 缓存结构。用 NewLimiter（键 = 用户 ID）或 NewIPLimiter（键 = ipKey）创建；跑 Run 清理闲置的桶。
type Limiter struct {
	mu      sync.Mutex
	cfg     RateLimit
	now     func() time.Time // injectable clock for tests 测试可以注入的时钟
	idle    time.Duration    // a bucket unused this long is deleted 闲置这么久的桶会被删掉
	maxKeys int              // at most this many buckets 最多这么多个桶
	buckets map[string]*list.Element
	lru     *list.List // of *bucket, most recently used at the front 元素是 *bucket，最近用过的在前

	// network maps a key to its network for the per-network cap; nil = no cap (user IDs have no network).
	// network 把键映射到它的网段，用于每网段上限；nil = 不设上限（用户 ID 没有网段）。
	network  func(key string) string
	perNet   map[string]int // buckets held per network 每个网段占了几个桶
	maxPerNw int            // = maxPerNetwork; a field so tests can shrink it 是字段，测试可以调小

	// overflow: the lanes for keys without a slot of their own, each with ONE client's limit, so all of them
	// together never get more than overflowLanes clients' worth. seed is random per process, so nobody can
	// predict which lane a key lands in.
	// overflow：没拿到自己桶的键用的通道，每条是**一个**客户端的限额，加起来最多 overflowLanes 个客户端的量。seed 每个进程随机，
	// 没人能预测一个键会落进哪条通道。
	overflow [overflowLanes]*bucket
	seed     maphash.Seed
	logged   time.Time // when "no room" was last logged 上次记「没有空位」日志的时间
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
	l := &Limiter{
		cfg: cfg, now: now, idle: max(limiterIdle, refill), maxKeys: limiterMaxKeys,
		buckets: map[string]*list.Element{}, lru: list.New(),
		perNet: map[string]int{}, maxPerNw: maxPerNetwork, seed: maphash.MakeSeed(),
	}
	for i := range l.overflow {
		l.overflow[i] = &bucket{key: "overflow", tokens: float64(cfg.Burst), last: now()}
	}
	return l
}

// NewIPLimiter is NewLimiter for keys made by ipKey, with the per-network cap turned on.
// NewIPLimiter 是给 ipKey 生成的键用的 NewLimiter，打开了每网段上限。
func NewIPLimiter(cfg RateLimit, now func() time.Time) *Limiter {
	l := NewLimiter(cfg, now)
	l.network = ipNetwork
	return l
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

// bucketFor returns key's bucket, creating it if there is room. Memory must stay bounded, and the easy
// answers to "no room" are wrong:
//   - refuse every new key (fail closed): one source that can mint keys fills the map and locks out every
//     new honest client — a global denial of service;
//   - evict any old bucket: a client could churn keys until its own EMPTY bucket is evicted, then come back
//     with a full one — a bypass.
//
// So: (1) one network may hold at most maxPerNetwork buckets, so a single source can't fill the map; (2) when
// the map is full, the least recently used bucket is evicted only if it would be full by now anyway (a new
// bucket starts full, so that grants nothing; we look at that one bucket only, O(1)); (3) otherwise the key
// shares an overflow lane, picked by hashing its network (or the key itself for user IDs).
// bucketFor 返回 key 的桶，有空位就新建。内存必须有界，而「没有空位」的简单做法都不对：
//   - 拒绝所有新键（收紧）：能造键的来源把 map 填满后，所有新来的正常客户端都进不来——全局拒绝服务；
//   - 随便挪走一个旧桶：客户端可以不停换键，直到自己那个**空**桶被挪走，再回来拿一个满桶——绕过限流。
//
// 所以：(1) 一个网段最多占 maxPerNetwork 个桶，单个来源填不满 map；(2) map 满了，只有最久没用的桶此刻本来就会是满的才挪走它
// （新桶从满开始，所以不多给令牌；只看这一个桶，O(1)）；(3) 否则这个键共用一条溢出通道，按它的网段（用户 ID 就按键本身）哈希选出。
func (l *Limiter) bucketFor(key string, now time.Time) *bucket {
	if el := l.buckets[key]; el != nil {
		l.lru.MoveToFront(el) // just used 刚用过
		return el.Value.(*bucket)
	}
	nw := ""
	if l.network != nil {
		nw = l.network(key)
		if l.perNet[nw] >= l.maxPerNw {
			l.logNoRoom(now, "network at its cap")
			return l.overflowFor(nw)
		}
	}
	if len(l.buckets) >= l.maxKeys {
		oldest := l.lru.Back().Value.(*bucket)
		if !l.fullBy(oldest, now) {
			l.logNoRoom(now, "map full")
			return l.overflowFor(cmp.Or(nw, key))
		}
		l.remove(oldest)
	}
	b := &bucket{key: key, net: nw, tokens: float64(l.cfg.Burst), last: now} // a new key starts with a full bucket 新键从满桶开始
	l.buckets[key] = l.lru.PushFront(b)
	if nw != "" {
		l.perNet[nw]++
	}
	return b
}

// overflowFor picks the overflow lane for id with a keyed hash (the seed is secret and random per process).
// overflowFor 用带密钥的哈希给 id 选溢出通道（seed 保密，每个进程随机）。
func (l *Limiter) overflowFor(id string) *bucket {
	return l.overflow[maphash.String(l.seed, id)%overflowLanes]
}

// remove deletes b from the map, the LRU list and its network's count. remove 把 b 从 map、LRU 链表和网段计数里删掉。
func (l *Limiter) remove(b *bucket) {
	l.lru.Remove(l.buckets[b.key])
	delete(l.buckets, b.key)
	if b.net != "" {
		if l.perNet[b.net]--; l.perNet[b.net] == 0 {
			delete(l.perNet, b.net) // keep this map bounded too 这个 map 也保持有界
		}
	}
}

// fullBy reports whether b would have refilled to Burst by now. fullBy 判断 b 到现在是否已经补满。
func (l *Limiter) fullBy(b *bucket, now time.Time) bool {
	return b.tokens+now.Sub(b.last).Seconds()*l.cfg.Rate >= float64(l.cfg.Burst)
}

// logNoRoom warns that new keys are using the overflow lanes, at most once a minute while it lasts.
// logNoRoom 警告新键正在用溢出通道，持续期间最多每分钟一次。
func (l *Limiter) logNoRoom(now time.Time, why string) {
	if now.Sub(l.logged) >= fullLogEvery {
		l.logged = now
		slog.Warn("rate limiter: new clients share overflow buckets", "why", why, "max_keys", l.maxKeys)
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
		l.remove(b)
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

// ipNetwork is the network an ipKey belongs to, for the per-network cap: an IPv4 /24 or an IPv6 /48 (a
// typical site allocation, holding 65,536 /64s). unknownClient stays as it is.
// ipNetwork 是 ipKey 所属的网段，用于每网段上限：IPv4 /24 或 IPv6 /48（常见的站点分配，含 65,536 个 /64）。unknownClient 保持原样。
func ipNetwork(key string) string {
	if p, err := netip.ParsePrefix(key); err == nil { // IPv6 keys are already a /64 IPv6 的键已经是 /64
		return netip.PrefixFrom(p.Addr(), 48).Masked().String()
	}
	if a, err := netip.ParseAddr(key); err == nil && a.Is4() {
		return netip.PrefixFrom(a, 24).Masked().String()
	}
	return key
}
