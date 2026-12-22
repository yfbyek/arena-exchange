// The public trade feed of BTC-USDT ("Market Trades"): every trade on the market, not just mine.
// GET /v1/markets/BTC-USDT/trades?limit=N → {"trades":[{"id","price","qty","time"}]}, newest first.
// 公开成交流（「最新成交」）：市场上的所有成交，不只是我的。接口见上，新的在前。
import { useQuery } from "@tanstack/react-query";
import { api } from "./api";
import { useStreamConnected } from "./stream";
import type { MarketTrade } from "./types";

export type { MarketTrade };

/**
 * The query key. The cached value is a plain MarketTrade[] (newest first), not the {"trades": …}
 * envelope, so the SSE stream (lib/stream.ts) writes the same shape into the same key with setQueryData.
 * 查询键。缓存里存的是 MarketTrade[]（新的在前），不是 {"trades": …} 外壳，这样 SSE 推送（lib/stream.ts）可以用
 * setQueryData 往同一个键里写同样的形状。
 */
export const MARKET_TRADES_KEY = ["marketTrades"] as const;

/** GET the feed and unwrap it (api.ts handles mock mode and errors). 拉取成交流并拆掉外壳（mock 和错误由 api.ts 处理）。 */
export async function fetchMarketTrades(limit = 50): Promise<MarketTrade[]> {
  return (await api.marketTrades(limit)).trades;
}

/**
 * Public, so it polls with or without an API key. While the SSE stream is connected new trades arrive
 * by push, so polling drops to every 10 s as a safety net; without the stream it polls every second
 * like the other panels (TECH-SPEC §10). 4xx are not retried (the app-wide retryTransient).
 * 公开接口，有没有 API key 都轮询。SSE 推送连着时新成交靠推送到达，轮询降到每 10 秒一次兜底；
 * 没有推送时和其他面板一样每秒一次（TECH-SPEC §10）。4xx 不重试（全局的 retryTransient）。
 */
export function useMarketTrades() {
  const streaming = useStreamConnected();
  return useQuery({
    queryKey: MARKET_TRADES_KEY,
    queryFn: () => fetchMarketTrades(50),
    refetchInterval: streaming ? 10_000 : 1000,
  });
}
