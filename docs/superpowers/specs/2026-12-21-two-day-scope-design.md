# Arena Exchange — 2-day build design

Date: 2026-12-21 · Owner: Benjamin Yek · Source spec: `docs/SPEC.md` (4-week plan), `docs/GUIDE.md`

> This is the decision record. The readable versions are [PRD.md](../../PRD.md) (what/why) and
> [TECH-SPEC.md](../../TECH-SPEC.md) (how); where they add detail (genesis account, single event channel
> engine→settler, (price, order-ID) priority, error codes), they win.

## 1. Intent

A public GitHub portfolio repo that proves, in an interview, that the owner can build a
**correct, concurrent money system front to back** and explain every line of it.
There are only 2 days, so we cut SPEC's scope hard and go deep on what's left.
The owner is learning Go, SQL, Next.js and the tooling *while* building, so each part
ships with a learning chapter.

Success = by end of day 2:
- `make up && make test` works on a clean clone; the concurrency test proves no overspend.
- Two users can trade BTC-USDT in the browser; balances move correctly; recon is clean.
- README has the architecture, the money-correctness story, real k6 numbers, and "next steps".
- The owner has personally written `ReleaseHold` and `Book.rest` and can explain the whole diff.

## 2. Goals / non-goals / anti-goals

**Goals (in scope)**
- `pkg/money`: integer amounts, decimal string ↔ int parsing.
- Ledger (SPEC §5 rules 1–6 + 8): double-entry, idempotency keys, holds, settle, reconciliation.
  Outbox rows are written in the same transaction (rule 7) but **no relay** is built.
- Matching engine: one pair (BTC-USDT), limit GTC orders, price-time priority, single-writer goroutine,
  self-trade prevention (cancel taker remainder).
- HTTP API (Hertz): register, faucet, balances, place/cancel/list orders, book, my trades, recon.
- Next.js: one `/trade` page.
- k6 load test with real numbers in README.
- Learning notes `docs/learn/` + bilingual code comments (SPEC §17).

**Non-goals (go to README "Next steps")**: Kafka, outbox relay, Redis, ClickHouse, RabbitMQ, WebSocket,
games, risk-svc, admin UI, K8s, CI, market data feeds, i18n, charts, passwords/sessions, market orders,
IOC/post-only, multiple pairs, WAL.

**Anti-goals (failure even if it "works")**
- Code the owner can't explain. Size every lane so its diff is readable in one sitting.
- Any float in a money path. Any balance change outside the ledger.
- Claimed performance numbers that weren't measured.
- Over-engineering (microservices, interfaces with one implementation "for later").

## 3. Constraints

- Local toolchain present: Go 1.26, Node 24, pnpm 11, Docker 29, make, k6, gh.
- Cached Go modules: hertz v0.10.6, go-sql-driver/mysql v1.9.3, testify v1.12.1.
  Prefer the standard library for anything else (IDs: `crypto/rand`; no ulid dep).
- Downloading deps inside this repo (`pnpm install`, `go mod download`) is approved by the owner (12-21).
  Docker: use the cached `mysql:8.0` image (no pull). Host port 3306 is taken by a local mysqld → compose maps **3307**.
- Owner has 6–8 focused hours/day for both days: full learning chapters with exercises; every diff is read.
- Comments bilingual: English first, then 中文 (SPEC §17).
- Integration tests run against the docker-compose MySQL using a separate `arena_test` database
  (no testcontainers — not cached, and one fewer tool to learn). Tests skip with a clear message if MySQL is down.

## 4. Approaches considered

| Approach | Trade-off | Picked? |
|---|---|---|
| Agents write everything; owner reads notes after | Fastest, fullest; owner never struggled with the code → shallow answers in interview | No |
| Owner types the core following GUIDE; agents only scaffold/test | Deepest learning; in 2 days only the ledger gets done | No |
| **Hybrid**: 3 parallel agent lanes + learning chapter each; owner writes `ReleaseHold` and `Book.rest` against tests the agents provide; controller walks the owner through every diff before commit | Near-full speed; owner has hands-on depth on the money path and the engine | **Yes** |

Scope choice (owner picked): "deep backend + simple frontend", MySQL as the only dependency.

## 5. Architecture (decided)

One Go binary `cmd/exchange` (not microservices — explained in README as a deliberate 2-day choice;
the packages are split so they *could* become services).

```
Next.js /trade ──REST (poll 1s)──► Hertz API ──► ledger (MySQL tx) 
                                       │              ▲
                                       ▼              │ SettleTrade per trade
                              engine goroutine ──trades chan──► settler goroutine
```

Repo layout (subset of SPEC §4):
```
cmd/exchange/main.go     wires DB, ledger, engine, settler, HTTP
pkg/money/               Amount, Parse/Format
internal/ledger/         PlaceHold, ReleaseHold, SettleTrade, Faucet, Reconcile
internal/engine/         Book, Engine (pure Go, no DB, no I/O)
internal/api/            Hertz routes, middleware, error format
migrations/001_init.sql  SPEC §6 tables (users gets an api_key flow, see §6)
deploy/docker-compose.yml  MySQL 8.0 only
web/                     Next.js App Router
loadtest/orders.js
docs/learn/              learning chapters
```
Single Go module at repo root (`go.mod`), not `go.work` — simpler for one binary.

## 6. Key rules (decided)

**Units.** USDT scale 6, BTC scale 8. Tick = 0.01 USDT (price must be a multiple of 10_000 micro-USDT).
Lot = 0.0001 BTC (qty must be a multiple of 10_000 sat). Compute quote as
`(price/10_000) * (qty/10_000)` (ticks × lots) — exact, and it cannot overflow int64 within the bounds below
(plain `price*qty` overflows at e.g. 50,000 USDT × 2 BTC). Bounds: price ≤ 1,000,000 USDT, qty ≤ 100 BTC.
No rounding anywhere in matching/settlement. Validate at the API; reject otherwise.

**Auth (simplified).** `POST /v1/auth/register {email}` creates a user + accounts (USDT, BTC main) and returns
an API key once (stored as sha256 hash, SPEC §6 `api_keys`). All other calls send `X-API-Key`.
No passwords; `password_hash` column is kept nullable or set to "" — builder's call.

**Faucet.** Credits 10,000 USDT + 1 BTC from the system faucet account. Idempotency key
`faucet:<user_id>:<YYYY-MM-DD UTC>` → once per day for free.

**Order flow.**
1. API validates, requires `Idempotency-Key` header.
2. `ledger.PlaceHold`: buy holds `price*qty/1e8` USDT; sell holds `qty` BTC. Same idem key.
3. Insert `orders` row (status `new`) in the same transaction as the hold — builder may extend
   `PlaceHold` or add `PlaceOrder` wrapping both; either way one transaction.
4. Send command to engine channel; return order id (201).
5. Engine matches at **maker price**, emits `Trade{id, maker, taker, price, qty}` on a channel.
6. Settler goroutine calls `ledger.SettleTrade` (idempotent by trade id) which, in one tx:
   moves held USDT → seller available, held BTC → buyer available, **refunds buyer's price improvement**
   (held at own limit, paid at maker price), takes a 10 bps fee on the quote the seller receives
   (floor; fee → system fee account), inserts `trades`, updates both orders' `filled_qty`/`status`,
   writes outbox rows.
7. Cancel: API → engine removes the resting order → `ledger.ReleaseHold` for the unfilled remainder.
   Cancel of an unknown/filled order → 404/409.

**Engine.** Bids/asks as sorted slices of price levels, each a FIFO. Single goroutine owns the book.
Commands: Place, Cancel, Snapshot (reply channel, for `GET /book`). Deterministic; no time.Now inside
matching (timestamps passed in). Self-trade: cancel the taker's remainder.
**Restart:** rebuild the book from `orders` where status in (new, partially_filled), ordered by id —
the DB is the source of truth (stands in for SPEC's WAL; README explains).

**Settlement failure.** If `SettleTrade` returns an error, log it and retry with backoff (it's idempotent);
never drop a trade silently. (Recon will flag anything left inconsistent.)

**Reconciliation.** `GET /v1/admin/reconciliation` (guarded by an `ADMIN_KEY` env) and `make recon`:
for each account, Σ entries by bucket == balances; and per asset, Σ all entries == 0.

**Errors.** SPEC §8 format `{error:{code,message,request_id}}`. Middleware: request id → logging
(redact `X-API-Key`) → auth → handler. No rate limiting.

**OpenAPI.** Hand-written `docs/openapi.yaml`, served at `/docs` as static file. (Generator = stretch.)

## 7. Frontend (decided)

`web/` Next.js App Router + TypeScript + TanStack Query. One page `/trade`:
API-key box (register button, key saved in localStorage) · faucet button · balances (available/held) ·
order form (buy/sell, price, qty) · order book (top 10 levels each side) · my open orders with cancel ·
my recent trades. Polling every 1s. Dark theme, plain CSS modules; no UI library.
Permanent banner "Demo — no real funds". Dev proxy `/api → localhost:8080`.

## 8. Tests (decided)

- `pkg/money`: table tests (GUIDE Step 4 cases).
- Ledger, against MySQL: concurrent holds (50 balance, 100 goroutines → exactly 50), idempotent repeat,
  ReleaseHold, SettleTrade incl. price improvement + fee, recon clean after a random burst of
  1,000 trades across 100 accounts (Σ supply unchanged).
- Engine (pure unit): price-time priority, partial fills, cancel, self-trade, determinism
  (same commands → same trades), property test: book never crossed, filled ≤ qty.
- API: one happy-path test per endpoint + missing Idempotency-Key.
- k6: `orders.js` (200 VUs, 60s) — numbers + machine spec into README.

## 9. Owner-written code

Agents leave these as stubs returning `errors.New("TODO: you write this")` with full tests and a hint block
in the learning chapter; the owner implements them, controller reviews:
1. `ledger.ReleaseHold` (held → available; mirror of PlaceHold's 5 steps).
2. `engine.(*Book).rest(o)` — insert a resting order into the right level keeping price-time priority.

Until the owner finishes them, other lanes must not be blocked: on day 1 the lane agent writes a reference
implementation to make its own tests pass, then saves it to a git-ignored `*.reference.go.txt` and puts the stub back
before handing over. Fallback: if a function isn't done by **day 2, 12:00**, restore the reference and the owner
explains it line by line instead.

## 10. Build plan shape (detailed plan comes next)

- **Lane 0 (controller, ~1h, sequential):** repo, `go.mod`, compose, migration, `pkg/money`, Makefile,
  shared types (`internal/ledger` function signatures, `internal/engine` command/trade types), `docs/openapi.yaml`
  draft. This is the contract the parallel lanes build against.
- **Day 1, parallel:** A = ledger + tests + recon · B = engine + tests · C = Next.js page against openapi with a mock.
  Owner: learning chapters 00–02 then `ReleaseHold`.
- **Day 2:** D = API + settler + wiring (needs A, B) · C connects to real API · owner writes `Book.rest`
  · k6 + README · owner reviews diffs · push to GitHub.

Each lane delivers: code + tests + one `docs/learn/NN-*.md` chapter (bilingual, Node.js comparisons where
useful, 1–2 hands-on exercises). Chapters: 00 tools (git, Docker, make, go modules) · 01 Go basics via
`pkg/money` · 02 SQL & transactions via ledger · 03 goroutines & channels via engine · 04 HTTP with Hertz ·
05 Next.js + React Query · 06 load testing with k6.

## 11. Review, commits, publishing

- Lanes commit locally when their tests pass; they don't wait on the owner's review.
- The owner reads every diff with the controller before publishing; that's the final gate.
- After the owner says "push", the controller creates a **public** GitHub repo `arena-exchange` with `gh` and pushes.
- `docs/SPEC.md` and `docs/GUIDE.md` are copied from the owner's originals as-is (CV claims intended to be public).
- LICENSE: MIT.

## 12. Left to the builder

Internal naming, file split within a package, test helper design, CSS details, exact k6 thresholds,
whether `PlaceOrder` wraps `PlaceHold` or extends it (must stay one transaction), ID generation scheme
(snowflake-ish int64 for orders/trades, 26-char random for outbox event_id).
