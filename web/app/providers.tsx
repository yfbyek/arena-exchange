"use client";

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { retryTransient } from "@/lib/api";

/**
 * Puts one TanStack Query cache (QueryClient) in React context for the whole app. It is a client
 * component because it holds state; the server-component layout just renders it (learn/05 §7.2).
 * 把一个 TanStack Query 缓存（QueryClient）放进 React context，整个应用共用。它有 state，所以是客户端组件；
 * 服务端组件 layout 只负责渲染它（learn/05 §7.2）。
 */
export function Providers({ children }: { children: ReactNode }) {
  // useState(() => …): create the client once per tab, not on every render.
  // useState(() => …)：每个标签页只创建一次，不是每次渲染都新建。
  const [client] = useState(
    () => new QueryClient({ defaultOptions: { queries: { retry: retryTransient } } }),
  );
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}
