# 05 · The /trade page: Next.js, React, TypeScript, TanStack Query
# 05 · /trade 页面：Next.js、React、TypeScript、TanStack Query

> **Where this fits 本章位置：** Lane C (web). One page, `/trade`, that polls the Go API every second (PRD §5, TECH-SPEC §10). You already know JS/TS; this chapter covers what Next.js and TanStack Query add on top.
> 前端线 C。只有一个页面 `/trade`，每秒轮询 Go 接口（PRD §5，TECH-SPEC §10）。你已经会 JS/TS，本章讲 Next.js 和 TanStack Query 在此之上加了什么。
>
> Versions 版本: Node 24, pnpm 11. Code targets the current Next.js App Router and TanStack Query **v5** APIs; check `web/package.json` for the exact versions. Snippets are **illustrative** (the real files live in `web/`).
> 代码按当前 Next.js App Router 和 TanStack Query **v5** 的接口写，具体版本看 `web/package.json`。代码片段都是**示意**，真实文件在 `web/`。

---

## 1. What Next.js adds over plain React Next.js 比 React 多了什么

React is a **library**: it turns state into UI and nothing more. Routing, a dev server, bundling, server rendering and proxying you'd wire up yourself (Vite, React Router, …). Next.js is a **framework** around React that ships all of those with conventions: you put files in the right folders and it works.

React 是一个**库**，只负责把状态变成界面。路由、开发服务器、打包、服务端渲染、代理都要自己拼（Vite、React Router……）。Next.js 是包在 React 外面的**框架**，这些全都自带，并且有约定：文件放对文件夹就能用。

**Routing by folders (App Router).** Every folder under `app/` is a URL segment, and a `page.tsx` inside makes it a page: `app/trade/page.tsx` → `/trade`, `app/page.tsx` → `/`. A `layout.tsx` wraps every page below it and stays mounted while you navigate; the root `app/layout.tsx` (required) renders `<html>` and `<body>`.

**按文件夹路由（App Router）。** `app/` 下每个文件夹是一段 URL，里面放 `page.tsx` 它就成了一个页面：`app/trade/page.tsx` → `/trade`，`app/page.tsx` → `/`。`layout.tsx` 包住它下面的所有页面，切换页面时不会重新挂载；根目录的 `app/layout.tsx`（必须有）负责输出 `<html>` 和 `<body>`。

**Server vs client components.** In the App Router every component is a **server component** by default: it runs only on the server, can be `async` and read files or databases, and sends HTML but no JavaScript for itself. It **cannot** use `useState`, `useEffect`, event handlers or browser APIs. Writing `"use client"` as the first line of a file makes it, and everything it imports, a **client component**: it ships JS and becomes interactive in the browser.

**服务端组件和客户端组件。** App Router 里组件默认是**服务端组件**：只在服务器上运行，可以是 `async`，可以读文件或数据库，输出 HTML，但不会把自己的 JS 发给浏览器。它**不能**用 `useState`、`useEffect`、事件处理或浏览器 API。在文件第一行写 `"use client"`，这个文件以及它导入的所有东西就成了**客户端组件**：JS 会发到浏览器，可以交互。

Our page is all client components (TECH-SPEC §10): it holds form state, polls every second and reads the API key from `localStorage`. Only `app/layout.tsx` stays a server component.
我们的页面全是客户端组件（TECH-SPEC §10）：有表单状态、每秒轮询、从 `localStorage` 读 API key。只有 `app/layout.tsx` 保持为服务端组件。

> **Gotcha 坑：** `"use client"` does **not** mean "browser only". Client components are still rendered to HTML once on the server, then "hydrated" in the browser. So `localStorage.getItem(...)` in the component body throws `localStorage is not defined` on the server. Read it in `useEffect` (runs only in the browser, after mount) or inside a query function (§6).
> `"use client"` **不等于**「只在浏览器运行」。客户端组件也会先在服务器上渲染一次 HTML，再在浏览器里「水合」。所以在组件函数体里直接调 `localStorage.getItem(...)`，服务器上会报 `localStorage is not defined`。要在 `useEffect` 里读（只在浏览器挂载后运行），或者放在查询函数里（§6）。

---

## 2. pnpm basics pnpm 基础

pnpm is an npm replacement. It keeps one copy of each package version in a global store and hard-links it into `node_modules`, so installs are fast and use little disk. Its `node_modules` is **strict**: you can only import packages listed in your own `package.json`, so a "phantom dependency" (something that happened to be installed by another package) fails right away instead of breaking later in CI.

pnpm 是 npm 的替代品。每个包的每个版本在全局仓库只存一份，再硬链接进 `node_modules`，所以安装快、省磁盘。它的 `node_modules` 是**严格的**：只能导入自己 `package.json` 里声明过的包，「幽灵依赖」（碰巧被别的包装进来的东西）当场就报错，而不是等到 CI 才出问题。

| npm | pnpm | Note 说明 |
|---|---|---|
| `npm install` | `pnpm install` | reads `pnpm-lock.yaml` (commit it 要提交) |
| `npm install x` | `pnpm add x` | `-D` for devDependencies |
| `npm run dev` | `pnpm dev` | any script runs without `run` |
| `npx create-next-app` | `pnpm create next-app` / `pnpm dlx …` | run a package without installing it |

Recent pnpm versions don't run dependencies' install scripts unless you approve them. If `pnpm install` warns about ignored build scripts, run `pnpm approve-builds` and pick the ones you trust.
新版 pnpm 默认不跑依赖包的安装脚本，需要你批准。如果 `pnpm install` 提示有构建脚本被忽略，运行 `pnpm approve-builds`，勾选你信任的包。

```bash
pnpm create next-app web --ts --app     # scaffold (Lane C did this once)
cd web && pnpm add @tanstack/react-query
pnpm dev                                # http://localhost:3000  (or `make web` from the repo root)
```

---

## 3. The web/ layout web/ 目录结构

TECH-SPEC §10 fixes three things: one route `app/trade/page.tsx`, `next.config` rewrites, and `lib/api.ts`. The rest is the builder's call (design record §12); this is the shape to expect:
TECH-SPEC §10 定了三件事：一个路由 `app/trade/page.tsx`、`next.config` 的 rewrite、`lib/api.ts`。其他由实现者决定（设计记录 §12），大致结构如下：

```
web/
  next.config.ts          # rewrites /api/* → Go API
  package.json            # exact Next.js / TanStack Query versions
  app/
    layout.tsx            # server component: <html>, globals.css, <Providers>
    providers.tsx         # "use client": QueryClientProvider
    globals.css           # dark theme variables (global)
    page.tsx              # "/" → redirect("/trade")
    trade/
      page.tsx            # "use client": composes the panels
      trade.module.css    # scoped styles for this page
  components/             # OrderBook, OrderForm, Balances, OpenOrders, MyTrades, Header
  lib/                    # types.ts (API types) · api.ts (fetch wrapper) · queries.ts (hooks) · format.ts
```

---

## 4. Rewrites: one origin, no CORS 用 rewrite 代理：同源，不需要 CORS

```ts
// web/next.config.ts (illustrative, per TECH-SPEC §10)
import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  async rewrites() {
    return [{ source: "/api/:path*", destination: "http://localhost:8080/v1/:path*" }];
  },
};
export default nextConfig;
```

An **origin** is scheme + host + port, so `localhost:3000` (Next) and `localhost:8080` (Go) are different origins. A browser calling another origin with custom headers like `X-API-Key` first sends a "preflight" `OPTIONS`, and the Go server would have to answer with CORS headers. With the rewrite, the browser only ever calls `localhost:3000/api/balances` (same origin), and the Next server forwards it to `localhost:8080/v1/balances`. Server-to-server requests aren't subject to CORS, so the Go API needs no CORS code at all. Headers (`X-API-Key`, `Idempotency-Key`) are forwarded as-is.

**Origin（源）**是协议 + 主机 + 端口，所以 `localhost:3000`（Next）和 `localhost:8080`（Go）是不同的源。浏览器带 `X-API-Key` 这类自定义头访问别的源时，会先发一个「预检」`OPTIONS` 请求，Go 服务器就得返回 CORS 头。用了 rewrite，浏览器永远只请求 `localhost:3000/api/balances`（同源），由 Next 服务器转发到 `localhost:8080/v1/balances`。服务器之间的请求不受 CORS 限制，所以 Go 接口一行 CORS 代码都不用写。请求头（`X-API-Key`、`Idempotency-Key`）原样转发。

---

## 5. TypeScript types for the API 接口的 TypeScript 类型

Amounts and ids are **strings** in JSON (TECH-SPEC §2.4, §7). A JS `number` is a float64: `0.1 + 0.2 === 0.30000000000000004`, and integers above 2^53 silently change. `JSON.parse('{"id":1234567890123456789}').id` gives `1234567890123456800`, a different order! So the types say `string`, and the UI never does money math on them. It only formats them.

金额和 id 在 JSON 里都是**字符串**（TECH-SPEC §2.4、§7）。JS 的 `number` 是 float64：`0.1 + 0.2 === 0.30000000000000004`，超过 2^53 的整数会悄悄变掉。`JSON.parse('{"id":1234567890123456789}').id` 得到 `1234567890123456800`，变成了另一个订单！所以类型写 `string`，界面从不拿它们做金额计算，只做格式化。

```ts
// web/lib/types.ts (illustrative; field lists beyond TECH-SPEC §7 → check docs/openapi.yaml)
export type Decimal = string;   // "50000.00", "0.5000", "9500.000000"
export type Id = string;        // int64 as a string
export type Side = "buy" | "sell";
export type OrderStatus = "new" | "partially_filled" | "filled" | "cancelled";

export interface Balance { asset: "USDT" | "BTC"; available: Decimal; held: Decimal }
export interface Order { id: Id; side: Side; price: Decimal; qty: Decimal; filled_qty: Decimal; status: OrderStatus; created_at: string }
export interface Trade { id: Id; side: Side; price: Decimal; qty: Decimal; fee: Decimal; created_at: string }
export interface Book { bids: [Decimal, Decimal][]; asks: [Decimal, Decimal][] }   // [price, qty]
export interface PlaceOrderInput { side: Side; price: Decimal; qty: Decimal; client_order_id?: string }
export interface ApiErrorBody { error: { code: string; message: string; request_id: string } }
```

A string literal union like `"buy" | "sell"` is TypeScript's enum: the compiler rejects `"BUY"`. `[Decimal, Decimal][]` is an array of 2-element tuples, matching `[["50000.00","0.5000"], …]`.
`"buy" | "sell"` 这种字符串字面量联合类型就是 TS 版枚举，写成 `"BUY"` 编译器会报错。`[Decimal, Decimal][]` 是二元组数组，对应 `[["50000.00","0.5000"], …]`。

Formatting is string work too: split at the dot, add thousands separators, cut to the display precision. No `Number()` anywhere.
格式化也是纯字符串操作：按小数点拆开，整数部分加千分位，小数部分截到显示位数，全程不用 `Number()`。

```ts
// web/lib/format.ts (illustrative): formatDecimal("9500.000000", 2) → "9,500.00" (truncates, display only)
export function formatDecimal(s: string, dp: number): string {
  const [int, frac = ""] = s.split(".");
  const withCommas = int.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  return dp === 0 ? withCommas : `${withCommas}.${frac.padEnd(dp, "0").slice(0, dp)}`;
}
```

---

## 6. lib/api.ts: the one fetch wrapper 唯一的 fetch 封装

Every request goes through one function that (1) prefixes `/api`, (2) adds `X-API-Key` from `localStorage`, (3) adds `Idempotency-Key` when given, and (4) turns the error format `{"error":{"code","message","request_id"}}` into a thrown `ApiError`. Components never call `fetch` directly.

所有请求都经过一个函数：(1) 加上 `/api` 前缀；(2) 从 `localStorage` 取 `X-API-Key` 加进请求头；(3) 传了幂等键就加 `Idempotency-Key`；(4) 把错误格式 `{"error":{"code","message","request_id"}}` 变成抛出的 `ApiError`。组件从不直接调 `fetch`。

```ts
// web/lib/api.ts (illustrative)
import type { Balance, Book, Id, Order, PlaceOrderInput, Trade, ApiErrorBody } from "./types";

const KEY = "arena.apiKey";
export const getApiKey = () => localStorage.getItem(KEY);       // browser only: call from effects/handlers/queryFns
export const saveApiKey = (k: string) => localStorage.setItem(KEY, k);

export class ApiError extends Error {
  status: number; code: string; requestId?: string;
  constructor(status: number, code: string, message: string, requestId?: string) {
    super(message);
    this.status = status; this.code = code; this.requestId = requestId;
  }
}

// Retry network errors and 5xx; never retry 4xx (bad key, INSUFFICIENT_FUNDS, ...)
export const retryTransient = (count: number, err: unknown) =>
  count < 2 && !(err instanceof ApiError && err.status < 500);

async function apiFetch<T>(path: string, init: RequestInit = {}, idempotencyKey?: string): Promise<T> {
  const headers = new Headers(init.headers);
  const apiKey = getApiKey(); if (apiKey) headers.set("X-API-Key", apiKey);
  if (init.body) headers.set("Content-Type", "application/json");
  if (idempotencyKey) headers.set("Idempotency-Key", idempotencyKey);

  const res = await fetch(`/api${path}`, { ...init, headers });   // network failure → TypeError
  const text = await res.text();
  let body: unknown = undefined;
  try { body = text ? JSON.parse(text) : undefined; } catch { /* e.g. proxy error page when Go is down */ }

  if (!res.ok) {
    const err = (body as ApiErrorBody | undefined)?.error;
    throw new ApiError(res.status, err?.code ?? "HTTP_" + res.status, err?.message ?? res.statusText, err?.request_id);
  }
  return body as T;
}

export const api = {
  register:    (email: string) => apiFetch<{ user_id: Id; api_key: string }>("/auth/register", { method: "POST", body: JSON.stringify({ email }) }),
  faucet:      () => apiFetch<{ balances: Balance[] }>("/faucet", { method: "POST" }),
  balances:    () => apiFetch<Balance[]>("/balances"),
  book:        () => apiFetch<Book>("/markets/BTC-USDT/book?depth=10"),
  openOrders:  () => apiFetch<Order[]>("/orders?status=open"),
  myTrades:    () => apiFetch<Trade[]>("/trades/mine?limit=50"),
  placeOrder:  (input: PlaceOrderInput, idempotencyKey: string) =>
                 apiFetch<Order>("/orders", { method: "POST", body: JSON.stringify(input) }, idempotencyKey),
  cancelOrder: (id: Id) => apiFetch<Order>(`/orders/${id}`, { method: "DELETE" }),
};
```

**Idempotency-Key: once per click, not per attempt.** `placeOrder` *receives* the key; it never makes one. The click handler calls `crypto.randomUUID()` once (§8), so every retry of that click carries the same key and the server's UNIQUE index turns a retry into "return the original order" (TECH-SPEC §3.5). `crypto.randomUUID()` needs a secure context; `localhost` counts as one.

**幂等键：每次点击一个，不是每次尝试一个。** `placeOrder` 只*接收*键，自己从不生成。点击处理函数只调用一次 `crypto.randomUUID()`（§8），这次点击的所有重试都带同一个键，服务器的唯一索引把重试变成「返回原订单」（TECH-SPEC §3.5）。`crypto.randomUUID()` 要求安全上下文，`localhost` 算安全上下文。

---

## 7. TanStack Query

### 7.1 Why not `useEffect` + `fetch` 为什么不用 useEffect + fetch

```tsx
// The hand-rolled version (don't do this)
const [data, setData] = useState<Balance[]>(); const [error, setError] = useState<Error>();
useEffect(() => {
  let alive = true;
  const tick = () => api.balances().then(d => alive && setData(d), e => alive && setError(e));
  tick();
  const t = setInterval(tick, 1000);
  return () => { alive = false; clearInterval(t); };
}, []);
```

That already needs cleanup, a stale-response guard and two pieces of state, and it still lacks: sharing one request between components that need the same data, keeping old data on screen while refetching, pausing when the tab is hidden, retries, and a way to say "an order was placed, refresh balances, orders and book" from anywhere. TanStack Query is that missing layer: a **cache of server data** keyed by `queryKey`.

这个手写版已经要清理定时器、防过期响应、两个 state，还缺：多个组件要同一份数据时共用一个请求、重新拉取时旧数据留在屏幕上、标签页隐藏时暂停、自动重试，以及在任何地方说一句「下单了，刷新余额、订单和订单簿」。TanStack Query 补的就是这一层：一个按 `queryKey` 存放的**服务端数据缓存**。

### 7.2 QueryClientProvider

The `QueryClient` is the cache; the provider puts it in React context so any component can use it. The provider uses state and context, so it lives in its own `"use client"` file, and the server-component layout just renders it.
`QueryClient` 就是缓存；Provider 把它放进 React context，任何组件都能用。Provider 要用 state 和 context，所以单独放在一个 `"use client"` 文件里，服务端组件 layout 只负责渲染它。

```tsx
// web/app/providers.tsx (illustrative)
"use client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { retryTransient } from "@/lib/api";

export function Providers({ children }: { children: ReactNode }) {
  const [client] = useState(() =>            // useState: one client per tab, not one per render
    new QueryClient({ defaultOptions: { queries: { retry: retryTransient } } }));
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}
```

```tsx
// web/app/layout.tsx (server component: no "use client")
import "./globals.css";
import { Providers } from "./providers";
import type { ReactNode } from "react";

export const metadata = { title: "Arena Exchange (demo)" };  // <title>, rendered on the server
export default function RootLayout({ children }: { children: ReactNode }) {
  return <html lang="en"><body><Providers>{children}</Providers></body></html>;
}
```

### 7.3 useQuery: polling reads 用 useQuery 轮询读取

```ts
// web/lib/queries.ts (illustrative)
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, retryPlaceOrder, retryTransient } from "./api";
import type { Id, PlaceOrderInput } from "./types";

const POLL = { refetchInterval: 1000 } as const;   // TECH-SPEC §10: poll every second

export const useBook = () =>
  useQuery({ queryKey: ["book"], queryFn: api.book, ...POLL });               // public: no key needed
export const useBalances = (apiKey: string | null) =>
  useQuery({ queryKey: ["balances", apiKey], queryFn: api.balances, enabled: !!apiKey, ...POLL });
export const useOpenOrders = (apiKey: string | null) =>
  useQuery({ queryKey: ["orders", apiKey, "open"], queryFn: api.openOrders, enabled: !!apiKey, ...POLL });
```

- **`queryKey`** is the cache key (an array). Components using the same key share one cached result and one request. Putting `apiKey` in it means a different user never sees the previous user's cached balances.
- **`queryFn`** returns a promise and **throws** on error; our `apiFetch` already throws `ApiError`.
- **`enabled: !!apiKey`** waits until the user has a key, so we don't fire requests that will just 401.
- **`refetchInterval: 1000`** refetches every second; by default it pauses while the tab is hidden.

- **`queryKey`** 是缓存键（数组）。用同一个键的组件共享同一份结果和同一个请求。把 `apiKey` 放进去，换了用户就不会看到上一个用户缓存的余额。
- **`queryFn`** 返回 promise，出错时要**抛出**；`apiFetch` 已经会抛 `ApiError`。
- **`enabled: !!apiKey`**：等用户有了 key 再请求，不发注定 401 的请求。
- **`refetchInterval: 1000`**：每秒重新拉取；默认在标签页隐藏时暂停。

**Loading and error states.** In v5, `isPending` = "no data yet" (first load), `isError` + `error` = the last fetch failed, `isFetching` = a background refetch is running. While a poll is in flight the old `data` stays on screen, so the numbers don't flicker.
**加载和错误状态。** v5 里 `isPending` 表示「还没有数据」（首次加载），`isError` + `error` 表示最近一次拉取失败，`isFetching` 表示后台正在重新拉取。轮询进行时旧的 `data` 一直留在屏幕上，数字不会闪。

```tsx
// web/components/Balances.tsx (illustrative)
// Panel is a tiny local wrapper: <section className={styles.panel}><h2>{title}</h2>{children}</section>
"use client";
export function Balances({ apiKey }: { apiKey: string | null }) {
  const q = useBalances(apiKey);
  if (!apiKey) return <Panel title="Balances">Register to get an API key.</Panel>;
  if (q.isPending) return <Panel title="Balances">Loading…</Panel>;
  if (q.isError) return <Panel title="Balances">Error: {(q.error as Error).message}</Panel>;
  return (
    <Panel title="Balances">
      {q.data.map(b => (                                   // key: stable and unique per row
        <div key={b.asset} className={styles.row}>
          <span>{b.asset}</span>
          <span className={styles.num}>avail {formatDecimal(b.available, b.asset === "USDT" ? 2 : 4)}</span>
          <span className={styles.num}>held {formatDecimal(b.held, b.asset === "USDT" ? 2 : 4)}</span>
        </div>
      ))}
    </Panel>
  );
}
```

### 7.4 useMutation + invalidateQueries 修改数据后刷新

A **mutation** is a write (place, cancel, faucet, register). After it succeeds, `invalidateQueries` marks matching cached data stale and refetches what's on screen immediately, without waiting for the next 1 s tick. Keys match by **prefix**: `{ queryKey: ["balances"] }` also matches `["balances", "ak_…"]`.

**mutation** 是写操作（下单、撤单、领水、注册）。成功之后，`invalidateQueries` 把匹配的缓存标记为过期，并立刻重新拉取正在显示的数据，不用等下一次 1 秒轮询。键按**前缀**匹配：`{ queryKey: ["balances"] }` 也会匹配 `["balances", "ak_…"]`。

```ts
// web/lib/queries.ts (continued)
const refreshAfterWrite = (qc: ReturnType<typeof useQueryClient>) =>
  Promise.all(["balances", "orders", "book", "trades"].map(k => qc.invalidateQueries({ queryKey: [k] })));

export function usePlaceOrder() {
  const qc = useQueryClient();
  return useMutation({
    // the key comes IN with the variables, so every retry reuses it
    mutationFn: (v: { input: PlaceOrderInput; idempotencyKey: string }) => api.placeOrder(v.input, v.idempotencyKey),
    retry: retryPlaceOrder,                // same key per click; never retries BUSY (that order is already rejected) 同一次点击同一个键；BUSY 不重试（那张单已被拒）
    onSuccess: () => refreshAfterWrite(qc),
  });
}

export function useCancelOrder() {
  const qc = useQueryClient();
  return useMutation({ mutationFn: (id: Id) => api.cancelOrder(id), onSuccess: () => refreshAfterWrite(qc) });
}
```

---

## 8. React basics, only what this page needs 只讲本页需要的 React 基础

**State and controlled inputs.** `useState` holds a value that, when set, re-renders the component. A *controlled* input takes its `value` from state and writes back in `onChange`, so React state is the single source of truth. Keep price and qty as **strings** and use `type="text" inputMode="decimal"`, not `type="number"`: number inputs turn "0.0100" into a float and behave differently across locales.

**状态和受控输入。** `useState` 存一个值，一旦更新组件就重新渲染。*受控*输入框的 `value` 来自 state，`onChange` 时写回 state，React state 是唯一的数据来源。价格和数量保持**字符串**，用 `type="text" inputMode="decimal"`，不要用 `type="number"`：数字输入框会把 "0.0100" 变成浮点数，不同地区的表现也不一样。

```tsx
// web/components/OrderForm.tsx (illustrative)
"use client";
export function OrderForm({ disabled }: { disabled: boolean }) {          // props: inputs from the parent
  const [side, setSide] = useState<Side>("buy");
  const [price, setPrice] = useState("50000.00");     // strings, never numbers
  const [qty, setQty] = useState("0.0100");
  const place = usePlaceOrder();

  function onSubmit(e: React.FormEvent) {
    e.preventDefault();
    const idempotencyKey = crypto.randomUUID();                          // ONCE per click
    place.mutate({ input: { side, price, qty }, idempotencyKey });
  }

  return (
    <form onSubmit={onSubmit} className={styles.panel}>
      {(["buy", "sell"] as const).map(s => (
        <label key={s}><input type="radio" checked={side === s} onChange={() => setSide(s)} /> {s}</label>))}
      <label>Price <input value={price} onChange={e => setPrice(e.target.value)} inputMode="decimal" /></label>
      <label>Qty <input value={qty} onChange={e => setQty(e.target.value)} inputMode="decimal" /></label>
      <p className={styles.muted}>Total {previewTotal(price, qty)} USDT</p>  {/* display-only preview (TECH-SPEC §10) */}
      <button disabled={disabled || place.isPending}>{place.isPending ? "Placing…" : "Place order"}</button>
      {place.isError && <p className={styles.error}>{errorText(place.error)}</p>}
    </form>
  );
}

const errorText = (e: unknown) =>   // "INSUFFICIENT_FUNDS: … (req …)": code + request_id for debugging
  e instanceof ApiError ? `${e.code}: ${e.message}${e.requestId ? ` (req ${e.requestId})` : ""}` : String(e);
```

**Props** are a component's arguments (`disabled` above); data flows down from parent to child. **Lists need a `key`** that is stable and unique per item: an order's `id`, a book level's price. Never use the array index for live data, because when a row is inserted React would reuse the wrong DOM nodes. `{cond && <X/>}` renders `X` only when `cond` is true.

**Props** 就是组件的参数（上面的 `disabled`），数据从父组件往子组件流。**列表要给 `key`**，并且每项稳定、唯一：订单用 `id`，订单簿的档位用价格。实时数据不要用数组下标当 key，插入新行时 React 会复用错误的 DOM 节点。`{cond && <X/>}` 只在 `cond` 为真时渲染 `X`。

```tsx
// web/components/OrderBook.tsx (illustrative; assumes the API lists best price first, check openapi.yaml)
export function OrderBook() {
  const { data, isPending, isError } = useBook();
  if (isPending) return <Panel title="Order book">Loading…</Panel>;
  if (isError) return <Panel title="Order book">Book unavailable</Panel>;
  const asks = [...data.asks].reverse();     // screen: highest ask on top, best ask next to the spread
  return (
    <Panel title="Order book">
      {asks.map(([p, q]) => <Level key={"a" + p} price={p} qty={q} className={styles.ask} />)}
      <div className={styles.spread}>spread</div>
      {data.bids.map(([p, q]) => <Level key={"b" + p} price={p} qty={q} className={styles.bid} />)}
    </Panel>
  );
}
```

`OpenOrders` follows the same pattern, with a Cancel button per row: `cancel.mutate(o.id)`, disabled while `cancel.isPending && cancel.variables === o.id` (v5 exposes the variables of the running mutation).
`OpenOrders` 结构相同，每行一个撤单按钮：`cancel.mutate(o.id)`，在 `cancel.isPending && cancel.variables === o.id` 时禁用（v5 能拿到正在执行的 mutation 的参数）。

---

## 9. CSS modules and a dark theme CSS Modules 和深色主题

A file named `*.module.css` is a **CSS module**: `import styles from "./trade.module.css"` gives an object, and `className={styles.panel}` gets a hashed, unique class name, so `.panel` here never clashes with `.panel` elsewhere. Truly global styles (theme variables, `body`) go in `app/globals.css`, imported once in the root layout. No UI library (TECH-SPEC §10).

文件名是 `*.module.css` 的就是 **CSS Module**：`import styles from "./trade.module.css"` 得到一个对象，`className={styles.panel}` 会变成带哈希的唯一类名，这里的 `.panel` 不会和别处的 `.panel` 冲突。真正全局的样式（主题变量、`body`）放 `app/globals.css`，在根 layout 里导入一次。不用 UI 库（TECH-SPEC §10）。

```css
/* web/app/globals.css: theme as CSS variables (illustrative colours) */
:root { color-scheme: dark; --bg: #0b0e11; --panel: #151a21; --border: #232a33; --text: #e6e8ea;
        --muted: #8a939e; --green: #16c784; --red: #ea3943; --warn: #f0b90b; }
body  { margin: 0; background: var(--bg); color: var(--text); font-family: system-ui, sans-serif; }

/* web/app/trade/trade.module.css */
.banner { position: sticky; top: 0; z-index: 1; background: var(--warn); color: #000; text-align: center; font-weight: 600; }
.grid   { display: grid; grid-template-columns: 1fr 1fr 1fr; gap: 12px; padding: 12px; }
.bottom { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; padding: 0 12px 12px; }
.panel  { background: var(--panel); border: 1px solid var(--border); border-radius: 8px; padding: 12px; }
.num    { font-variant-numeric: tabular-nums; text-align: right; }   /* digits line up in columns */
.ask, .error { color: var(--red); }   .bid { color: var(--green); }   .muted { color: var(--muted); }
```

`color-scheme: dark` makes native inputs and scrollbars dark too. `tabular-nums` gives every digit the same width, so prices line up in a column like on a real exchange.
`color-scheme: dark` 让原生输入框和滚动条也变成深色。`tabular-nums` 让每个数字等宽，价格能像真交易所那样上下对齐。

---

## 10. From the PRD sketch to components 从 PRD 草图到组件

| PRD §5 area 区域 | Component 组件 | Data 数据 |
|---|---|---|
| DEMO banner 提示条 | `<div className={styles.banner}>` in `page.tsx` | static, always visible 常显 |
| Header: API key, Register, Faucet | `Header` | `useMutation` → `api.register` (save key) / `api.faucet` |
| ORDER BOOK 订单簿 | `OrderBook` | `useBook()`, poll 1 s |
| PLACE ORDER 下单 | `OrderForm` | `usePlaceOrder()`; Total = display-only preview |
| BALANCES 余额 | `Balances` | `useBalances(apiKey)`, poll 1 s |
| MY OPEN ORDERS 我的挂单 | `OpenOrders` | `useOpenOrders(apiKey)` + `useCancelOrder()` |
| MY TRADES 我的成交 | `MyTrades` | `api.myTrades`, poll 1 s (Exercise 1) |

```tsx
// web/app/trade/page.tsx (illustrative)
"use client";
export default function TradePage() {
  const [apiKey, setApiKey] = useState<string | null>(null);
  useEffect(() => setApiKey(getApiKey()), []);              // localStorage: browser only, after mount
  const onNewKey = (k: string) => { saveApiKey(k); setApiKey(k); };
  return (
    <main>
      <div className={styles.banner}>DEMO — NO REAL FUNDS 演示 — 非真实资金</div>
      <Header apiKey={apiKey} onNewKey={onNewKey} />
      <div className={styles.grid}>
        <OrderBook />
        <OrderForm disabled={!apiKey} />
        <Balances apiKey={apiKey} />
      </div>
      <div className={styles.bottom}>
        <OpenOrders apiKey={apiKey} />
        <MyTrades apiKey={apiKey} />
      </div>
    </main>
  );
}
```

To test PRD F12 (two users trading), open `/trade` in two different browsers, or one normal window and one private window. `localStorage` is per browser profile, so each gets its own API key.
测试 PRD F12（两个用户互相成交）：在两个不同浏览器（或一个普通窗口加一个无痕窗口）打开 `/trade`。`localStorage` 按浏览器配置隔离，所以各自有自己的 API key。

---

## Exercises 练习

**1. Build the MY TRADES panel 写出「我的成交」面板.** Add `useMyTrades(apiKey)` to `lib/queries.ts` and a `MyTrades` component that lists `Sell 0.0200 @ 50,100.00  12:01:03`. Which key should `refreshAfterWrite` already be invalidating for it?
在 `lib/queries.ts` 加 `useMyTrades(apiKey)`，写一个 `MyTrades` 组件，每行显示 `Sell 0.0200 @ 50,100.00  12:01:03`。`refreshAfterWrite` 已经在刷新的哪个键是给它准备的？

<details><summary>Answer 答案</summary>

```tsx
export const useMyTrades = (apiKey: string | null) =>
  useQuery({ queryKey: ["trades", apiKey], queryFn: api.myTrades, enabled: !!apiKey, refetchInterval: 1000 });

export function MyTrades({ apiKey }: { apiKey: string | null }) {
  const q = useMyTrades(apiKey);
  if (!apiKey || q.isPending) return <Panel title="My trades">—</Panel>;
  if (q.isError) return <Panel title="My trades">Error</Panel>;
  return (
    <Panel title="My trades">
      {q.data.map(t => (
        <div key={t.id} className={t.side === "buy" ? styles.bid : styles.ask}>
          {t.side === "buy" ? "Buy" : "Sell"} {t.qty} @ {formatDecimal(t.price, 2)}{" "}
          <span className={styles.muted}>{new Date(t.created_at).toLocaleTimeString()}</span>
        </div>
      ))}
    </Panel>
  );
}
```
The key is `["trades", apiKey]`; `refreshAfterWrite` invalidates `["trades"]`, which matches it by prefix. `key={t.id}` uses the string id, never the index.
键是 `["trades", apiKey]`；`refreshAfterWrite` 刷新 `["trades"]`，按前缀匹配到它。`key={t.id}` 用字符串 id，不用下标。
</details>

**2. Spot the double-order bug 找出重复下单的 bug.** A teammate "simplifies" the mutation to `mutationFn: (input) => api.placeOrder(input, crypto.randomUUID())` and keeps `retry: retryTransient`. What can go wrong, and how does the server see it?
同事把 mutation「简化」成 `mutationFn: (input) => api.placeOrder(input, crypto.randomUUID())`，并保留 `retry: retryTransient`。会出什么问题？服务器那边看到的是什么？

<details><summary>Answer 答案</summary>

Each retry now calls `mutationFn` again and gets a **new** key. If the first POST committed but the response was lost (timeout, proxy 502), the retry arrives with a key the server has never seen: `order:<user>:<new-uuid>` doesn't hit the UNIQUE index, so a **second order and a second hold** are created. The fix is the version in §7.4: generate the key in the click handler and pass it in the mutation variables, so all attempts of one click share one key and the server returns the original order.
每次重试都会重新调用 `mutationFn`，拿到一个**新**键。如果第一次 POST 已经提交、只是响应丢了（超时、代理 502），重试带着服务器没见过的键到达，`order:<user>:<新 uuid>` 撞不上唯一索引，于是**下了第二单、冻结了第二次**。正确做法就是 §7.4：在点击处理函数里生成键，通过 mutation 参数传进去，一次点击的所有尝试共用一个键，服务器返回原订单。
</details>

**3. An exact Total preview 精确的合计预览.** `Number(price) * Number(qty)` can show `499.99999999999994`. Write `previewTotal(price, qty)` with `BigInt`, using the same ticks × lots trick as TECH-SPEC §2.2, so `"50000.00"` × `"0.0100"` shows `500.000000`.
`Number(price) * Number(qty)` 可能显示 `499.99999999999994`。用 `BigInt` 和 TECH-SPEC §2.2 的「档数 × 手数」写 `previewTotal(price, qty)`，让 `"50000.00"` × `"0.0100"` 显示 `500.000000`。

<details><summary>Answer 答案</summary>

```ts
// "12.5" with scale 6 → 12500000n; null if not a plain decimal or too many decimals
function toUnits(s: string, scale: number): bigint | null {
  if (!/^\d+(\.\d+)?$/.test(s)) return null;
  const [int, frac = ""] = s.split(".");
  return frac.length > scale ? null : BigInt(int + frac.padEnd(scale, "0"));
}

export function previewTotal(price: string, qty: string): string {
  const p = toUnits(price, 6), q = toUnits(qty, 8);           // micro-USDT, sat
  if (p === null || q === null) return "—";
  const TEN_K = BigInt(10000);                                // BigInt() not 10000n: tsconfig target may be < ES2020
  const micro = (p / TEN_K) * (q / TEN_K);                    // ticks × lots = micro-USDT, exact
  const s = micro.toString().padStart(7, "0");
  return `${s.slice(0, -6)}.${s.slice(-6)}`;                  // 500000000n → "500.000000"
}
```
50000.00 → 50,000,000,000 micro → 5,000,000 ticks; 0.0100 → 1,000,000 sat → 100 lots; 5,000,000 × 100 = 500,000,000 micro = 500 USDT. Off-tick inputs get truncated here, but the server still rejects them with `INVALID_TICK`/`INVALID_LOT`, and this number is never sent.
50000.00 → 5,000,000 档；0.0100 → 100 手；相乘得 500,000,000 micro = 500 USDT。不在档位上的输入这里会被截断，但服务器仍会用 `INVALID_TICK`/`INVALID_LOT` 拒绝，而且这个数从不发给服务器。
</details>

---

## Cheat sheet 速查表

| I want to… 我想… | Use 用法 |
|---|---|
| add a page 加页面 | `app/<route>/page.tsx` |
| use state/effects/browser APIs 用 state 或浏览器 API | first line `"use client"`; `localStorage` only in effects/handlers/queryFns |
| call the Go API without CORS 无 CORS 调接口 | `fetch("/api/...")` + rewrite to `:8080/v1/...` |
| poll server data 轮询数据 | `useQuery({ queryKey, queryFn, refetchInterval: 1000, enabled })` |
| first load / failed / refetching | `isPending` / `isError` + `error` / `isFetching` |
| write, then refresh 写入后刷新 | `useMutation({ mutationFn, onSuccess: () => qc.invalidateQueries({ queryKey: ["balances"] }) })` |
| safe order retries 安全重试下单 | `crypto.randomUUID()` in the click handler → pass in `mutate({ …, idempotencyKey })` |
| money and ids 金额和 id | `string` always; format only; never `Number()` for math |
| form inputs 表单输入 | controlled: `value={s} onChange={e => setS(e.target.value)}`, `inputMode="decimal"` |
| render a list 渲染列表 | `items.map(x => <Row key={x.id} … />)`, never index keys for live data |
| scoped styles 局部样式 | `import styles from "./x.module.css"` → `className={styles.panel}` |

---

## How our code does it 我们的代码怎么做

Installed 实际版本: Next.js 16.5.3 (Turbopack, App Router), React 19.3, TanStack Query 5.108, TypeScript 5.9 — see `web/package.json`.

- [`web/next.config.ts`](../../web/next.config.ts): the §4 rewrite `/api/:path*` → `http://localhost:8080/v1/:path*`; `cacheComponents`/`partialPrefetching` are create-next-app 16 defaults, `devIndicators: false` only hides the dev badge. §4 的 rewrite；另两项是脚手架默认值。
- [`web/lib/types.ts`](../../web/lib/types.ts): §5's types, field-for-field from `docs/openapi.yaml`; `OrderStatus` also has `rejected`, `client_order_id` is `string | null`. 字段照 openapi，多了 `rejected` 状态。
- [`web/lib/api.ts`](../../web/lib/api.ts): §6's `apiFetch` + `ApiError`; names follow the plan (`api.cancel(id)`, `api.book(depth)`). It sends through `send()`, which is `fetch` or, when `NEXT_PUBLIC_MOCK=1`, `mockFetch` from a dynamic `import("./mock")`, so a real-API build never ships the mock. 请求经 `send()` 发出：真 `fetch` 或 mock，真接口构建里没有 mock 代码。
- [`web/lib/mock.ts`](../../web/lib/mock.ts): an in-memory exchange that returns real `Response` objects with the API's codes and error format (EMAIL_TAKEN, FAUCET_ALREADY_CLAIMED, INVALID_TICK, INSUFFICIENT_FUNDS, ORDER_NOT_OPEN…). Money is BigInt ticks × lots (TECH-SPEC §2.2), state is kept in `localStorage`, and a market maker (`mm`) refills the book every 1.5 s. 内存交易所：错误码和格式都和接口一样，金额用 BigInt，状态存 localStorage，做市商每 1.5 秒补单。
- [`web/lib/queries.ts`](../../web/lib/queries.ts): §7.3–7.4 as written (`POLL`, `apiKey` in every private `queryKey`, `refreshAfterWrite` over `balances/orders/book/trades`), plus `useMyTrades` (Exercise 1), `useRegister`, `useFaucet`. 和 §7 一样，外加练习 1 的 `useMyTrades`。
- [`web/components/OrderForm.tsx`](../../web/components/OrderForm.tsx): §8's form with one addition. The key made in `onSubmit` is remembered in a `useRef` together with the request body. If that submit ends with an unknown outcome (network error, timeout, 5xx other than BUSY) and you click again with the same body, the same key is reused, so a manual retry can't create a second order either. Automatic retries use `retryPlaceOrder`, which skips BUSY: after BUSY the key already names a `rejected` order. §8 的表单，多了一步：结果未知时（网络错、超时、非 BUSY 的 5xx）记住这次的键，同样内容再点一次就沿用，手动重试也不会重复下单；自动重试跳过 BUSY，因为这个键下的订单已被拒。
- [`web/app/trade/page.tsx`](../../web/app/trade/page.tsx): §10's page. The header is `components/KeyBar.tsx` (the plan's name for §10's `Header`) and the banner is `components/Banner.tsx`. Its `useEffect` awaits `runDemo()` from [`web/lib/demo.ts`](../../web/lib/demo.ts) before reading the key: `/trade?demo=1` (mock only) resets the mock and runs register → faucet → buy → sell through `api`, which is how [`docs/screenshots/trade-mock.png`](../screenshots/trade-mock.png) was taken. §10 的页面；`?demo=1` 只在 mock 下生效，用正常的 `api` 预置数据，截图就是这样拍的。
- Styles: `app/globals.css` (§9's variables) + one `*.module.css` per component; `components/Panel.module.css` holds the shared `.table/.num/.bid/.ask/.error` classes. 样式：全局变量 + 每个组件一个 CSS Module。

Run it 运行: `cd web && pnpm dev` calls the Go API on :8080 (`API_ORIGIN` overrides it); register with any email. `NEXT_PUBLIC_MOCK=1 pnpm dev` uses the in-memory mock instead, and then `http://localhost:3000/trade?demo=1` pre-fills a demo user. 默认调 :8080 的真接口（`API_ORIGIN` 可改）；`NEXT_PUBLIC_MOCK=1 pnpm dev` 切到 mock，这时 `?demo=1` 会预置演示数据。
