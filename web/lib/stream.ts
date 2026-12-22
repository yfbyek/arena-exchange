// Live market data over Server-Sent Events (TECH-SPEC §7.2, §10; learn/09). One EventSource per tab
// writes straight into the TanStack Query cache, so components keep using their normal hooks
// (useBook, useMarketTrades) and simply see fresher data. Polling stays as the fallback.
// 通过 SSE 推送实时行情（TECH-SPEC §7.2、§10；learn/09）。每个标签页一个 EventSource，直接写进 TanStack Query 的缓存，
// 组件照常用原来的 hook（useBook、useMarketTrades），只是数据更新得更快。轮询仍然保留，作为后备。
import { useEffect, useSyncExternalStore } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { IS_MOCK } from "./api";
import type { Book, MarketTrade, MarketTradesResult } from "./types";

/** Same-origin URL; the Next rewrite forwards /api/* to the Go API's /v1/*. 同源地址，Next 把 /api/* 转发到 Go 的 /v1/*。 */
const STREAM_URL = "/api/markets/BTC-USDT/stream";

/** How many public trades the cache keeps (= GET /trades default). 缓存里保留多少条公开成交。 */
const MAX_TRADES = 50;

// ── Connection state: a tiny external store 连接状态：一个很小的外部 store ──
// Module-level, because there is one stream per tab. useSyncExternalStore lets any component read it
// and re-render when it changes, without a context provider.
// 放在模块级，因为每个标签页只有一条推送。useSyncExternalStore 让任何组件都能读它、变化时重新渲染，不需要 context。

let connected = false;
const listeners = new Set<() => void>();

function setConnected(value: boolean): void {
  if (connected === value) return;
  connected = value;
  listeners.forEach((notify) => notify());
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/**
 * True while the stream is open. useBook polls every 10 s instead of every 1 s while it is (the stream
 * already delivers changes). On the server (SSR) it is always false.
 * 推送连着时为 true。此时 useBook 改成每 10 秒轮询，而不是每秒（变化已经由推送送达）。服务端渲染时总是 false。
 */
export function useStreamConnected(): boolean {
  return useSyncExternalStore(
    subscribe,
    () => connected,
    () => false,
  );
}

/**
 * Merge new trades into the cached list: newest first, each id once, at most 50. On (re)connect the
 * server sends the latest 50 again, so de-duplicating by id is what keeps the list correct.
 * 把新成交合并进缓存的列表：最新在前、每个 id 只出现一次、最多 50 条。（重新）连接时服务器会再发一遍最近 50 条，
 * 所以按 id 去重才能保证列表正确。
 */
export function mergeTrades(old: MarketTrade[] | undefined, incoming: MarketTrade[]): MarketTrade[] {
  const byId = new Map<string, MarketTrade>();
  for (const t of [...incoming, ...(old ?? [])]) {
    if (!byId.has(t.id)) byId.set(t.id, t);
  }
  // IDs are time-ordered int64 strings: compare as BigInt, never as JS numbers (precision, learn/05 §5).
  // ID 是按时间递增的 int64 字符串：用 BigInt 比较，不能转成 JS number（会丢精度）。
  return [...byId.values()]
    .sort((a, b) => (BigInt(a.id) < BigInt(b.id) ? 1 : BigInt(a.id) > BigInt(b.id) ? -1 : 0))
    .slice(0, MAX_TRADES);
}

/**
 * Open the market stream once for the whole app (mounted in app/providers.tsx). `book` events replace
 * the ["book"] cache; `trades` events merge into ["marketTrades"]. EventSource reconnects by itself
 * after an error or when the server ends the stream (it asks for 1 s), and we only track whether it is
 * open. No stream in mock mode.
 * 整个应用只打开一次行情推送（在 app/providers.tsx 里挂载）。book 事件替换 ["book"] 缓存；trades 事件合并进 ["marketTrades"]。
 * 出错或服务器结束推送后 EventSource 会自己重连（服务器要求 1 秒），我们只记录它是否连着。mock 模式下不连推送。
 */
export function useMarketStream(): void {
  const queryClient = useQueryClient();

  useEffect(() => {
    if (IS_MOCK || typeof EventSource === "undefined") return;

    const source = new EventSource(STREAM_URL);
    source.onopen = () => setConnected(true);
    // An error means "disconnected, retrying": fall back to fast polling until it reopens.
    // 出错表示「断开了，正在重连」：重新连上之前退回到快速轮询。
    source.onerror = () => setConnected(false);

    source.addEventListener("book", (event) => {
      queryClient.setQueryData<Book>(["book"], JSON.parse(event.data) as Book);
    });
    source.addEventListener("trades", (event) => {
      const { trades } = JSON.parse(event.data) as MarketTradesResult;
      queryClient.setQueryData<MarketTrade[]>(["marketTrades"], (old) => mergeTrades(old, trades));
    });

    // Unmount (or React StrictMode's double effect in dev): close the connection.
    // 卸载时（或开发模式下 StrictMode 的二次执行）关闭连接。
    return () => {
      source.close();
      setConnected(false);
    };
  }, [queryClient]);
}
