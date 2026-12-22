// The public trade feed of BTC-USDT ("Market Trades"): every trade on the market, not just mine.
// GET /v1/markets/BTC-USDT/trades?limit=N → {"trades":[{"id","price","qty","time"}]}, newest first.
// 公开成交流（「最新成交」）：市场上的所有成交，不只是我的。接口见上，新的在前。
import { useQuery } from "@tanstack/react-query";
import { ApiError, IS_MOCK } from "./api";
import type { ApiErrorBody, Decimal, Id } from "./types";

/** One public trade. No side or user: the feed is anonymous. 一笔公开成交；没有方向和用户，成交流是匿名的。 */
export type MarketTrade = { id: Id; price: Decimal; qty: Decimal; time: string };

/**
 * The query key. The cached value is a plain MarketTrade[] (newest first), not the {"trades": …}
 * envelope, so a push source (SSE) can write the same shape into the same key with setQueryData.
 * 查询键。缓存里存的是 MarketTrade[]（新的在前），不是 {"trades": …} 外壳，这样推送（SSE）可以用 setQueryData
 * 往同一个键里写同样的形状。
 */
export const MARKET_TRADES_KEY = ["marketTrades"] as const;

/**
 * GET the feed and unwrap it. lib/api.ts keeps its fetch helper private, so this is a small copy with
 * the same rules: the mock in mock mode, `/api` → Go otherwise, non-2xx → ApiError(status, code, …).
 * 拉取成交流并拆掉外壳。lib/api.ts 的 fetch 封装没有导出，所以这里是一个规则相同的小副本：mock 模式走 mock，
 * 否则经 `/api` 到 Go，非 2xx 抛 ApiError(状态码, 错误码, …)。
 */
export async function fetchMarketTrades(limit = 50): Promise<MarketTrade[]> {
  const url = `/api/markets/BTC-USDT/trades?limit=${limit}`;
  // Dynamic import: a real-API build never downloads the mock (same trick as api.ts).
  // 动态导入：真实接口的构建永远不会下载 mock（和 api.ts 同一个做法）。
  const res = IS_MOCK ? await (await import("./mock")).mockFetch(url) : await fetch(url);
  const text = await res.text();
  let body: unknown = undefined;
  try {
    body = text ? JSON.parse(text) : undefined;
  } catch {
    // Not JSON (e.g. a proxy error page): reported as HTTP_<status> below. 不是 JSON：下面按 HTTP_<状态码> 报。
  }
  if (!res.ok) {
    const err = (body as ApiErrorBody | undefined)?.error;
    throw new ApiError(res.status, err?.code ?? `HTTP_${res.status}`, err?.message ?? res.statusText, err?.request_id);
  }
  return (body as { trades?: MarketTrade[] } | undefined)?.trades ?? [];
}

/**
 * Public, so it polls with or without an API key, every second like the other panels (TECH-SPEC §10).
 * Errors are not retried for 4xx (the app-wide retryTransient), so a 404 before the endpoint exists
 * costs one request per second and shows an empty state.
 * 公开接口，有没有 API key 都轮询，和其他面板一样每秒一次（TECH-SPEC §10）。4xx 不重试（全局的 retryTransient），
 * 所以在接口上线前的 404 每秒只多一个请求，界面显示空状态。
 */
export const useMarketTrades = () =>
  useQuery({ queryKey: MARKET_TRADES_KEY, queryFn: () => fetchMarketTrades(50), refetchInterval: 1000 });
