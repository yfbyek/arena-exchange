// TanStack Query hooks: every read polls once a second, every write refreshes what it changed
// (TECH-SPEC §10, learn/05 §7).
// TanStack Query 的 hook：所有读取每秒轮询一次，所有写操作完成后刷新受影响的数据（TECH-SPEC §10，learn/05 §7）。
import { useMutation, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { api, retryPlaceOrder } from "./api";
import { useStreamConnected } from "./stream";
import type { Id, PlaceOrderInput } from "./types";

// Poll every second (TECH-SPEC §10). Paused automatically while the tab is hidden.
// 每秒轮询（TECH-SPEC §10）。标签页隐藏时自动暂停。
const POLL = { refetchInterval: 1000 } as const;

/**
 * Order book: public, so it polls even before you have a key. queryKey ["book"]. While the market stream
 * is open (lib/stream.ts) it writes every change into this cache, so we only poll every 10 s as a safety
 * net; when the stream is down (or in mock mode) we poll every second as before.
 * 订单簿：公开接口，没有 key 也轮询。行情推送连着时（lib/stream.ts），每次变化都直接写进这个缓存，所以只每 10 秒轮询一次兜底；
 * 推送断开（或 mock 模式）时照旧每秒轮询。
 */
export function useBook() {
  const streaming = useStreamConnected();
  return useQuery({ queryKey: ["book"], queryFn: () => api.book(10), refetchInterval: streaming ? 10_000 : 1000 });
}

// The apiKey is part of each private queryKey, so a new user never sees the previous user's cache;
// `enabled` waits for a key instead of firing requests that would just 401.
// 私有数据的 queryKey 里带上 apiKey，换了用户就不会看到上个用户的缓存；`enabled` 等有了 key 再请求，不发注定 401 的请求。

/** My balances. 我的余额。 */
export const useBalances = (apiKey: string | null) =>
  useQuery({ queryKey: ["balances", apiKey], queryFn: api.balances, enabled: !!apiKey, ...POLL });

/** My open orders. 我的挂单。 */
export const useOpenOrders = (apiKey: string | null) =>
  useQuery({ queryKey: ["orders", apiKey, "open"], queryFn: api.openOrders, enabled: !!apiKey, ...POLL });

/** My recent trades. 我的成交。 */
export const useMyTrades = (apiKey: string | null) =>
  useQuery({ queryKey: ["trades", apiKey], queryFn: () => api.myTrades(50), enabled: !!apiKey, ...POLL });

/**
 * After any write, refetch everything it may have changed right away instead of waiting for the next
 * 1 s poll. Keys match by prefix: ["balances"] also matches ["balances", "ak_…"].
 * 任何写操作之后，立刻重新拉取可能变了的数据，不等下一次 1 秒轮询。键按前缀匹配：["balances"] 也会匹配 ["balances", "ak_…"]。
 */
const refreshAfterWrite = (qc: QueryClient) =>
  Promise.all(["balances", "orders", "book", "trades"].map((k) => qc.invalidateQueries({ queryKey: [k] })));

/** Register a new user; the caller saves the returned key. 注册新用户，调用方保存返回的 key。 */
export function useRegister() {
  return useMutation({ mutationFn: (email: string) => api.register(email) });
}

/** Claim the daily faucet (10,000 USDT + 1 BTC). 每日领水。 */
export function useFaucet() {
  const qc = useQueryClient();
  return useMutation({ mutationFn: () => api.faucet(), onSuccess: () => refreshAfterWrite(qc) });
}

/**
 * Place an order. The Idempotency-Key comes IN with the variables (made once per submit in OrderForm),
 * so TanStack's automatic retries resend the SAME key and the server returns the original order
 * instead of holding funds twice (TECH-SPEC §3.5, learn/05 Exercise 2).
 * 下单。幂等键随参数传进来（OrderForm 每次提交只生成一次），所以 TanStack 自动重试时发的是同一个键，
 * 服务器返回原订单，不会冻结两次（TECH-SPEC §3.5，learn/05 练习 2）。
 */
export function usePlaceOrder() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (v: { input: PlaceOrderInput; idempotencyKey: string }) => api.placeOrder(v.input, v.idempotencyKey),
    retry: retryPlaceOrder, // safe only because the key is fixed per submit 只因为每次提交的键固定才安全
    onSuccess: () => refreshAfterWrite(qc),
  });
}

/** Cancel one of my open orders. 撤销我的一张挂单。 */
export function useCancelOrder() {
  const qc = useQueryClient();
  return useMutation({ mutationFn: (id: Id) => api.cancel(id), onSuccess: () => refreshAfterWrite(qc) });
}
