package api

import (
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseTrustedProxies(t *testing.T) {
	got, err := ParseTrustedProxies(" 172.29.40.10, 10.0.0.0/8 ,::1,, ")
	require.NoError(t, err)
	require.Equal(t, "[172.29.40.10/32 10.0.0.0/8 ::1/128]", fmt.Sprint(got))

	none, err := ParseTrustedProxies("")
	require.NoError(t, err)
	require.Empty(t, none) // default: trust nobody 默认：谁都不信

	for _, bad := range []string{"web", "10.0.0.0/33", "1.2.3"} {
		_, err := ParseTrustedProxies(bad)
		require.Error(t, err, bad)
	}
}

// classify uses the TCP peer only: headers can't change the bucket; a trusted proxy is exempt; an
// unparsable peer falls into the capped unknown bucket.
// classify 只看 TCP 对端：请求头改变不了桶；受信任的代理被豁免；解析不了的对端归入受限的 unknown 桶。
func TestClassify(t *testing.T) {
	trusted, err := ParseTrustedProxies("10.0.0.0/8")
	require.NoError(t, err)
	cases := []struct {
		name, peer string
		want       streamClient
	}{
		{"untrusted peer counts by its IP 不受信任的对端按它的 IP 算", "198.51.100.9", streamClient{ip: "198.51.100.9"}},
		{"trusted proxy is exempt 受信任的代理被豁免", "10.0.0.5", streamClient{ip: "10.0.0.5", exempt: true}},
		{"IPv4-mapped IPv6 is the same host", "::ffff:10.0.0.5", streamClient{ip: "10.0.0.5", exempt: true}},
		{"empty peer: capped unknown bucket 空对端：受限的 unknown 桶", "", streamClient{ip: unknownClient}},
		{"malformed peer: capped unknown bucket", "not-an-ip", streamClient{ip: unknownClient}},
	}
	for _, c := range cases {
		require.Equal(t, c.want, trusted.classify(c.peer), c.name)
	}
	require.Equal(t, streamClient{ip: "10.0.0.5"}, TrustedProxies(nil).classify("10.0.0.5"), "empty list exempts nobody")
}

// Over real connections from 127.0.0.1, with forged, empty and malformed X-Forwarded-For headers.
// Not trusted: every stream counts as 127.0.0.1 whatever the header says, the 6th → 503. Trusted (as the
// web proxy is in compose): the per-IP cap is skipped, the global cap still gives 503.
// Why the header is ignored even from a trusted proxy: Next 16.5.3 (dev and standalone) forwards a
// browser's "X-Forwarded-For: 6.6.6.6" unchanged and appends nothing, so its right-most hop is whatever
// the browser wrote (TECH-SPEC §7.2).
// 通过来自 127.0.0.1 的真实连接，带伪造、空、格式错误的 X-Forwarded-For。不受信任时：不管头里写什么都算 127.0.0.1，第 6 条 → 503。
// 受信任时（compose 里 web 代理就是这样）：跳过每 IP 限制，总数限制仍然回 503。
// 为什么受信任的代理发来的头也不读：Next 16.5.3（dev 和 standalone）把浏览器写的 "X-Forwarded-For: 6.6.6.6" 原样转发、什么都不追加，
// 所以最右边的地址就是浏览器写的（技术方案 §7.2）。
func TestStreamIgnoresForwardedFor(t *testing.T) {
	e := newEnv(t, true)
	cfg := testHubConfig
	cfg.MaxClients, cfg.PerIP = 8, maxStreamsPerIP
	deps := e.deps
	deps.Hub = NewHub(e.eng, e.l, cfg)
	_, base := serve(t, deps)

	open := func(base string, xff ...string) *http.Response {
		req, err := http.NewRequest("GET", base+"/v1/markets/BTC-USDT/stream", nil)
		require.NoError(t, err)
		for _, v := range xff {
			req.Header.Add("X-Forwarded-For", v)
		}
		res, err := testClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	headers := [][]string{{"6.6.6.6"}, {"203.0.113.1"}, {""}, {"not-an-ip"}, {"6.6.6.6, 203.0.113.9"}}
	for i, h := range headers { // 5 = maxStreamsPerIP, all from 127.0.0.1 都来自 127.0.0.1
		require.Equal(t, 200, open(base, h...).StatusCode, "stream %d", i+1)
	}
	res := open(base, "198.51.100.77") // 6th: a fresh forged address doesn't help 第 6 条：换个伪造地址也没用
	require.Equal(t, 503, res.StatusCode)
	body, _ := io.ReadAll(res.Body)
	require.Contains(t, string(body), errTooManyFromIP.Error())

	// Same setup, 127.0.0.1 trusted: past PerIP up to the global cap. 同样设置、信任 127.0.0.1：可以超过 PerIP，直到总数上限。
	deps.Hub = NewHub(e.eng, e.l, cfg)
	deps.TrustedProxies, _ = ParseTrustedProxies("127.0.0.1")
	_, base = serve(t, deps)
	for i := range cfg.MaxClients {
		require.Equal(t, 200, open(base, "6.6.6.6").StatusCode, "stream %d", i+1)
	}
	res = open(base)
	require.Equal(t, 503, res.StatusCode)
	body, _ = io.ReadAll(res.Body)
	require.Contains(t, string(body), errTooManyStreams.Error())
}
