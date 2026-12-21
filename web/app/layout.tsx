import type { Metadata } from "next";
import type { ReactNode } from "react";
import "./globals.css";
import { Providers } from "./providers";

// <title> etc., rendered on the server. 页面标题等，在服务器上渲染。
export const metadata: Metadata = {
  title: "Arena Exchange (demo)",
  description: "Play-money BTC-USDT exchange. Demo — no real funds.",
};

/**
 * Root layout: a server component (no "use client") that renders <html>/<body> and wraps every page in
 * the client-side <Providers> (the TanStack Query cache). System fonts only, so builds need no network.
 * 根布局：服务端组件（没有 "use client"），输出 <html>/<body>，并用客户端的 <Providers>（TanStack Query 缓存）包住所有页面。
 * 只用系统字体，构建时不需要联网下载字体。
 */
export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <body>
        <Providers>{children}</Providers>
      </body>
    </html>
  );
}
