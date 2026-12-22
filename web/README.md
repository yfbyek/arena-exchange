# Arena Exchange — web

The `/trade` page (Next.js App Router + TanStack Query). Demo — no real funds.
`/trade` 交易页（Next.js App Router + TanStack Query）。演示，非真实资金。

```bash
pnpm install
pnpm dev            # http://localhost:3000/trade (or `make web` from the repo root)
pnpm lint && pnpm build
pnpm test           # Vitest unit tests for lib/ 单元测试
pnpm test:e2e       # Playwright against the real Go API + MySQL (see playwright.config.ts) 浏览器测试
```

- By default (`.env.development`: `NEXT_PUBLIC_MOCK=0`) the page calls the Go API through the `/api` rewrite in
  `next.config.ts`. The rewrite target is `API_ORIGIN` (default `http://localhost:8080`), e.g.
  `API_ORIGIN=http://localhost:18090 pnpm dev --port 3001` for an API on another port.
  默认（`.env.development` 里 `NEXT_PUBLIC_MOCK=0`）经 `next.config.ts` 的 `/api` 代理调用 Go 接口。代理目标是
  `API_ORIGIN`（默认 `http://localhost:8080`），接口在别的端口时比如 `API_ORIGIN=http://localhost:18090 pnpm dev --port 3001`。
- `NEXT_PUBLIC_MOCK=1 pnpm dev` serves the API from the in-memory mock in `lib/mock.ts` (no Go or MySQL needed);
  `/trade?demo=1` then resets the mock and pre-fills a user, a faucet claim, one buy and one sell.
  `NEXT_PUBLIC_MOCK=1 pnpm dev` 用 `lib/mock.ts` 的内存 mock 代替接口（不需要 Go 和 MySQL）；这时 `/trade?demo=1` 会重置
  mock 并预置一个用户、一次领水、一张买单和一张卖单。

Walkthrough 讲解: `docs/learn/05-nextjs-react-query.md`, tests and UX 测试和体验: `docs/learn/10-frontend-testing-and-ux.md`.
