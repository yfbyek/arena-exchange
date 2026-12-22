package api

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/cloudwego/hertz/pkg/app"
)

// Who is the client? The per-IP stream limit (TECH-SPEC §7.2) needs the browser's IP, but behind a proxy
// the TCP peer is the proxy. X-Forwarded-For names the original client, yet any client can send that
// header itself, so we believe it ONLY when the TCP peer is a proxy we were told to trust (TRUSTED_PROXIES).
// 客户端是谁？推送的每 IP 限制（技术方案 §7.2）需要浏览器的 IP，但在代理后面 TCP 对端是代理。X-Forwarded-For 写着原始客户端，
// 可是任何客户端都能自己发这个头，所以**只有**当 TCP 对端是我们被告知可以信任的代理（TRUSTED_PROXIES）时才相信它。

// TrustedProxies is the parsed TRUSTED_PROXIES list. Empty (the default) trusts nobody: X-Forwarded-For is
// always ignored. TrustedProxies 是解析后的 TRUSTED_PROXIES。为空（默认）表示谁都不信任：X-Forwarded-For 一律忽略。
type TrustedProxies []netip.Prefix

// ParseTrustedProxies reads a comma-separated list of IPs and CIDRs, e.g. "172.29.40.10, 10.0.0.0/8, ::1".
// A plain IP becomes a /32 (or /128). Any bad entry is an error, so a typo fails at startup instead of
// silently trusting the wrong addresses.
// ParseTrustedProxies 读取逗号分隔的 IP 和 CIDR 列表。单个 IP 变成 /32（或 /128）。任何一项写错都返回错误，
// 拼写错误会在启动时就失败，而不是悄悄信任错的地址。
func ParseTrustedProxies(s string) (TrustedProxies, error) {
	var out TrustedProxies
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if strings.Contains(item, "/") {
			p, err := netip.ParsePrefix(item)
			if err != nil {
				return nil, fmt.Errorf("TRUSTED_PROXIES: %q is not a CIDR: %w", item, err)
			}
			out = append(out, p.Masked())
			continue
		}
		ip, err := netip.ParseAddr(item)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES: %q is not an IP: %w", item, err)
		}
		ip = ip.Unmap()
		out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
	}
	return out, nil
}

// trusts reports whether ip is one of the trusted proxies. trusts 判断 ip 是否是受信任的代理。
func (t TrustedProxies) trusts(ip netip.Addr) bool {
	ip = ip.Unmap() // "::ffff:10.0.0.1" and "10.0.0.1" are the same host 两种写法是同一台主机
	for _, p := range t {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// clientIP picks the address the per-IP limit counts by.
//   - Peer not trusted (the default): the peer's IP. Forwarded headers are ignored, so they can't be forged.
//   - Peer trusted: walk X-Forwarded-For from the RIGHT. Each proxy appends the address it received the
//     request from, so the right end is written by the proxies we trust and the left end by whoever sent
//     it first (possibly a liar). The first hop from the right that is not a trusted proxy is the client.
//   - Peer trusted but no usable hop (no header, only trusted hops, or a malformed one): "" = client
//     unknown. The hub then skips the per-IP cap for it; the global cap still applies. Our Next.js
//     rewrite is this case: it does not add X-Forwarded-For (checked with Next 16.5.3, dev and standalone).
//
// clientIP 选出每 IP 限制按哪个地址计数：
//   - 对端不受信任（默认）：用对端 IP。转发头一律忽略，所以没法伪造。
//   - 对端受信任：从**右往左**看 X-Forwarded-For。每个代理都把它收到请求的来源地址追加到末尾，所以右端是我们信任的代理写的，
//     左端是最早发请求的人写的（可能在撒谎）。从右数第一个不是受信任代理的地址就是客户端。
//   - 对端受信任但没有可用的地址（没有这个头、全是受信任代理、或格式错误）：返回 "" 表示不知道客户端是谁。hub 对它不做每 IP 限制，
//     总数限制照样生效。我们的 Next.js rewrite 就是这种情况：它不添加 X-Forwarded-For（已用 Next 16.5.3 的 dev 和 standalone 核实）。
func (t TrustedProxies) clientIP(peer string, forwardedFor []string) string {
	peerIP, err := netip.ParseAddr(peer)
	if err != nil || !t.trusts(peerIP) {
		return peer
	}
	// Several X-Forwarded-For lines count as one list, in order. 多行 X-Forwarded-For 按顺序当作一个列表。
	hops := strings.Split(strings.Join(forwardedFor, ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop := strings.TrimSpace(hops[i])
		if hop == "" {
			continue
		}
		ip, err := netip.ParseAddr(hop)
		if err != nil {
			return "" // garbage: believe nothing further left 格式错误：再往左的都不信
		}
		if !t.trusts(ip) {
			return ip.Unmap().String()
		}
	}
	return ""
}

// streamClient is clientIP for one request: the TCP peer plus every X-Forwarded-For line.
// streamClient 对一个请求调用 clientIP：TCP 对端加上所有 X-Forwarded-For 行。
func (t TrustedProxies) streamClient(c *app.RequestContext) string {
	var forwarded []string
	for _, v := range c.Request.Header.PeekAll("X-Forwarded-For") {
		forwarded = append(forwarded, string(v))
	}
	return t.clientIP(remoteIP(c), forwarded)
}
