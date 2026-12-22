package api

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/stretchr/testify/require"
)

// fakeClock is a clock the test moves by hand, so refill is exact and no test sleeps.
// fakeClock 是测试手动拨动的时钟，补令牌的数量是精确的，测试也不用 sleep。
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// ── the bucket itself (no database) 桶本身（不需要数据库）────────────────────

func TestLimiterBurstThenReject(t *testing.T) {
	clock := newFakeClock()
	l := NewLimiter(RateLimit{Rate: 1, Burst: 3}, clock.now)
	for i := range 3 {
		ok, _ := l.Allow("u1")
		require.True(t, ok, "request %d is within the burst 第 %d 个请求在突发额度内", i+1, i+1)
	}
	ok, wait := l.Allow("u1")
	require.False(t, ok)
	require.Equal(t, time.Second, wait) // 1 token at 1/s 每秒 1 个，差 1 个
}

func TestLimiterRefillsOverTime(t *testing.T) {
	clock := newFakeClock()
	l := NewLimiter(DefaultOrderLimit, clock.now) // 20/s, burst 40
	for range 40 {
		ok, _ := l.Allow("u1")
		require.True(t, ok)
	}
	ok, wait := l.Allow("u1")
	require.False(t, ok)
	require.Equal(t, 50*time.Millisecond, wait) // one token every 1/20 s 每 1/20 秒一个令牌

	clock.advance(49 * time.Millisecond) // 0.98 of a token: still not enough 0.98 个令牌：还不够
	ok, wait = l.Allow("u1")
	require.False(t, ok)
	require.InDelta(t, time.Millisecond, wait, float64(time.Microsecond))

	clock.advance(time.Millisecond) // now exactly one 现在正好一个
	ok, _ = l.Allow("u1")
	require.True(t, ok)

	// A long pause refills to Burst, never above it. 停很久也只补到 Burst，不会更多。
	clock.advance(time.Hour)
	n := 0
	for {
		if ok, _ := l.Allow("u1"); !ok {
			break
		}
		n++
	}
	require.Equal(t, 40, n)
}

func TestLimiterKeysAreIsolated(t *testing.T) {
	clock := newFakeClock()
	l := NewLimiter(RateLimit{Rate: 1, Burst: 1}, clock.now)
	ok, _ := l.Allow("alice")
	require.True(t, ok)
	ok, _ = l.Allow("alice")
	require.False(t, ok, "alice's bucket is empty alice 的桶空了")
	ok, _ = l.Allow("bob")
	require.True(t, ok, "bob has his own bucket bob 有自己的桶")
}

func TestLimiterEvictsIdleBuckets(t *testing.T) {
	clock := newFakeClock()
	l := NewLimiter(DefaultOrderLimit, clock.now)
	l.Allow("old")
	clock.advance(limiterIdle - time.Second)
	l.Allow("recent")
	clock.advance(time.Second) // "old" is now idle exactly limiterIdle "old" 正好闲置了 limiterIdle
	l.evictIdle()
	require.Equal(t, 1, l.size(), "only the idle bucket is deleted 只删闲置的桶")

	// A slow bucket is kept until it would be full again, so eviction is never a free refill.
	// 补得慢的桶要等到它本来就会补满才删，所以清理永远不会白送令牌。
	slow := NewLimiter(RateLimit{Rate: 1.0 / 60, Burst: 100}, clock.now) // 100 minutes from empty to full 从空到满要 100 分钟
	require.Equal(t, 100*time.Minute, slow.idle)
}

// A full map never refills an exhausted bucket under key churn: its owner keeps the empty bucket, and new
// keys get no slot (they use an overflow lane). Existing keys keep their own buckets.
// map 满了以后，不停换键也不会让一个耗尽的桶被挪走重置：它的主人还是那个空桶，新键拿不到位置（用溢出通道）。已有的键保留自己的桶。
func TestLimiterFullUsesOverflowNotEviction(t *testing.T) {
	logs := captureLog(t)
	clock := newFakeClock()
	l := NewLimiter(RateLimit{Rate: 1, Burst: 2}, clock.now)
	l.maxKeys = 2
	for range 2 {
		l.Allow("attacker") // empty now 现在空了
	}
	ok, _ := l.Allow("honest")
	require.True(t, ok)

	for i := range 100 { // churn 换键
		l.Allow(fmt.Sprintf("churn-%d", i))
		require.False(t, l.has(fmt.Sprintf("churn-%d", i)), "no slot for a new key 新键拿不到位置")
	}
	require.True(t, l.has("attacker") && l.has("honest"), "nobody was evicted 没有桶被挪走")
	ok, _ = l.Allow("attacker")
	require.False(t, ok, "the exhausted bucket was not refilled 耗尽的桶没有被重置")
	ok, _ = l.Allow("honest")
	require.True(t, ok, "an existing key still has its own bucket 已有的键还用自己的桶")
	require.Equal(t, 1, strings.Count(logs(), "share overflow buckets"), "logged once a minute, not per request 每分钟最多一次")

	// One key repeated stays in ONE lane with one client's limit (burst 2). 同一个键反复请求只用一条通道，一个客户端的限额。
	results := map[bool]int{}
	for range 5 {
		ok, _ := l.Allow("newcomer")
		results[ok]++
	}
	require.Equal(t, map[bool]int{true: 2, false: 3}, results)
}

// Overflow lanes: a key that drains its lane doesn't starve a key hashed to another lane.
// 溢出通道：一个键耗尽了自己那条通道，不会饿死哈希到别的通道的键。
func TestLimiterOverflowLanes(t *testing.T) {
	l := NewLimiter(RateLimit{Rate: 1, Burst: 1}, newFakeClock().now)
	l.maxKeys = 1
	l.Allow("resident") // fills the map; not refilled (frozen clock) 占满 map；时钟冻结不会补满
	ok, _ := l.Allow("attacker")
	require.True(t, ok)
	ok, _ = l.Allow("attacker")
	require.False(t, ok, "the attacker's lane is empty 攻击者那条通道空了")

	other := ""
	for i := 0; other == ""; i++ { // find a key in a different lane 找一个落在别的通道的键
		if k := fmt.Sprintf("honest-%d", i); l.overflowFor(k) != l.overflowFor("attacker") {
			other = k
		}
	}
	ok, _ = l.Allow(other)
	require.True(t, ok, "another lane still has its token 别的通道还有令牌")

	// The seed is random per limiter, so lanes can't be predicted across processes. seed 每个限流器随机，通道没法预测。
	require.NotEqual(t, l.seed, NewLimiter(DefaultOrderLimit, nil).seed)
}

// One network (IPv4 /24, IPv6 /48) holds at most maxPerNetwork buckets; the rest of it shares a lane, and
// other networks still get their own buckets. A freed slot can be used again.
// 一个网段（IPv4 /24、IPv6 /48）最多占 maxPerNetwork 个桶；这个网段多出来的共用一条通道，别的网段照样有自己的桶。空出来的位置可以再用。
func TestLimiterPerNetworkCap(t *testing.T) {
	clock := newFakeClock()
	l := NewIPLimiter(DefaultRegisterLimit, clock.now)
	l.maxPerNw = 2
	for _, ip := range []string{"198.51.100.1", "198.51.100.2", "198.51.100.3"} {
		l.Allow(ipKey(ip))
	}
	require.True(t, l.has("198.51.100.1") && l.has("198.51.100.2"))
	require.False(t, l.has("198.51.100.3"), "the /24 is at its cap 这个 /24 到上限了")
	l.Allow("203.0.113.9")
	require.True(t, l.has("203.0.113.9"), "another network is not affected 别的网段不受影响")

	// IPv6: different /64s of one /48 count against the same network. IPv6：同一 /48 里的不同 /64 算同一个网段。
	for _, ip := range []string{"2001:db8:1:1::1", "2001:db8:1:2::1", "2001:db8:1:3::1"} {
		l.Allow(ipKey(ip))
	}
	require.True(t, l.has("2001:db8:1:1::/64") && l.has("2001:db8:1:2::/64"))
	require.False(t, l.has("2001:db8:1:3::/64"))

	clock.advance(l.idle) // everything idle → janitor frees the slots 全部闲置 → 清理腾出位置
	l.evictIdle()
	require.Equal(t, 0, l.size())
	require.Empty(t, l.perNet, "network counts go back to zero and are deleted 网段计数归零并删除")
	l.Allow(ipKey("198.51.100.3"))
	require.True(t, l.has("198.51.100.3"))
}

func TestIPNetwork(t *testing.T) {
	require.Equal(t, "198.51.100.0/24", ipNetwork("198.51.100.77"))
	require.Equal(t, "2001:db8:1::/48", ipNetwork("2001:db8:1:2::/64"))
	require.Equal(t, unknownClient, ipNetwork(unknownClient))
}

// Once the least recently used bucket would be full anyway, it may make room: that grants nothing.
// 最久没用的桶一旦本来就会补满，就可以挪走腾位置：这不会多给任何令牌。
func TestLimiterEvictsOnlyRefilledBucket(t *testing.T) {
	clock := newFakeClock()
	l := NewLimiter(RateLimit{Rate: 1, Burst: 2}, clock.now)
	l.maxKeys = 2
	l.Allow("a")
	l.Allow("a") // a empty a 空了
	l.Allow("b") // b has 1 token, more recent than a b 剩 1 个，比 a 更近用过

	clock.advance(time.Second) // a: 1 of 2 tokens, not full a：2 个里补回 1 个，未满
	ok, _ := l.Allow("c")
	require.True(t, ok)
	require.False(t, l.has("c"), "a is not full yet, so c went to overflow a 还没满，所以 c 进了溢出桶")

	clock.advance(time.Second) // a: full again a：又满了
	ok, _ = l.Allow("c")
	require.True(t, ok)
	require.True(t, l.has("c"), "c got a bucket of its own c 有了自己的桶")
	require.False(t, l.has("a"), "the refilled least recently used bucket made room 补满的最久没用的桶被挪走")
	require.Equal(t, 2, l.size())
}

// A flood of keys in the register limiter does not touch the order limiter: separate maps, separate caps.
// 注册限流器被大量键灌满，不影响下单限流器：各自的 map、各自的上限。
func TestFullRegisterLimiterLeavesOrdersAlone(t *testing.T) {
	clock := newFakeClock()
	register := NewLimiter(DefaultRegisterLimit, clock.now)
	register.maxKeys = 10
	orders := NewLimiter(RateLimit{Rate: 1, Burst: 1}, clock.now)
	ok, _ := orders.Allow("user-1")
	require.True(t, ok)
	for i := range 1000 {
		register.Allow(fmt.Sprintf("198.51.100.%d", i))
	}
	require.Equal(t, 10, register.size())
	ok, _ = orders.Allow("user-1")
	require.False(t, ok, "user-1's empty bucket was not evicted by the register flood user-1 的空桶没有被注册洪水挤掉")
}

// IPv6 peers are keyed by their /64; IPv4 and the unknown bucket by themselves.
// IPv6 对端按 /64 分桶；IPv4 和 unknown 桶按自身。
func TestIPKey(t *testing.T) {
	require.Equal(t, "2001:db8:1:2::/64", ipKey("2001:db8:1:2:aaaa::1"))
	require.Equal(t, ipKey("2001:db8:1:2::1"), ipKey("2001:db8:1:2:ffff:ffff:ffff:ffff"))
	require.NotEqual(t, ipKey("2001:db8:1:2::1"), ipKey("2001:db8:1:3::1"))
	require.Equal(t, "203.0.113.7", ipKey("203.0.113.7"))
	require.Equal(t, unknownClient, ipKey(unknownClient))

	// Through classify + RateLimitIP's key: two addresses of one /64 share a bucket.
	// 经过 classify 和 RateLimitIP 的键：同一 /64 的两个地址共用一个桶。
	l := NewLimiter(RateLimit{Rate: 1, Burst: 1}, newFakeClock().now)
	var none TrustedProxies
	ok, _ := l.Allow(ipKey(none.classify("2001:db8::1").ip))
	require.True(t, ok)
	ok, _ = l.Allow(ipKey(none.classify("2001:db8::beef").ip))
	require.False(t, ok, "same /64, same bucket 同一 /64，同一个桶")
	ok, _ = l.Allow(ipKey(none.classify("::ffff:192.0.2.1").ip)) // IPv4-mapped → 192.0.2.1
	require.True(t, ok)
}

// Many goroutines on one key with a frozen clock: exactly Burst succeed (run with -race).
// 冻结时钟下很多 goroutine 抢同一个键：正好 Burst 个成功（配合 -race 跑）。
func TestLimiterConcurrent(t *testing.T) {
	clock := newFakeClock()
	l := NewLimiter(DefaultOrderLimit, clock.now)
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if ok, _ := l.Allow("u1"); ok {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	require.Equal(t, int64(DefaultOrderLimit.Burst), allowed.Load())
}

func TestLimiterRunStopsOnCancel(t *testing.T) {
	l := NewLimiter(DefaultOrderLimit, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); l.Run(ctx) }()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestNewLimiterRejectsBadConfig(t *testing.T) {
	require.Panics(t, func() { NewLimiter(RateLimit{Rate: 0, Burst: 1}, nil) })
	require.Panics(t, func() { NewLimiter(RateLimit{Rate: 1, Burst: 0}, nil) })
}

// ── middleware (no database) 中间件（不需要数据库）──────────────────────────

// Retry-After is whole seconds, rounded up, at least 1. Retry-After 是整秒，向上取整，至少 1。
func TestRetryAfterSeconds(t *testing.T) {
	cases := map[time.Duration]string{
		time.Millisecond: "1", 50 * time.Millisecond: "1", time.Second: "1",
		1001 * time.Millisecond: "2", 12 * time.Second: "12", time.Minute: "60",
	}
	for wait, want := range cases {
		h := server.New()
		h.Use(RequestID())
		h.GET("/x", func(ctx context.Context, c *app.RequestContext) { writeRateLimited(c, wait) })
		w := ut.PerformRequest(h.Engine, "GET", "/x", nil)
		require.Equal(t, 429, w.Code)
		require.Equal(t, want, w.Header().Get("Retry-After"), wait.String())
		e := decodeError(t, w.Body.Bytes())
		require.Equal(t, "RATE_LIMITED", e.Code)
		require.NotEmpty(t, e.RequestID)
	}
}

// ut.PerformRequest has no connection, so the peer is 0.0.0.0 (Hertz's zero address).
// ut.PerformRequest 没有真实连接，所以对端是 0.0.0.0（Hertz 的零地址）。
func TestRateLimitIPAndTrustedProxy(t *testing.T) {
	clock := newFakeClock()
	newServer := func(trusted TrustedProxies) *server.Hertz {
		h := server.New()
		h.POST("/r", RateLimitIP(NewLimiter(RateLimit{Rate: 1, Burst: 2}, clock.now), trusted),
			func(ctx context.Context, c *app.RequestContext) { c.SetStatusCode(201) })
		return h
	}

	h := newServer(nil)
	for _, want := range []int{201, 201, 429, 429} {
		require.Equal(t, want, ut.PerformRequest(h.Engine, "POST", "/r", nil).Code)
	}
	// A forged X-Forwarded-For doesn't give a fresh bucket. 伪造 X-Forwarded-For 拿不到新桶。
	w := ut.PerformRequest(h.Engine, "POST", "/r", nil, ut.Header{Key: "X-Forwarded-For", Value: "6.6.6.6"})
	require.Equal(t, 429, w.Code)

	trusted, err := ParseTrustedProxies("0.0.0.0")
	require.NoError(t, err)
	h = newServer(trusted)
	for range 10 {
		require.Equal(t, 201, ut.PerformRequest(h.Engine, "POST", "/r", nil).Code, "a trusted proxy is exempt 受信任代理豁免")
	}
}

// ── through the real API (MySQL) 经过真实接口（需要 MySQL）───────────────────

// withLimiters rebuilds e.h with the given limiters (nil keeps the current one).
// withLimiters 用给定的限流器重建 e.h（nil 表示保留当前的）。
func (e *env) withLimiters(order, register *Limiter) {
	if order != nil {
		e.deps.OrderLimiter = order
	}
	if register != nil {
		e.deps.RegisterLimiter = register
	}
	e.h = NewServer(":0", e.deps)
}

// The 41st rapid order is 429 with Retry-After, and it left nothing behind: no order row, no journal for its
// Idempotency-Key, no hold. Cancels share the bucket. Later the SAME key works: the 429 did not consume it.
// 连续的第 41 张单回 429 并带 Retry-After，而且什么都没留下：没有订单行、它的幂等键没有 journal、没有冻结。撤单共用这个桶。
// 之后用**同一个**键可以正常下单：429 没有占用这个键。
func TestOrderRateLimit(t *testing.T) {
	e := newEnv(t, true)
	k := e.user()
	clock := newFakeClock() // frozen unless advanced: no refill while the 40 orders run 不拨就不动：下 40 张单时不补令牌
	e.withLimiters(NewLimiter(DefaultOrderLimit, clock.now), nil)

	var first orderJSON
	for i := range DefaultOrderLimit.Burst {
		code, o := e.place(k, "buy", "1000.00", "0.0100", fmt.Sprintf("rl-%d", i)) // holds 10 USDT each 每张冻结 10 USDT
		require.Equal(t, 201, code, "order %d", i+1)
		if i == 0 {
			first = o
		}
	}

	body := `{"side":"buy","price":"1000.00","qty":"0.0100"}`
	w := ut.PerformRequest(e.h.Engine, "POST", "/v1/orders", &ut.Body{Body: strings.NewReader(body), Len: len(body)},
		key(k), idem("rl-40"), ut.Header{Key: "Content-Type", Value: "application/json"})
	require.Equal(t, 429, w.Code, w.Body.String())
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	require.Equal(t, "RATE_LIMITED", decodeError(t, w.Body.Bytes()).Code)

	require.Equal(t, 40, e.count("SELECT COUNT(*) FROM orders"))
	require.Equal(t, 0, e.count("SELECT COUNT(*) FROM journals WHERE idempotency_key LIKE 'order:%:rl-40'"))
	require.Equal(t, "400.000000", e.balances(k)["USDT"].Held) // 40 × 10 USDT, nothing for the 41st 第 41 张没有冻结

	// Limited before validation too: no key and an empty body still get 429, not 400.
	// 在校验之前就限流：没有幂等键、没有请求体也是 429，而不是 400。
	code, _ := e.do("POST", "/v1/orders", "", key(k))
	require.Equal(t, 429, code)
	// Cancel shares the bucket, and the order stays open. 撤单共用这个桶，订单仍然挂着。
	code, _ = e.do("DELETE", "/v1/orders/"+first.ID, "", key(k))
	require.Equal(t, 429, code)
	require.Equal(t, 1, e.count("SELECT COUNT(*) FROM orders WHERE id = "+first.ID+" AND status = 'new'"))

	// Another user is not affected. 别的用户不受影响。
	other := e.user()
	code, _ = e.place(other, "buy", "1000.00", "0.0100", "other-1")
	require.Equal(t, 201, code)

	// 50 ms later one token is back, and the key the 429 refused now places the order.
	// 50 毫秒后补回一个令牌，被 429 拒绝的那个键现在能正常下单。
	clock.advance(50 * time.Millisecond)
	code, _ = e.place(k, "buy", "1000.00", "0.0100", "rl-40")
	require.Equal(t, 201, code)
	e.requireRecon()
}

// Register: 5 per client IP, then 429 with Retry-After 12 (5 per minute = one every 12 s), and no user row.
// 注册：每个客户端 IP 5 次，之后 429 并带 Retry-After 12（每分钟 5 个 = 每 12 秒一个），也不建用户行。
func TestRegisterRateLimit(t *testing.T) {
	e := newEnv(t, true)
	clock := newFakeClock()
	e.withLimiters(nil, NewIPLimiter(DefaultRegisterLimit, clock.now))
	users := e.count("SELECT COUNT(*) FROM users")

	reg := func(i int) (int, string) {
		body := fmt.Sprintf(`{"email":"rl-%d@test.io"}`, i)
		w := ut.PerformRequest(e.h.Engine, "POST", "/v1/auth/register", &ut.Body{Body: strings.NewReader(body), Len: len(body)},
			ut.Header{Key: "Content-Type", Value: "application/json"})
		return w.Code, w.Header().Get("Retry-After")
	}
	for i := range DefaultRegisterLimit.Burst {
		code, _ := reg(i)
		require.Equal(t, 201, code)
	}
	code, retry := reg(99)
	require.Equal(t, 429, code)
	require.Equal(t, "12", retry)
	require.Equal(t, users+5, e.count("SELECT COUNT(*) FROM users"))

	clock.advance(12 * time.Second)
	code, _ = reg(99)
	require.Equal(t, 201, code)
}

// Behind a trusted proxy (TRUSTED_PROXIES) every user shares the proxy's IP, so the proxy is exempt.
// 在受信任代理（TRUSTED_PROXIES）后面，所有用户共用代理的 IP，所以代理豁免。
func TestRegisterTrustedProxyExempt(t *testing.T) {
	e := newEnv(t, true)
	trusted, err := ParseTrustedProxies("0.0.0.0") // the in-process peer 进程内请求的对端
	require.NoError(t, err)
	e.deps.TrustedProxies = trusted
	e.withLimiters(nil, NewIPLimiter(DefaultRegisterLimit, newFakeClock().now))
	for i := range 3 * DefaultRegisterLimit.Burst {
		code, body := e.do("POST", "/v1/auth/register", fmt.Sprintf(`{"email":"proxy-%d@test.io"}`, i))
		require.Equal(t, 201, code, string(body))
	}
}
