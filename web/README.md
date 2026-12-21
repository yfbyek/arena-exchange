# Arena Exchange — web

The `/trade` page (Next.js App Router + TanStack Query). Demo — no real funds.
`/trade` 交易页（Next.js App Router + TanStack Query）。演示，非真实资金。

```bash
pnpm install
pnpm dev            # http://localhost:3000/trade (or `make web` from the repo root)
pnpm lint && pnpm build
```

- `NEXT_PUBLIC_MOCK=1` (the default in `.env.development`) serves the API from the in-memory mock in
  `lib/mock.ts`; `/trade?demo=1` resets the mock and pre-fills a user, a faucet claim, one buy and one sell.
  `NEXT_PUBLIC_MOCK=1`（`.env.development` 的默认值）用 `lib/mock.ts` 的内存 mock 代替接口；`/trade?demo=1` 会重置
  mock 并预置一个用户、一次领水、一张买单和一张卖单。
- `NEXT_PUBLIC_MOCK=0 pnpm dev` calls the Go API on `:8080` through the `/api` rewrite in `next.config.ts`.
  `NEXT_PUBLIC_MOCK=0 pnpm dev` 经 `next.config.ts` 的 `/api` 代理调用 `:8080` 上的 Go 接口。

Walkthrough 讲解: `docs/learn/05-nextjs-react-query.md`.
