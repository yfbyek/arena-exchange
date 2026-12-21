import type { NextConfig } from "next";

// Where the Go API listens (TECH-SPEC §7, §10). Override with API_ORIGIN, e.g. to run the API on
// another port: `API_ORIGIN=http://localhost:18090 pnpm dev`. Read when the Next server starts.
// Go 接口的地址（TECH-SPEC §7、§10）。可用 API_ORIGIN 覆盖，比如接口跑在别的端口时：
// `API_ORIGIN=http://localhost:18090 pnpm dev`。在 Next 服务器启动时读取。
const API_ORIGIN = process.env.API_ORIGIN ?? "http://localhost:8080";

/**
 * Next.js config. The browser only ever calls same-origin `/api/...`; the Next server forwards it to the
 * Go API's `/v1/...`, so the Go side needs no CORS code (learn/05 §4). In mock mode (NEXT_PUBLIC_MOCK=1)
 * `lib/api.ts` never sends these requests, so the rewrite is simply unused.
 * Next.js 配置。浏览器只请求同源的 `/api/...`，由 Next 服务器转发到 Go 接口的 `/v1/...`，所以 Go 那边不用写 CORS
 * （learn/05 §4）。mock 模式下 `lib/api.ts` 不会发这些请求，rewrite 就用不上。
 */
const nextConfig: NextConfig = {
  // Scaffold defaults from create-next-app (Next 16), kept as generated.
  // create-next-app（Next 16）生成的默认项，原样保留。
  cacheComponents: true,
  partialPrefetching: true,
  // Hide the floating dev-mode "N" badge so dev screenshots show only the page.
  // 隐藏开发模式左下角的「N」浮标，开发时的截图里只有页面本身。
  devIndicators: false,
  async rewrites() {
    return [{ source: "/api/:path*", destination: `${API_ORIGIN}/v1/:path*` }];
  },
};

export default nextConfig;
