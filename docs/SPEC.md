# Project Spec — "Arena Exchange" (working name)

> A demo crypto exchange and wallet platform with a provably-fair mini-games module.
> **Play money only.** No real deposits, withdrawals, trading or gambling. The UI shows a permanent "Demo — no real funds" banner.

Owner: Benjamin Yek · Status: Draft v1 · Date: 21 Dec 2026

---

## 1. Goals

Show, in one public repo, that I can build **correct, high-concurrency money systems front to back**:

1. **Money correctness:** double-entry ledger, idempotency, holds, reconciliation. Balances always add up.
2. **Low-latency trading:** an in-memory matching engine with price-time priority.
3. **Real-time data:** live market data and a WebSocket fan-out to thousands of clients.
4. **Reliability:** outbox pattern, no lost or duplicated events, graceful restarts.
5. **Full stack:** Next.js trading UI, admin/risk tools, Kubernetes deploy, CI/CD.
6. **Measured results:** load-test numbers published in the README.

### Non-goals
- Real money, KYC providers, custody or blockchain nodes.
- Margin, futures or liquidation (possible v2).
- Mobile apps.

---

## 2. Architecture

```
                ┌──────────────────────────── Next.js Web (trading UI, admin) ───────────┐
                │                  REST (HTTPS)                 WebSocket                │
                └───────────────┬──────────────────────────────────┬─────────────────────┘
                                │                                  │
                      ┌─────────▼─────────┐                ┌───────▼────────┐
                      │   api-gateway     │                │   ws-gateway   │
                      │ (Hertz: auth,     │                │ (fan-out,      │
                      │  API keys, rate   │                │  subscriptions)│
                      │  limits, routing) │                └───────▲────────┘
                      └──┬──────┬──────┬──┘                        │ Redis pub/sub
           ┌─────────────┘      │      └──────────────┐            │
  ┌────────▼───────┐   ┌────────▼────────┐   ┌────────▼───────┐    │
  │ ledger-svc     │   │ matching-engine │   │ games-svc      │    │
  │ (MySQL, holds, │◄──┤ (in-memory book │   │ (provably-fair │    │
  │  transfers,    │   │  per pair, WAL/ │   │  dice / crash) │    │
  │  outbox)       │   │  snapshot)      │   └────────┬───────┘    │
  └────────┬───────┘   └────────┬────────┘            │            │
           │ outbox relay       │ trades/book deltas  │            │
           ▼                    ▼                     ▼            │
  ═══════════════════════════ Kafka ═══════════════════════════════╪══
           │                    │                     │            │
  ┌────────▼───────┐   ┌────────▼────────┐   ┌────────▼───────┐    │
  │ risk-svc       │   │ marketdata-svc  │   │ notifier       ├────┘
  │ (rules, audit) │   │ (Binance/OKX    │   │ (RabbitMQ →    │
  │                │   │  feeds, candles │   │  email/WS)     │
  └────────────────┘   │  → ClickHouse)  │   └────────────────┘
                       └─────────────────┘
```

**Stores:** MySQL (ledger, users, orders) · Redis (sessions, rate limits, order-book snapshot cache, pub/sub) · ClickHouse (trades, candles, audit, analytics) · Kafka (event backbone) · RabbitMQ (notifications).

---

## 3. Tech stack

| Layer | Choice |
|---|---|
| Backend | Go 1.23+, Hertz (HTTP), GORM + raw SQL for hot paths, gorilla/websocket or nhooyr |
| Frontend | Next.js (App Router), React, TypeScript, TanStack Query, lightweight-charts, next-intl (EN / 中文 / BM) |
| Data | MySQL 8, Redis 7, ClickHouse, Kafka (KRaft), RabbitMQ |
| Infra | Docker, docker-compose (dev), Kubernetes + Helm/Kustomize (deploy), GitHub Actions CI, Cloudflare Workers (edge cache for public market pages) |
| Testing | Go test + testcontainers, k6 (load), Playwright (UI smoke) |
| Observability | OpenTelemetry traces, Prometheus metrics, Grafana dashboard, structured JSON logs (no secrets) |
| AI | Small "assistant" endpoint using an LLM with tool calls over the user's own data (v1.1) |

---

## 3a. Why these choices 为什么这样选

Each choice below is something I should be able to defend in an interview.
每一项都是面试时能讲清楚"为什么"的设计决定。

### Languages and frameworks 语言与框架

| Choice | Why (EN) | 为什么（中文） | Alternative I rejected |
|---|---|---|---|
| **Go** for all backend services | Goroutines and channels make high concurrency cheap, and it compiles to a single fast binary. Most exchanges and fintechs use Go or Java/C++ for these paths. | goroutine 和 channel 让高并发很便宜；编译成单个二进制，启动快、部署简单；交易所和金融科技常用。 | Node.js: one thread per process, so CPU-heavy matching blocks the event loop. |
| **Hertz** (HTTP) | High performance (CloudWeGo/ByteDance), middleware model, and I used it in production. | 高性能，中间件机制清楚，我在生产环境用过。 | Gin: fine too, but Hertz shows depth on my CV. |
| **GORM + raw SQL** | GORM for simple CRUD speed; raw SQL with `SELECT ... FOR UPDATE` / conditional `UPDATE` for money paths, where I need full control. | 普通增删改查用 GORM 提高效率；涉及钱的关键路径用原生 SQL，完全掌控锁和条件更新。 | ORM-only: hides locking and makes races easy. |
| **Next.js + React + TypeScript** | SSR for SEO on public market pages, React for the live trading UI, TypeScript to catch bugs at compile time. | 公开行情页需要 SSR 做 SEO；交易界面实时更新用 React；TypeScript 在编译期发现错误。 | Vue: also fine; React has the larger trading-UI ecosystem. |

### Data stores 数据存储

| Choice | Why (EN) | 为什么（中文） |
|---|---|---|
| **MySQL** (ledger, orders, users) | ACID transactions and row locks — money needs strict consistency. | 钱需要强一致性：ACID 事务和行锁保证不会多扣或少扣。 |
| **Redis** | In-memory: rate limits, sessions, order-book snapshot, pub/sub for WebSocket fan-out. Microsecond reads. | 内存数据库，微秒级读写：限流、会话、订单簿快照、WebSocket 广播。 |
| **ClickHouse** | Column store built for huge append-only time series (trades, candles, audit). Aggregations over millions of rows in milliseconds. | 列式存储，专为海量时序数据设计（成交、K线、审计），百万行聚合毫秒级。 |
| **Kafka** | Durable, ordered, replayable event log. Lets services stay decoupled and lets the engine rebuild state by replaying. | 持久、有序、可回放的事件日志；服务解耦，撮合引擎可通过回放恢复状态。 |
| **RabbitMQ** | Task-style messaging with retries and dead-letter queues — good for notifications. Shows I know when to use which queue. | 任务型消息，带重试和死信队列，适合通知；体现我知道两种队列各自适用的场景。 |

### Architecture patterns 架构模式

| Pattern | Why (EN) | 为什么（中文） |
|---|---|---|
| **Double-entry ledger** | Every movement has a matching opposite entry, so totals always sum to zero and errors are detectable. Standard in banking. | 每笔资金变动都有对应的反向分录，总和恒为零，错误可被发现。银行业标准做法。 |
| **Integer amounts** | Floats can't represent 0.1 exactly; integers in the smallest unit never lose money. | 浮点数无法精确表示 0.1；用最小单位的整数存储，永远不会丢钱。 |
| **Idempotency keys** | Networks retry. The same request twice must not charge twice. | 网络会重试，同一请求发两次不能扣两次钱。 |
| **Outbox pattern** | Writing to the DB and Kafka separately can fail halfway. Writing the event in the same DB transaction, then relaying, guarantees no lost events. | 数据库和 Kafka 分开写可能只成功一半；把事件和业务写在同一个事务里，再由中继发送，保证事件不丢。 |
| **Single-writer matching engine** | One goroutine owns each order book, so there are no locks and results are deterministic. Same idea as LMAX / real exchanges. | 每个订单簿只由一个 goroutine 修改，无锁、结果确定。和 LMAX 等真实交易所的思路一致。 |
| **WAL + snapshot** | Engine state lives in memory for speed; the command log plus periodic snapshot lets it recover after a crash. | 引擎状态放内存保证速度；命令日志加定期快照，崩溃后能恢复。 |
| **Microservices (small set)** | Each service scales and fails independently (e.g. the WS gateway scales with users, the engine with pairs). Kept to ~8 so it stays buildable solo. | 各服务独立扩容、独立故障；控制在约 8 个，一个人也能完成。 |
| **Reconciliation job** | Trust, but verify: proves the books balance and catches bugs early. | 定期对账，证明账目平衡，尽早发现问题。 |

### Infra and tooling 基础设施与工具

| Choice | Why (EN) | 为什么（中文） |
|---|---|---|
| **Docker + docker-compose** | Whole stack runs locally with one command; same images in CI and K8s. | 一条命令在本地跑起整套系统；本地、CI、K8s 用同一镜像。 |
| **Kubernetes** | Industry standard for running many services; shows I can deploy, scale and do rolling restarts. | 行业标准；展示部署、扩容、滚动重启能力（我在阿里云 ACK 做过迁移）。 |
| **Cloudflare Workers** | Edge cache for public pages — fast worldwide and cheap. | 公开页面边缘缓存，全球访问快且便宜。 |
| **k6** | Scriptable load tests in JS; produces the numbers for the README. | 用 JS 写压测脚本，产出 README 里的性能数据。 |
| **testcontainers** | Integration tests against real MySQL/Kafka, not mocks. | 集成测试连接真实的 MySQL/Kafka，而不是 mock。 |
| **OpenTelemetry + Prometheus + Grafana** | Traces show where latency goes; metrics prove the system is healthy. | 链路追踪定位延迟；指标证明系统健康。 |

---

## 4. Repo layout

```
arena-exchange/
├── services/
│   ├── api-gateway/
│   ├── ledger/
│   ├── matching/
│   ├── marketdata/
│   ├── games/
│   ├── risk/
│   ├── ws-gateway/
│   └── notifier/
├── pkg/                  # shared: money, ids, kafka, config, logging, errors
├── web/                  # Next.js app (trading UI + admin)
├── deploy/
│   ├── docker-compose.yml
│   └── k8s/              # manifests / kustomize overlays (dev, demo)
├── migrations/           # MySQL + ClickHouse SQL
├── loadtest/             # k6 scripts
├── docs/
│   ├── SPEC.md           # this file
│   ├── ADR/              # architecture decision records
│   └── diagrams/
├── CLAUDE.md             # rules for Claude Code
└── Makefile
```

---

## 5. Money rules (non-negotiable)

1. **Integer amounts only.** Store amounts as `BIGINT` in each asset's smallest unit (e.g. USDT with 6 decimals, BTC with 8). Never use floats.
2. **Double-entry:** every movement is a `journal` with ≥2 `entries` whose amounts sum to **0**, per asset.
3. **Balances are derived** from entries and cached in `balances` within the **same DB transaction**.
4. **Idempotency:** every mutating request carries an `Idempotency-Key`; it's stored with a unique index, and a repeat returns the original result.
5. **Holds:** placing an order or a bet moves funds `available → held`. Fill, cancel or settle releases or consumes the hold.
6. **No negative balances**, enforced in SQL (`CHECK`, and `UPDATE ... WHERE available >= ?`).
7. **Outbox:** domain events are written to `outbox` in the same transaction. A relay publishes them to Kafka, giving at-least-once delivery, and consumers dedupe by `event_id`.
8. **Reconciliation job:** every N minutes, recompute balances from entries, compare them with `balances`, and check that system accounts sum to zero. Any mismatch → alert plus an audit record.

---

## 6. Data model (MySQL, v1)

```sql
CREATE TABLE users (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  email VARCHAR(255) NOT NULL UNIQUE,
  password_hash VARCHAR(255) NOT NULL,
  status ENUM('active','frozen') NOT NULL DEFAULT 'active',
  created_at DATETIME(6) NOT NULL
);

CREATE TABLE api_keys (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  user_id BIGINT NOT NULL,
  key_prefix CHAR(8) NOT NULL,           -- shown to user
  key_hash CHAR(64) NOT NULL UNIQUE,     -- sha256; plaintext never stored
  plan ENUM('free','pro') NOT NULL DEFAULT 'free',
  created_at DATETIME(6) NOT NULL,
  revoked_at DATETIME(6) NULL
);

CREATE TABLE assets (
  code VARCHAR(10) PRIMARY KEY,          -- 'USDT','BTC','ETH'
  scale TINYINT NOT NULL                 -- decimals
);

CREATE TABLE accounts (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  owner_type ENUM('user','system') NOT NULL,
  owner_id BIGINT NULL,                  -- user id, or NULL for system
  asset VARCHAR(10) NOT NULL,
  kind ENUM('main','fee','faucet','game_house','settlement') NOT NULL DEFAULT 'main',
  UNIQUE KEY uq_owner_asset_kind (owner_type, owner_id, asset, kind)
);

CREATE TABLE balances (
  account_id BIGINT PRIMARY KEY,
  available BIGINT NOT NULL DEFAULT 0,
  held BIGINT NOT NULL DEFAULT 0,
  version BIGINT NOT NULL DEFAULT 0,
  CHECK (available >= 0 AND held >= 0)
);

CREATE TABLE journals (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  type ENUM('faucet','hold','release','trade','fee','bet','payout','adjust') NOT NULL,
  ref_type VARCHAR(32) NOT NULL,         -- 'order','trade','bet'
  ref_id VARCHAR(64) NOT NULL,
  idempotency_key VARCHAR(64) NULL UNIQUE,
  created_at DATETIME(6) NOT NULL
);

CREATE TABLE entries (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  journal_id BIGINT NOT NULL,
  account_id BIGINT NOT NULL,
  asset VARCHAR(10) NOT NULL,
  amount BIGINT NOT NULL,                -- +credit / -debit
  bucket ENUM('available','held') NOT NULL,
  KEY idx_account (account_id, id)
);

CREATE TABLE orders (
  id BIGINT PRIMARY KEY,                 -- snowflake
  user_id BIGINT NOT NULL,
  pair VARCHAR(20) NOT NULL,             -- 'BTC-USDT'
  side ENUM('buy','sell') NOT NULL,
  type ENUM('limit','market') NOT NULL,
  price BIGINT NULL,                     -- quote units per 1 base unit (scaled)
  qty BIGINT NOT NULL,
  filled_qty BIGINT NOT NULL DEFAULT 0,
  status ENUM('new','partially_filled','filled','cancelled','rejected') NOT NULL,
  client_order_id VARCHAR(64) NULL,
  created_at DATETIME(6) NOT NULL,
  UNIQUE KEY uq_client (user_id, client_order_id)
);

CREATE TABLE trades (
  id BIGINT PRIMARY KEY,
  pair VARCHAR(20) NOT NULL,
  maker_order_id BIGINT NOT NULL,
  taker_order_id BIGINT NOT NULL,
  price BIGINT NOT NULL,
  qty BIGINT NOT NULL,
  created_at DATETIME(6) NOT NULL
);

CREATE TABLE outbox (
  event_id CHAR(26) PRIMARY KEY,         -- ULID
  topic VARCHAR(64) NOT NULL,
  key_ VARCHAR(64) NOT NULL,
  payload JSON NOT NULL,
  created_at DATETIME(6) NOT NULL,
  published_at DATETIME(6) NULL,
  KEY idx_unpublished (published_at, created_at)
);
```

ClickHouse: `trades_ch`, `candles_1m` (via materialized view → `candles_1h`), `audit_log`, `risk_events`, `game_rounds`.

---

## 7. Matching engine

- **One goroutine per pair** owns that pair's book, and commands come in through a channel. This gives single-writer ordering with no locks on the hot path.
- **Book:** price levels in two sorted structures (bids desc / asks asc, e.g. a B-tree or skip list), each level a FIFO queue. **Price-time priority.**
- **Orders:** limit (GTC, IOC, post-only), market (with a slippage cap). Self-trade prevention: cancel the taker.
- **Flow:** API → ledger places the hold (idempotent) → command sent to the engine → engine emits `TradeExecuted` / `OrderUpdated` → ledger settles trades in batches.
- **Durability:** append every accepted command to a WAL (a Kafka topic `engine.commands.<pair>`). Snapshot the book to Redis every N seconds, and on restart load the snapshot and replay the WAL from its offset.
- **Determinism:** the same command sequence always produces the same trades (unit-tested).

---

## 8. Public API (v1)

Auth: session cookie (web) or API key header `X-API-Key` (bots). Rate limits come from a Redis token bucket per key or IP, with headers `X-RateLimit-Limit/Remaining/Reset`.

| Method | Path | Notes |
|---|---|---|
| POST | `/v1/auth/register`, `/v1/auth/login` | demo accounts |
| POST | `/v1/faucet` | credits demo USDT, once per 24h |
| GET | `/v1/balances` | available + held per asset |
| POST | `/v1/orders` | requires `Idempotency-Key`, supports `client_order_id` |
| DELETE | `/v1/orders/{id}` | cancel |
| GET | `/v1/orders?status=open` | |
| GET | `/v1/trades/mine` | |
| GET | `/v1/markets` · `/v1/markets/{pair}/book` · `/candles?interval=1m` | public, edge-cacheable |
| POST | `/v1/games/dice/bet` | `{amount, target, over/under, client_seed}` |
| GET | `/v1/games/seeds` · POST `/v1/games/seeds/rotate` | provably fair |
| POST | `/v1/api-keys` · DELETE `/v1/api-keys/{id}` | plaintext shown once |
| GET | `/v1/admin/reconciliation`, `/v1/admin/risk-events` | admin role |

Errors use one format: `{ "error": { "code": "INSUFFICIENT_FUNDS", "message": "...", "request_id": "..." } }`.
OpenAPI 3 spec is generated and served at `/docs`.

### WebSocket (`/ws`)
Subscribe: `{"op":"sub","ch":"book.BTC-USDT"}`. Channels: `book.{pair}` (snapshot + deltas with sequence numbers), `trades.{pair}`, `ticker.{pair}`, `user.orders`, `user.balances` (authenticated).
A client that detects a sequence gap must resync from a fresh snapshot. Heartbeat ping every 15s, slow consumers are dropped, and each connection's send buffer has a limit.

---

## 9. Kafka topics

| Topic | Key | Producer → Consumers |
|---|---|---|
| `engine.commands.<pair>` | pair | api/ledger → matching (WAL) |
| `trades` | pair | matching → ledger (settle), marketdata, risk |
| `orders.updates` | user_id | matching → ws-gateway, ledger |
| `ledger.events` | account_id | ledger outbox → ws-gateway, risk, notifier |
| `games.rounds` | user_id | games → risk, analytics |
| `marketdata.ticks` | symbol | marketdata → ws-gateway, ClickHouse |

All consumers are **idempotent**, deduping by `event_id` in Redis with a TTL or in a processed-events table.

---

## 10. Games module (provably fair)

- For each user: `server_seed` (secret; its SHA-256 hash is shown before betting), `client_seed` (set by the user), `nonce` (+1 per bet).
- Roll = `HMAC_SHA256(server_seed, client_seed:nonce)` → first 52 bits → a number in [0, 100) with 2 decimals.
- Rotating the seed reveals the old `server_seed`, so the user can verify every past roll. There's a verification page in the UI.
- Each bet places a hold → settles to a payout or a loss in **one ledger transaction**. The house edge is configurable, e.g. 1%.
- Limits: max bet and max payout per round, and a per-user loss-velocity rule (fed to risk).

---

## 11. Risk and audit (risk-svc)

Rules run as event-stream consumers. Each hit writes to `risk_events` and can freeze the account:
- Order or bet **velocity** (> N per second per user).
- **Large transfer or payout** above a threshold → manual review hold.
- **Wash-trading heuristic:** the same user on both sides, or a ring of accounts trading together.
- **Reconciliation mismatch** → page the admin dashboard.

All admin actions go to `audit_log` (who, what, before/after).

---

## 12. Frontend (web/)

Pages: Landing · Markets list · **Trade** (order book, depth, chart, order form, open orders, trades, balances) · Wallet (faucet, ledger history) · Games (dice, seed verify) · API keys · Admin (recon status, risk events, users) · AI assistant panel (v1.1).

- Live data over a single shared WebSocket connection, using sequence-checked book updates.
- i18n: EN / 中文 / BM. SSR for the public market pages, with an edge cache through Cloudflare Workers.
- Accessible, dark mode, and mobile-responsive (no native app).

---

## 13. Testing and benchmarks

**Correctness**
- Unit tests for the matching engine, plus property tests (no crossed book after any sequence; filled qty ≤ order qty).
- **Concurrency test:** 10,000 concurrent transfers or bets across 1,000 accounts. Afterwards, Σ balances per asset equals the initial supply, and recon is clean.
- Chaos test: kill matching or ledger pods mid-load. After recovery there are no duplicate trades, no lost holds, and recon is clean.

**Load (k6), results recorded in the README with machine specs**
- Orders/sec through `POST /v1/orders` → trades, with p50/p95/p99 latency.
- Matching-engine throughput in-process (Go benchmark).
- Number of WebSocket connections held at once, plus the message rate, without dropping healthy clients.

Targets to aim for, which are **not claims** until measured: engine ≥ 50k orders/sec in-process, API p99 < 50 ms at 1k orders/sec on one node, and 10k concurrent WebSocket clients.

---

## 14. Security

- Passwords hashed with argon2id. API keys stored as hashes and shown once.
- **No secrets in logs.** A request-log middleware redacts auth headers and keys.
- CSRF protection for cookie sessions, strict CORS, input validation, and parameterized SQL only.
- Dependency scanning (govulncheck / OSV, npm audit) in CI.
- Admin endpoints require an admin role, and every admin action is audited.

---

## 15. Milestones and acceptance criteria

| Week | Deliverable | Done when |
|---|---|---|
| **1** | Ledger + auth + faucet + order placement (holds) + outbox relay; docker-compose for MySQL/Redis/Kafka | Concurrency test passes; recon job clean; OpenAPI served |
| **2** | Matching engine + trade settlement + WS gateway (book/trades/user channels) | Two bots can trade; WAL replay test passes; WS sequence/resync works |
| **3** | Market data (Binance/OKX → Kafka → ClickHouse candles) + Next.js trading UI + i18n | Live chart and book in the browser; ticker updates under 1s |
| **4** | Games module + risk-svc + admin + k6 load tests + K8s manifests + CI + README | Benchmarks published; demo deployed; Playwright smoke test green |
| 4+ | AI assistant, Cloudflare edge cache, Grafana dashboard | Nice to have |

---

## 16. README must include

1. A one-paragraph pitch, the demo link and a GIF.
2. The architecture diagram, plus why each piece exists (link to ADRs).
3. **Money-correctness section:** double-entry, idempotency, outbox, recon, and how it's tested.
4. **Benchmarks table** with real measured numbers and the machine spec.
5. Local setup in one command (`make up`).
6. Trade-offs and what I'd do next (margin, a sharded engine, multi-region).

---

## 17. Rules for Claude Code (copy into `CLAUDE.md`)

- Follow this SPEC. If a change contradicts it, update the SPEC (or add an ADR) in the same PR.
- Money: integers only, double-entry, idempotent, same-transaction outbox. Never bypass the ledger.
- Every new endpoint needs OpenAPI docs, input validation, an error-code entry and a test.
- Every new consumer must be idempotent and have a duplicate-delivery test.
- Never log secrets, API keys or full request bodies on auth routes.
- Prefer small PRs per milestone task. Run `make test` and `make lint` before committing.
- Never commit `.env`. Use `.env.example`.
- **Comments are bilingual: English first, then 中文.** Every exported function, every money path and every non-obvious decision gets a short "what + why" comment. Example:
  ```go
  // PlaceHold moves funds from available to held for an order. Idempotent by key.
  // PlaceHold 为订单冻结资金（可用 → 冻结）。同一个幂等键重复调用只生效一次。
  ```
- Write for a junior reader: explain *why*, not just *what*. See `docs/GUIDE.md`.
