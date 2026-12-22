package api

import (
	"fmt"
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

// clientIP: forwarded headers count only from a trusted peer, read from the right.
// clientIP：只有受信任的对端发来的转发头才算，并且从右往左读。
func TestClientIP(t *testing.T) {
	trusted, err := ParseTrustedProxies("10.0.0.0/8")
	require.NoError(t, err)
	cases := []struct {
		name, peer string
		xff        []string
		want       string
	}{
		{"untrusted peer, forged header: the peer counts 不受信任的对端伪造头：按对端算", "198.51.100.9", []string{"1.1.1.1"}, "198.51.100.9"},
		{"untrusted peer, no header", "198.51.100.9", nil, "198.51.100.9"},
		{"trusted peer: the forwarded client", "10.0.0.5", []string{"203.0.113.7"}, "203.0.113.7"},
		{"right-most untrusted hop wins over a forged left part 右边第一个不受信任的地址胜出", "10.0.0.5", []string{"6.6.6.6, 203.0.113.7, 10.0.0.9"}, "203.0.113.7"},
		{"several header lines are one list", "10.0.0.5", []string{"6.6.6.6", "203.0.113.7"}, "203.0.113.7"},
		{"trusted peer, no header: unknown client 未知客户端", "10.0.0.5", nil, ""},
		{"only trusted hops: unknown", "10.0.0.5", []string{"10.1.1.1"}, ""},
		{"malformed hop: believe nothing further", "10.0.0.5", []string{"6.6.6.6, not-an-ip"}, ""},
		{"IPv4-mapped IPv6 is the same host", "::ffff:10.0.0.5", []string{"::ffff:203.0.113.7"}, "203.0.113.7"},
	}
	for _, c := range cases {
		require.Equal(t, c.want, trusted.clientIP(c.peer, c.xff), c.name)
	}
	require.Equal(t, "10.0.0.5", TrustedProxies(nil).clientIP("10.0.0.5", []string{"203.0.113.7"}), "empty list trusts nobody")
}

// Over a real connection from 127.0.0.1: trusted as a proxy, each forwarded client gets its own 5
// streams (the 6th → 503) while another client still connects; not trusted, forged headers don't help.
// 通过来自 127.0.0.1 的真实连接：当作受信任代理时，每个转发来的客户端各有 5 条（第 6 条 → 503），另一个客户端仍能连上；
// 不受信任时，伪造的头没有用。
func TestStreamPerClientBehindTrustedProxy(t *testing.T) {
	e := newEnv(t, true)
	cfg := testHubConfig
	cfg.MaxClients, cfg.PerIP = 20, maxStreamsPerIP
	deps := e.deps
	deps.Hub = NewHub(e.eng, e.l, cfg)
	deps.TrustedProxies, _ = ParseTrustedProxies("127.0.0.1")
	_, base := serve(t, deps)

	open := func(xff string) *http.Response {
		req, err := http.NewRequest("GET", base+"/v1/markets/BTC-USDT/stream", nil)
		require.NoError(t, err)
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		res, err := testClient.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { res.Body.Close() })
		return res
	}
	for i := range maxStreamsPerIP {
		require.Equal(t, 200, open("198.51.100.1").StatusCode, "stream %d", i+1)
	}
	require.Equal(t, 503, open("198.51.100.1").StatusCode) // 6th from the same client 同一客户端第 6 条
	require.Equal(t, 200, open("198.51.100.2").StatusCode) // another client is fine 另一个客户端没问题
	require.Equal(t, 200, open("").StatusCode)             // the proxy itself, client unknown: global cap only 代理本身、客户端未知：只受总数限制

	// Same server, proxy NOT trusted: everything counts as 127.0.0.1, whatever the header says.
	// 同样的服务但不信任代理：不管头里写什么，都算 127.0.0.1。
	deps.Hub = NewHub(e.eng, e.l, cfg)
	deps.TrustedProxies = nil
	_, base = serve(t, deps)
	for i := range maxStreamsPerIP {
		require.Equal(t, 200, open(fmt.Sprintf("203.0.113.%d", i)).StatusCode)
	}
	require.Equal(t, 503, open("203.0.113.99").StatusCode)
}
