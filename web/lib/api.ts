// The ONE fetch wrapper for the Go API (TECH-SPEC §10, learn/05 §6). Components never call fetch directly.
// 唯一的 fetch 封装（TECH-SPEC §10，learn/05 §6）。组件从不直接调用 fetch。
import type {
  ApiErrorBody,
  Balance,
  Book,
  FaucetResult,
  Id,
  MarketTradesResult,
  Order,
  PlaceOrderInput,
  RegisterResult,
  Trade,
} from "./types";

/**
 * True when NEXT_PUBLIC_MOCK=1. Next inlines NEXT_PUBLIC_* at build time, so in a real-API build the
 * mock branch below is dead code and `lib/mock.ts` is never downloaded.
 * NEXT_PUBLIC_MOCK=1 时为真。Next 在构建时把 NEXT_PUBLIC_* 直接替换成常量，所以真实接口的构建里 mock 分支是死代码，
 * 浏览器根本不会下载 `lib/mock.ts`。
 */
export const IS_MOCK = process.env.NEXT_PUBLIC_MOCK === "1";

const KEY_STORAGE = "arena.apiKey";

/** Read the saved API key. Browser only: call from effects, handlers or query functions. 读已保存的 API key，只能在浏览器里调。 */
export const getApiKey = (): string | null => localStorage.getItem(KEY_STORAGE);

/** Save the API key in this browser profile (each profile = one user, PRD F12). 把 key 存到本浏览器。 */
export const saveApiKey = (key: string): void => localStorage.setItem(KEY_STORAGE, key);

/** Forget the API key (e.g. to register a second user in the same browser). 清掉 key。 */
export const clearApiKey = (): void => localStorage.removeItem(KEY_STORAGE);

/**
 * An error the API sent in its `{"error":{code,message,request_id}}` format, or a stand-in for one
 * (e.g. `HTTP_502` when the proxy can't reach Go). `status` lets callers tell 4xx from 5xx.
 * 接口按 `{"error":{code,message,request_id}}` 返回的错误，或者代替它的错误（比如代理连不上 Go 时的 `HTTP_502`）。
 * 带上 `status`，调用方才能区分 4xx 和 5xx。
 */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly requestId?: string;

  constructor(status: number, code: string, message: string, requestId?: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.requestId = requestId;
  }
}

/**
 * Retry policy for reads: retry network errors and 5xx at most twice, never 4xx (a bad key or
 * INSUFFICIENT_FUNDS won't fix itself).
 * 读取的重试策略：网络错误和 5xx 最多重试两次，4xx 不重试（key 错了、余额不足，重试也没用）。
 */
export const retryTransient = (failureCount: number, err: unknown): boolean =>
  failureCount < 2 && !(err instanceof ApiError && err.status < 500);

/**
 * Retry policy for placing an order. Same as reads, except BUSY: on BUSY the server already marked the
 * order `rejected` under this Idempotency-Key, so retrying with the same key would only replay that
 * rejected order (openapi POST /orders 503). A BUSY needs a fresh click, which makes a fresh key.
 * 下单的重试策略。和读取一样，但 BUSY 例外：BUSY 时服务器已经把这个幂等键下的订单标成 rejected，
 * 用同一个键重试只会拿回那张被拒的单（openapi POST /orders 503）。BUSY 要重新点一次，也就是换一个新键。
 */
export const retryPlaceOrder = (failureCount: number, err: unknown): boolean =>
  retryTransient(failureCount, err) && !(err instanceof ApiError && err.code === "BUSY");

/**
 * Send one request: either the real `fetch` (through the /api rewrite) or the in-memory mock, which
 * returns real `Response` objects so everything below this line is the same in both modes.
 * 发一个请求：要么是真实的 `fetch`（经 /api 代理），要么是内存 mock。mock 返回真正的 `Response`，所以下面的代码两种模式完全一样。
 */
async function send(url: string, init: RequestInit): Promise<Response> {
  if (IS_MOCK) {
    const { mockFetch } = await import("./mock"); // loaded only in mock mode 只在 mock 模式加载
    return mockFetch(url, init);
  }
  return fetch(url, init); // a network failure throws TypeError → retried by retryTransient 网络失败抛 TypeError
}

/**
 * Call `/api{path}`: add X-API-Key and (when given) Idempotency-Key, parse JSON, and turn any non-2xx
 * into a thrown ApiError. The idempotency key is passed IN, never created here (see OrderForm).
 * 调用 `/api{path}`：加 X-API-Key 和（如果给了）Idempotency-Key，解析 JSON，非 2xx 一律抛 ApiError。
 * 幂等键由调用方传入，这里从不生成（见 OrderForm）。
 */
async function apiFetch<T>(path: string, init: RequestInit = {}, idempotencyKey?: string): Promise<T> {
  const headers = new Headers(init.headers);
  const apiKey = getApiKey();
  if (apiKey) headers.set("X-API-Key", apiKey);
  if (init.body) headers.set("Content-Type", "application/json");
  if (idempotencyKey) headers.set("Idempotency-Key", idempotencyKey);

  const res = await send(`/api${path}`, { ...init, headers });
  const text = await res.text();
  let body: unknown = undefined;
  try {
    body = text ? JSON.parse(text) : undefined;
  } catch {
    // Not JSON, e.g. the proxy's HTML error page when Go is down; handled as HTTP_<status> below.
    // 不是 JSON，比如 Go 没启动时代理返回的 HTML 错误页；下面按 HTTP_<状态码> 处理。
  }

  if (!res.ok) {
    const err = (body as ApiErrorBody | undefined)?.error;
    throw new ApiError(res.status, err?.code ?? `HTTP_${res.status}`, err?.message ?? res.statusText, err?.request_id);
  }
  return body as T;
}

/**
 * Every endpoint the page uses (TECH-SPEC §7). Each returns the parsed JSON or throws ApiError.
 * 页面用到的所有接口（TECH-SPEC §7）。成功返回解析后的 JSON，失败抛 ApiError。
 */
export const api = {
  register: (email: string) =>
    apiFetch<RegisterResult>("/auth/register", { method: "POST", body: JSON.stringify({ email }) }),
  faucet: () => apiFetch<FaucetResult>("/faucet", { method: "POST" }),
  balances: () => apiFetch<Balance[]>("/balances"),
  book: (depth = 10) => apiFetch<Book>(`/markets/BTC-USDT/book?depth=${depth}`),
  /** Public trades of the market, newest first: `{trades:[…]}` (limit 1..100). 市场公开成交，最新在前。 */
  marketTrades: (limit = 50) => apiFetch<MarketTradesResult>(`/markets/BTC-USDT/trades?limit=${limit}`),
  openOrders: () => apiFetch<Order[]>("/orders?status=open"),
  myTrades: (limit = 50) => apiFetch<Trade[]>(`/trades/mine?limit=${limit}`),
  placeOrder: (input: PlaceOrderInput, idempotencyKey: string) =>
    apiFetch<Order>("/orders", { method: "POST", body: JSON.stringify(input) }, idempotencyKey),
  cancel: (id: Id) => apiFetch<Order>(`/orders/${encodeURIComponent(id)}`, { method: "DELETE" }),
};
