package api

import (
	"fmt"
	"net/netip"
	"strings"
)

// Who is the client? The per-IP stream limit (TECH-SPEC §7.2) counts streams by the TCP peer's IP, the one
// address a client cannot fake. We never read X-Forwarded-For: it is only trustworthy when the proxy in
// front APPENDS the real socket address, and our Next.js rewrite does not. It passes the browser's own
// header through unchanged and adds none (checked with Next 16.5.3, dev and standalone: a forged
// "X-Forwarded-For: 6.6.6.6" reached the API as exactly that). So behind such a proxy every user has the
// proxy's IP; TRUSTED_PROXIES names those proxies, and their connections skip the per-IP cap (the global
// cap still applies). Per-user limits in production belong at the edge (reverse proxy / CDN).
// 客户端是谁？推送的每 IP 限制（技术方案 §7.2）按 TCP 对端的 IP 计数，这是客户端唯一伪造不了的地址。我们从不读 X-Forwarded-For：
// 只有前面的代理会把真实的连接地址**追加**进去时它才可信，而我们的 Next.js rewrite 不会。它把浏览器自己写的头原样转发，自己什么都不加
// （已用 Next 16.5.3 的 dev 和 standalone 核实：伪造的 "X-Forwarded-For: 6.6.6.6" 原封不动到了接口）。所以在这种代理后面，
// 所有用户的地址都是代理的 IP；TRUSTED_PROXIES 列出这些代理，它们的连接不受每 IP 限制（总数限制照样生效）。
// 生产环境按用户的限制应该放在边缘（反向代理 / CDN）。

// TrustedProxies is the parsed TRUSTED_PROXIES list: proxies whose connections carry many users, so they
// are exempt from the per-IP stream cap. Empty (the default) exempts nobody.
// TrustedProxies 是解析后的 TRUSTED_PROXIES：连接里带着很多用户的代理，所以不受每 IP 推送限制。为空（默认）表示谁都不豁免。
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

// unknownClient is the bucket for a peer address we can't parse (in practice never: TCP peers are IPs).
// It is capped like any IP, so a parsing surprise fails closed instead of skipping the limit.
// unknownClient 是解析不了对端地址时用的桶（实际上不会发生：TCP 对端都是 IP）。它和任何 IP 一样受限，解析出意外时是收紧而不是跳过限制。
const unknownClient = "unknown"

// streamClient is who a stream counts against. ip is never "".
// streamClient 表示一条推送算在谁头上。ip 永远不是 ""。
type streamClient struct {
	ip     string // the TCP peer's IP, or unknownClient TCP 对端的 IP，或 unknownClient
	exempt bool   // a trusted proxy: only the global cap applies 受信任的代理：只受总数限制
}

// classify maps a TCP peer address to its stream bucket. Headers play no part, so they can't be forged.
// classify 把 TCP 对端地址映射到它的推送桶。请求头不参与，所以没法伪造。
func (t TrustedProxies) classify(peer string) streamClient {
	ip, err := netip.ParseAddr(peer)
	if err != nil {
		return streamClient{ip: unknownClient} // fail closed: one shared, capped bucket 收紧：一个共享、受限的桶
	}
	ip = ip.Unmap() // "::ffff:10.0.0.1" and "10.0.0.1" are the same host 两种写法是同一台主机
	return streamClient{ip: ip.String(), exempt: t.trusts(ip)}
}
