# Arena Exchange

[![CI](https://github.com/yfbyek/arena-exchange/actions/workflows/ci.yml/badge.svg)](https://github.com/yfbyek/arena-exchange/actions/workflows/ci.yml)
![Go 1.26](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)
![MySQL 8.0](https://img.shields.io/badge/MySQL-8.0-4479A1?logo=mysql&logoColor=white)
![Next.js 16](https://img.shields.io/badge/Next.js-16-000000?logo=nextdotjs)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)

> ⚠️ **Demo — no real funds.** Play money only: no real deposits, withdrawals, trading or gambling.

**A small play-money crypto exchange (BTC-USDT, limit orders) that shows a correct, concurrent money system
end to end: a double-entry MySQL ledger, a single-writer Go matching engine, batched settlement, and a live
Next.js trading page.**

![Demo: Alice registers, claims play money and rests a buy; Bob sells into it over the API; the trade reaches her page over SSE; she cancels the rest and the hold is released; reconciliation is ok](docs/screenshots/demo.gif)

*Recorded by Playwright against the real API and MySQL (`cd web && pnpm demo:gif`): Alice trades in the
browser, Bob over the API; the trade arrives by Server-Sent Events, with no reload.*

## What's interesting here

- **Found and fixed a throughput bottleneck, with numbers.** Under a 200-VU k6 crossing load the settler
  committed one transaction per trade and settled only ~10 trades/s, so 76% of orders got 503 `BUSY`.
  Batched settlement (group commit, up to 256 events per transaction) plus client-side query interpolation:
  **~250 trades/s, BUSY 76% → 12%**, 3.4× as many accepted orders. The cost is stated too: accepted-order
  p95 went from 212 to 758 ms ([benchmarks](#benchmarks)).
- **2,345 orders/s** accepted when nothing crosses (p50 60 ms), each one a durable MySQL transaction
  (hold + order row + outbox) on one laptop.
- **Books that are checked to balance.** Every balance change is one transaction whose double-entry entries sum to
  zero; a five-check reconciliation runs after tests, end-to-end runs and every load test (clean after all 8
  benchmark runs).
- **Safe under retries and races.** Namespaced idempotency keys behind a UNIQUE index (a retried order returns
  the original; a trade settles exactly once), a conditional `UPDATE … WHERE available >= ?` (100 concurrent
  holds on a balance of 50 → exactly 50 succeed), one global lock order (accounts, then orders, ascending) so
  settlement and cancels can't deadlock, and a lock-free engine: one goroutine owns the order book.
- **The API contract is tested, not just written.** [docs/openapi.yaml](docs/openapi.yaml) is the source of
  interactive docs, of a contract test that calls every endpoint and validates each response against it, and of
  the web's generated TypeScript types (CI fails if they are stale).
- **Live market data over SSE.** One hub takes one engine snapshot and one trades query every 200 ms however
  many viewers there are, encodes each change once, and drops slow clients instead of waiting for them.

## Architecture

One Go process with clear package boundaries (TECH-SPEC §1). Each package could become its own service later.
The numbers ①–④ follow one order: hold the funds, hand it to the engine, match, settle.

```mermaid
flowchart TB
  B["Browser: Next.js /trade"] -->|"REST /api/*"| N["Next.js rewrite<br/>/api/* → /v1/*"]
  N --> A
  subgraph P["cmd/exchange: one Go process"]
    A["Hertz API<br/>auth · rate limit · handlers"]
    A -->|"① hold funds"| L["ledger.PlaceOrder<br/>1 MySQL tx"]
    A -->|"② command channel"| E["engine goroutine<br/>single writer, order book"]
    E -->|"③ one ordered<br/>event channel"| S["settler goroutine<br/>batch group commit"]
    H["SSE hub<br/>every 200 ms"] -->|"book snapshot"| E
  end
  L --> DB[("MySQL 8.0<br/>journals · entries · balances<br/>orders · trades · outbox")]
  S -->|"④ ≤ 256 events per tx"| DB
  H -->|"new trades"| DB
  H -.->|"SSE: book + trades"| B
  R["recon: 5 checks<br/>after every test and load run"] --> DB
```

Requests pass request-id → access log (redacted) → auth → handler. Placing an order commits the hold first,
then sends `PlaceCmd`; cancel and book requests send `CancelCmd` / `SnapshotCmd` with a reply channel. The
engine emits `Trade` and `Cancelled` events on one channel, so the settler applies them in exactly the order
they happened. The page gets the book and trades over SSE (through the same `/api` rewrite) and polls the rest,
falling back to polling if the stream drops.

| Component | Why it exists |
|---|---|
| `pkg/money` | Amounts are `int64` in the smallest unit (USDT 6 dp, BTC 8 dp) with exact parse/format, so no float ever touches money. |
| `internal/ledger` | The only code allowed to change a balance: each operation is one transaction (journal + entries + balances + business rows + outbox), so money moves atomically and can be audited. |
| `internal/engine` | Price-time matching in one goroutine with no DB, clock or I/O: no locks, deterministic, testable without Docker, and fast. |
| `internal/settler` | Applies the engine's events to the ledger strictly in order, retrying until they succeed, so the engine never waits for MySQL and no event is skipped. |
| `internal/api` | HTTP routes, validation and one error format (`{"error":{code,message,request_id}}`): where requests become ledger calls and engine commands. |
| `internal/auth` | API-key registration and lookup; only the SHA-256 hash of a key is stored. |
| `cmd/exchange` | Wiring, startup recovery (open orders are reloaded from MySQL into the book before HTTP opens) and graceful shutdown. |
| `cmd/recon` | Reconciliation from the command line; exits 1 if the books don't balance, so it can gate a script. |
| `web/` | The `/trade` page: every number on it comes from the API; the browser only formats strings. |

## Money correctness

How each rule is enforced, and the test that proves it (Go tests run against a real MySQL, with `-race`).

| Rule | How | Proven by |
|---|---|---|
| **Double-entry, with genesis** | Every operation writes a journal whose entries sum to zero per asset. Play money is issued once from a `genesis` account, the only account allowed below zero; its negative balance equals the money in the system. | `TestEntriesSumZero`, `TestResetRestoresSeed`, `TestSettleWorkedExample` (every number of TECH-SPEC §3.3c) |
| **Integer units, tick × lot** | Price must be a multiple of the 0.01 tick and qty of the 0.0001 lot, so `quote = (price/10_000) × (qty/10_000)` is exact and can't overflow `int64` (naive `price × qty` would). The fee is 10 bps, rounded down. JSON carries decimal strings. | `TestQuote`, `TestFee`, `TestParseRejects`, `TestValidate`, `TestPlaceOrderRejectsBadNumbers` |
| **Idempotency keys** | `journals.idempotency_key` is UNIQUE and namespaced (`order:<user>:<key>`, `faucet:<user>:<date>`, `trade:<id>`, `release:<order>`). A retried order returns the original order and never holds twice; a trade settles exactly once. | `TestPlaceOrderIdempotent`, `TestPlaceOrderReplayDifferentBody`, `TestPlaceOrderKeysAreNamespaced`, `TestFaucetOncePerDay`, `TestSettleIdempotent`, `TestReleaseHoldIdempotent` |
| **Row locks, no double spend** | A hold is one conditional `UPDATE … SET available = available - ? WHERE available >= ?`: check and debit in one locked statement, no read-then-write gap. 100 concurrent holds of 1 on a balance of 50 → exactly 50 succeed. | `TestConcurrentHolds`, `TestPlaceOrderRollsBackOnInsufficient` |
| **Lock ordering, no deadlocks** | Settlement locks account rows in ascending `account_id`, then the two order rows in ascending id; release uses the same accounts-then-orders order. A rare InnoDB deadlock in `PlaceOrder` is retried once. | `TestReconCleanAfterBurst` (8 goroutines placing and settling at once), `TestRetryOnDeadlock` |
| **Reconciliation** | Five checks in one read-only snapshot: entries = balances per account and bucket; Σ entries = 0 per asset; `held` = what open orders still hold; every entry's account exists with the same asset; every journal balances on its own. Exposed as `make recon` and `GET /v1/admin/reconciliation`. | `TestReconCleanAfterBurst` (100 users, 1,000 random crossing pairs), `TestReconDetectsTamper`, `TestReconDetectsUnbalancedEntries`, `TestReconDetectsWrongAssetAndOrphanEntries`, `TestReconDetectsUnbalancedJournal` |
| **Defence-in-depth trade validation** | `SettleTrade` locks both orders and checks the engine's trade against MySQL (sides, users, limit price, both open, price between the limits, tick/lot, qty ≤ remaining) before moving money; any difference is `ErrTradeMismatch` and nothing moves. `PlaceOrder` re-validates its input even though the API already did. | `TestSettleRejectsMismatch`, `TestSettleReplayDifferentTrade`, `TestSettleRejectsFillOnCancelledOrder`, `TestPlaceOrderValidates` |
| **Backpressure without losing money** | If the engine queue is full, the API answers 503 `BUSY` and releases the already-committed hold at once (order `rejected`). | `TestPlaceOrderBusyReleasesHold`, and the crossing load test below (43,289 BUSY answers, recon clean) |

End to end, `make e2e` registers two users, crosses their orders over HTTP, checks every balance and fee,
replays an Idempotency-Key, restarts the server (the resting order comes back) and requires recon to be clean.

## Benchmarks

Measured on 2026-12-21 and 2026-12-22 on one laptop: **Apple M4 Pro, 14 cores, 24 GiB RAM**, macOS 27.2.1;
MySQL 8.0.46 in Docker (OrbStack VM, 14 CPUs, 11.7 GiB; durable commits: `innodb_flush_log_at_trx_commit=1`,
`sync_binlog=1`); Go 1.26.5; k6 v2.3.0. **k6, the API and MySQL ran on the same machine**, so k6 competes with
the system for CPU and no request crosses a real network; other builds were running at the same time, so read
single numbers as ±10%. API built with `go build` (no `-race`), default access log, fresh database per run.
Raw output: [docs/bench-k6.txt](docs/bench-k6.txt), [docs/bench-engine.txt](docs/bench-engine.txt).

**HTTP: `POST /v1/orders`** (k6 [`loadtest/orders.js`](loadtest/orders.js), 200 VUs, closed loop, 60 s; 200
users, one per VU; 1-lot limit orders around 50,000; a fresh Idempotency-Key per request). Latency covers
validation + one MySQL transaction (hold + order row + outbox) + hand-off to the engine; matching and
settlement happen after the response. **Before** = one settlement transaction per trade (commit `36c0298`);
**after** = batched settlement + client-side query interpolation (`4afb3ed`). Back-to-back runs, 2026-12-22.

| Scenario | Orders/s (all) | Accepted (201) in 60 s | 503 `BUSY` | p50 | p95 accepted | Trades settled/s during load | Recon |
|---|---|---|---|---|---|---|---|
| `CROSS=0`: nothing trades | 1,765 → **2,345** | 109,776 → 145,065 | 0% → 0% | 82 → 60 ms | 300 → 245 ms | — | ok → ok |
| default: many trades | 1,093 → 1,020 | 16,000 → **55,663** | 76.4% → **12.0%** | 146 → 61 ms | 212 → **758 ms** | ~10 → **~250** | ok → ok |

(A repeat of the crossing pair gave 15,992 → 52,727 accepted, 77.6% → 11.2% BUSY, ~9 → ~233 trades/s.)

What the numbers say:
- **The bottleneck was the single settler**, committing one transaction per trade. Under load it settled only
  ~10 trades/s (~130/s once the load stopped): each tiny transaction waited for row locks behind ~1,100 req/s of
  order holds. The event and command channels filled and the API answered 503 `BUSY` (TECH-SPEC §8).
- **The fix** ([TECH-SPEC §6.4](docs/TECH-SPEC.md), [docs/learn/08](docs/learn/08-batch-settlement.md)): the
  settler drains whatever events are already queued (up to 256, no timer) and settles them in **one
  transaction** — same order, same per-trade idempotency keys, locks taken in the global order, replies to
  cancels only after the commit, and a bad event falls back to one-by-one. Timing single statements then showed
  round trips, not fsync, dominated (a prepared statement costs two), so the driver now interpolates arguments
  client-side. Control runs: interpolation alone ≈ 13 trades/s, batching alone ≈ 126/s, both ≈ 250/s.
- **The cost is honest:** rows stay locked until a batch commits (~1 s for a full batch here), so the p95 of
  accepted orders rose from ~220 ms to ~770 ms, while the median fell and 3.4× more orders were accepted.
  BUSY is not zero: the settler still needs ~390 trades/s for this load. Recon was clean after all 8 runs.
- The `p(95)<200` threshold in the script is a target; it was not met in any run.

**Matching engine** (`BenchmarkPlace`, random limit orders around a mid price, 3 runs each):

| Path | ns/op | Orders/s |
|---|---|---|
| `book`: matcher called directly | 354.0–364.7 | 2,741,916–2,824,930 |
| `channels`: through the command and event channels, like the exchange | 485.0–501.4 | 1,994,560–2,061,671 |

## Quick start

**One command** (needs only Docker):

```bash
make demo        # builds and starts MySQL + API + web, waits until healthy → http://localhost:3000/trade
make demo-down   # stop it (data kept); ports: MYSQL_PORT / API_PORT / WEB_PORT (default 3307 / 8080 / 3000)
```

**Develop** (needs Docker, Go 1.26, Node + pnpm for the page and k6 for the load test):

```bash
make up && make migrate && make test   # MySQL on :3307, schema into arena + arena_test (wipes them), all Go tests with -race
make run                               # terminal 1: build and run the API on 127.0.0.1:8080
make web                               # terminal 2: http://localhost:3000/trade (first time: cd web && pnpm install)
make e2e                               # builds and starts its own server on :18080; needs an empty book (make migrate first)
cd web && pnpm test                    # web unit tests (Vitest)
cd web && pnpm test:e2e                # browser tests (Playwright): starts its own API + web; empty book in E2E_DB_DSN (default arena)
```

Open `/trade` in a normal and a private window to get two users: register, press Faucet (10,000 USDT + 1 BTC,
once per UTC day) and cross a buy against a sell. `NEXT_PUBLIC_MOCK=1 make web` runs the page against an
in-memory mock without Go or MySQL. Other targets: `make recon` (reconciliation report), `make loadtest`
(k6 against `make run`; then `make recon`), `make lint`, `make help`.

**API docs and live data.** [docs/openapi.yaml](docs/openapi.yaml) is the single source of truth: interactive
docs at http://127.0.0.1:8080/docs (raw YAML at `/openapi.yaml` and `/v1/docs`), a contract test checks every
response against it, and the web's TypeScript types are generated from it (`cd web && pnpm gen:api`).
`curl -N http://127.0.0.1:8080/v1/markets/BTC-USDT/stream` shows the public Server-Sent Events stream the
page uses (book and trades, TECH-SPEC §7.2). It is limited to 5 streams per TCP peer; `TRUSTED_PROXIES`
(see `.env.example`) exempts a proxy such as the web container, and `X-Forwarded-For` is never trusted.

**Rate limits.** Token buckets answer spam with 429 `RATE_LIMITED` + `Retry-After` before the handler runs (no hold, no row, no idempotency key used):
orders (place + cancel) per user, 20/s with bursts of 40; registration per client IP, 5/min (TECH-SPEC §7.4,
[docs/learn/11](docs/learn/11-rate-limiting.md)). Tune with `ORDER_RATE_PER_SEC`, `ORDER_BURST`,
`REGISTER_RATE_PER_MIN`, `REGISTER_BURST`; raise them for k6 runs (see `loadtest/orders.js`).

## Screenshots

![The /trade page on the real API: order book with depth bars, order form, balances, open orders and trades with fees](docs/screenshots/trade-live.png)

*The `/trade` page on the real API: a trader who bought into the asks and sold into the bids (four fills at the
makers' prices, 0.1% fee on the sells) and rests two orders; clicking the 50,200.00 ask filled the form.*

[Demo GIF](docs/screenshots/demo.gif) (top) · [desktop, real API](docs/screenshots/trade-live.png) (above) · [phone, 390 px wide](docs/screenshots/trade-mobile.png) ·
[mock mode](docs/screenshots/trade-mock.png). The real-API ones are taken by Playwright:
`cd web && SCREENSHOTS=1 pnpm test:e2e screenshots`, and the GIF with `cd web && pnpm demo:gif` (needs
`ffmpeg`; both on a freshly reset database).

## Project layout

```
cmd/exchange/        the server: wiring, startup recovery, graceful shutdown
cmd/recon/           reconciliation CLI
internal/api/        Hertz routes, handlers, middleware, error codes
internal/auth/       register + API-key lookup (hashed keys)
internal/engine/     order book and matching (pure Go)
internal/ledger/     accounts, faucet, place/settle/release, recon (raw SQL)
internal/settler/    engine events → ledger, in order, with retry
internal/ids/        time-ordered int64 IDs and event IDs, no external dependency
internal/testdb/     test database connection and reset
pkg/money/           Amount type, parse/format, tick/lot, quote, fee
migrations/          001_init.sql: schema + seed (assets, system accounts, genesis issuance)
deploy/              docker-compose.yml (MySQL 8.0)
web/                 Next.js /trade page
loadtest/            k6 script
scripts/e2e.sh       end-to-end check with curl
docs/                PRD, tech spec, OpenAPI, benchmark output, screenshots, learning notes
```

## Trade-offs and next steps

Built in two days on purpose: a small system that can be explained line by line. Left out, roughly in order
of value:

- **Even faster settlement.** Batching took settlement from ~10 to ~250 trades/s under load, but heavy
  crossing flow still needs ~390/s (12% BUSY remains). Next: multi-row INSERTs for entries inside a batch, then
  split settlement by account so several settlers run in parallel.
- **WAL for the engine.** Recovery rebuilds the book from MySQL, so a trade matched but not yet settled at a
  crash "never happened" (no money moved, but a user may have seen it). A write-ahead log of engine input fixes that.
- **Kafka relay for the outbox.** Every money transaction already writes an outbox row; a relay that publishes
  them is additive, with no change to money code.
- **Private push** (my orders and balances) over the market stream; today only public market data is pushed.
- **Sharded engine:** one engine goroutine per market once there is more than one pair.
- From the PRD's out-of-scope list: Redis, ClickHouse, games, a risk service, admin UI, Kubernetes, real
  market data, i18n, charts, passwords/sessions, market/IOC/post-only orders, more pairs; also a migration tool
  (golang-migrate).

## Docs

- [docs/INTERVIEW.md](docs/INTERVIEW.md): the project in 30 seconds and 2 minutes, one order traced through
  the system, the trade-offs, the hardest bugs, and likely interview questions with short answers.
- [docs/PRD.md](docs/PRD.md): what is built, for whom, and how each feature is accepted.
- [docs/TECH-SPEC.md](docs/TECH-SPEC.md): how: money model, ledger, locking, engine, failure cases, API.
- [docs/learn/](docs/learn/): twelve learning chapters (tools, Go, SQL/MySQL, goroutines and channels,
  HTTP with Hertz and database/sql, Next.js + React Query, load testing with k6, CI and Docker, batch
  settlement, SSE and OpenAPI contracts, front-end testing and UX, rate limiting), each with exercises.
- [docs/learn/08-batch-settlement.md](docs/learn/08-batch-settlement.md): how settlement went from ~10 to ~250 trades/s under load — group commit, round trips, draining a channel, the latency price.
- [docs/learn/10-frontend-testing-and-ux.md](docs/learn/10-frontend-testing-and-ux.md): Vitest, Playwright against the
  real API, lifted state, derived data and a responsive grid for the `/trade` page.
- [docs/learn/11-rate-limiting.md](docs/learn/11-rate-limiting.md): token buckets, why limit before idempotency, and
  how a bounded limiter is attacked (and hardened) when its table fills up.

The two hardest functions, `ledger.(*Ledger).ReleaseHold` and `engine.(*Book).rest`, were
written with AI assistance; the owner can explain every line and the design choices behind them.

## License

MIT, see [LICENSE](LICENSE).
