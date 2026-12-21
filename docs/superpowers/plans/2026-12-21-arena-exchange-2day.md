# Arena Exchange (2-day build) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A play-money BTC-USDT exchange — double-entry MySQL ledger, in-memory matching engine, Hertz API, one Next.js page, k6 numbers — that the owner can explain line by line.

**Architecture:** One Go binary (`cmd/exchange`). HTTP handlers write orders+holds in one MySQL transaction, then send commands to a single engine goroutine; the engine emits trade/cancel events on one ordered channel to a single settler goroutine that applies them to the ledger. Recovery rebuilds the book from open orders in MySQL.

**Tech Stack:** Go 1.26, Hertz v0.10.6, database/sql + go-sql-driver/mysql v1.9.3, testify v1.12.1, MySQL 8.0 (docker-compose), Next.js App Router + TypeScript + TanStack Query v5 (pnpm), k6.

**Spec:** `docs/TECH-SPEC.md` (how) and `docs/PRD.md` (what/acceptance). Decision record: `docs/superpowers/specs/2026-12-21-two-day-scope-design.md`. Executors read TECH-SPEC before any task; section refs below (§n) point into it.

## Global Constraints

- Module path `github.com/yfbyek/arena-exchange`; single `go.mod` at repo root; `go 1.26`.
- Go deps: only hertz v0.10.6, go-sql-driver/mysql v1.9.3, testify v1.12.1 (+ their transitive deps). Everything else stdlib. **Lanes never run `go mod tidy` or `go get`** — Task 0.1 adds all three; tidy runs once at merge time.
- MySQL: image `mysql:8.0`, host port **3307**, DBs `arena` and `arena_test`, root password `root` (dev only).
- Money: `int64` in smallest unit; USDT scale 6, BTC scale 8; tick `10_000` (0.01 USDT); lot `10_000` (0.0001 BTC); max price `1_000_000_000_000` (1,000,000 USDT); max qty `10_000_000_000` (100 BTC); `quote = (price/10_000)*(qty/10_000)`; fee = `quote*10/10_000` (floor), paid by seller to the `fee` account. No `float64` anywhere in Go money paths.
- JSON: amounts and IDs are **strings**; prices formatted to 2 dp, qty to 4 dp, balances to asset scale. Errors `{"error":{"code","message","request_id"}}` with the codes in §7.
- Comments: every exported identifier and every money path gets a bilingual comment, English first then 中文 (SPEC §17).
- Owner-written functions: `ledger.(*Ledger).ReleaseHold` and `engine.(*Book).rest`. The lane writes a reference body to pass its tests, saves it as git-ignored `<file>.reference.go.txt`, then replaces the body with `return errors.New("TODO(owner): implement ReleaseHold")` / `panic("TODO(owner): implement rest")` before handing over. Fallback: restore reference at Day 2 12:00.
- Parallel lanes work in git worktrees `../arena-exchange-lane-{a,b,c}` on branches `lane-a/b/c`, touch only their own directories, and commit there. The controller merges.
- Every lane appends a "How our code does it 我们的代码怎么做" section (file links + 5–15 lines) to its learning chapter in `docs/learn/`.
- No network except `pnpm install`/`pnpm create` in `web/` and Go module download already approved; nothing is pushed until the owner says "push".

## Review Focus

1. **Buy partially filled at a better price, then cancelled** → release = `limitTicks × remainingLots`, order `held_remaining` ends at 0, account `held` returns to 0, recon clean. Test: Task O1 `TestReleaseAfterPartialFillAtBetterPrice`.
2. **Malformed amount strings** (`"-1"`, `"+1"`, `" 1"`, `"1e3"`, `"1."`, `".5"`, `"1,000"`, `""`, `"0"`) → `INVALID_REQUEST`/`OUT_OF_BOUNDS`, never a panic or a silent 0. Accept only `^\d+(\.\d+)?$`. Test: Task 0.3 `TestParseRejects`, Task D3 `TestPlaceOrderRejectsBadNumbers`.
3. **Cancel someone else's order** → 404 `ORDER_NOT_FOUND` (don't reveal it exists), funds untouched. Test: Task D3 `TestCancelOtherUsersOrder`.
4. **Same Idempotency-Key, different body** → returns the original order unchanged (200), no second hold; documented in openapi. Test: Task A2 `TestPlaceOrderReplayDifferentBody`.
5. **Settler hits a DB error** → retries with backoff, never drops or reorders the event; a later CancelledEvent is not applied before the failing TradeEvent succeeds. Test: Task D1 `TestSettlerRetriesInOrder`.

---

## Lane 0 — Foundation (controller, sequential, Day 1 AM)

### Task 0.1: Repo, tooling, MySQL

**Files:** Create `go.mod`, `.gitignore`, `.env.example`, `Makefile`, `deploy/docker-compose.yml`, `LICENSE` (MIT, "Benjamin Yek"), `README.md` (stub: pitch + "Demo — no real funds" + `make up`), `CLAUDE.md` (SPEC §17 + Global Constraints above).

- [ ] **Step 1:** `git init -b main`; `.gitignore` has `.env`, `bin/`, `web/node_modules/`, `web/.next/`, `*.reference.go.txt`, `.DS_Store`.
- [ ] **Step 2:** `go mod init github.com/yfbyek/arena-exchange`; `go get github.com/cloudwego/hertz@v0.10.6 github.com/go-sql-driver/mysql@v1.9.3 github.com/stretchr/testify@v1.12.1`.
- [ ] **Step 3:** compose: service `mysql`, image `mysql:8.0`, ports `3307:3306`, env `MYSQL_ROOT_PASSWORD=root`, `MYSQL_DATABASE=arena`, volume `mysql-data`, healthcheck `mysqladmin ping -proot`.
- [ ] **Step 4:** Makefile targets exactly as §11 plus `migrate`, `e2e`; `.env.example` with `DB_DSN=root:root@tcp(127.0.0.1:3307)/arena?parseTime=true&multiStatements=true`, `TEST_DB_DSN` (same, `arena_test`), `HTTP_ADDR=:8080`, `ADMIN_KEY=change-me`.
- [ ] **Step 5:** Run `make up && docker compose -f deploy/docker-compose.yml ps` → mysql `healthy`.
- [ ] **Step 6:** Commit `chore: scaffold repo, compose, makefile`.

### Task 0.2: Schema + seed

**Files:** Create `migrations/001_init.sql`.

- [ ] **Step 1:** SPEC §6 tables with every change in §4's table (genesis kind, `allow_negative` + CHECK, `idempotency_key VARCHAR(128)`, `orders.held_remaining`, `trades.buyer_user_id/seller_user_id/fee`, nullable `password_hash`, `accounts.owner_id NOT NULL DEFAULT 0` for system accounts). Add `orders` index `(status, id)` and `trades` indexes `(buyer_user_id, id)`, `(seller_user_id, id)`.
- [ ] **Step 2:** Seed: assets; six system accounts (genesis/faucet/fee × USDT/BTC) with balances rows (genesis `allow_negative=TRUE`); one `adjust` journal with idempotency key `seed:issuance` and four entries (faucet +1e15 USDT micro / genesis −1e15; faucet +1e13 sat / genesis −1e13), balances matching.
- [ ] **Step 3:** `make migrate` drops+creates `arena` and `arena_test` and applies the file to both via `docker compose -f deploy/docker-compose.yml exec -T mysql mysql -uroot -proot <db> < migrations/001_init.sql`. Register returns 201, faucet 200 without Idempotency-Key (TECH-SPEC §7).
- [ ] **Step 4:** Verify: `SELECT asset, SUM(amount) FROM entries GROUP BY asset` → both 0; inserting a balances row with `available=-1, allow_negative=FALSE` fails with CHECK error 3819.
- [ ] **Step 5:** Commit `feat(db): initial schema with genesis issuance`.

### Task 0.3: `pkg/money`

**Files:** Create `pkg/money/money.go`, `pkg/money/money_test.go`.

**Produces:**
```go
type Amount = int64 // alias keeps arithmetic simple at call sites
const (USDTScale = 6; BTCScale = 8; Tick int64 = 10_000; Lot int64 = 10_000
       MaxPrice int64 = 1_000_000_000_000; MaxQty int64 = 10_000_000_000; FeeBps int64 = 10)
var ErrInvalidNumber, ErrTooManyDecimals, ErrInvalidTick, ErrInvalidLot, ErrOutOfBounds error
func Parse(s string, scale int) (int64, error)
func Format(v int64, scale int) string           // Format(12_500_000, 6) == "12.500000"
func FormatPrice(v int64) string                  // 2 dp: "50000.00"
func FormatQty(v int64) string                    // 4 dp: "0.5000"
func ValidatePrice(p int64) error                 // >0, ≤MaxPrice, multiple of Tick
func ValidateQty(q int64) error                   // >0, ≤MaxQty, multiple of Lot
func Quote(price, qty int64) int64                // (price/Tick)*(qty/Lot)
func Fee(quote int64) int64                       // quote*FeeBps/10_000
```

- [ ] **Step 1: Tests** — `TestParse` table: `("1.000001",6)→1000001`, `("12.5",6)→12_500_000`, `("0.0001",8)→10_000`, `("50000",6)→50_000_000_000`; `TestParseRejects`: `"1.0000001"`→`ErrTooManyDecimals`; `"-1","+1"," 1","1e3","1.",".5","1,000",""`→`ErrInvalidNumber`; value overflowing int64 → `ErrInvalidNumber`. `TestFormat` round-trips; `FormatPrice(50_000_000_000)=="50000.00"`, `FormatQty(50_000_000)=="0.5000"`. `TestQuote`: `Quote(50_000_000_000, 50_000_000)==25_000_000_000`; `Quote(MaxPrice, MaxQty)==1e14`. `TestFee`: `Fee(24_500_000_000)==24_500_000`; `Fee(9_999)==9`. `TestValidate`: price `50_000_005_000`→`ErrInvalidTick`, qty `1`→`ErrInvalidLot`, 0 and Max+Tick → `ErrOutOfBounds`.
- [ ] **Step 2:** `go test ./pkg/money/` → FAIL (undefined).
- [ ] **Step 3:** Implement with `strings.Cut` + `strconv.ParseInt`; overflow-check `whole*10^scale`.
- [ ] **Step 4:** `go test ./pkg/money/ -race` → PASS.
- [ ] **Step 5:** Commit `feat(money): integer amounts, tick/lot, quote, fee`.

### Task 0.4: Shared contracts (types only) + test DB helper

**Files:** Create `internal/ids/ids.go`(+test), `internal/engine/types.go`, `internal/ledger/types.go`, `internal/testdb/testdb.go`, `docs/openapi.yaml`.

**Produces:**
```go
// internal/ids
func NewID() int64        // ms<<12 | seq; monotonic within process, safe for concurrent use
func NewEventID() string  // 26 chars, Crockford base32 from crypto/rand

// internal/engine/types.go
type Side uint8; const (Buy Side = 1; Sell Side = 2)
type Order struct{ ID, UserID int64; Side Side; Price, Remaining int64 }
type PlaceCmd struct{ Order Order }
type CancelCmd struct{ OrderID, UserID int64; Reply chan CancelResult }
type CancelResult struct{ Err error }               // nil, ErrNotFound, or error from ReleaseHold
type SnapshotCmd struct{ Depth int; Reply chan BookView }
type BookView struct{ Bids, Asks []LevelView }      // LevelView{Price, Qty int64}
type Event interface{ isEvent() }
type TradeEvent struct{ TradeID, MakerOrderID, TakerOrderID, BuyerUserID, SellerUserID,
    BuyOrderID, SellOrderID, BuyLimitPrice, Price, Qty int64 }
type CancelledEvent struct{ OrderID, UserID int64; Side Side; LimitPrice, RemainingQty int64
    Reason string /* "user" | "self_trade" */; Reply chan CancelResult /* nil for self_trade */ }
var ErrNotFound error

// internal/ledger/types.go
var ErrInsufficientFunds, ErrFaucetClaimed, ErrOrderNotFound, ErrOrderNotOpen error
type PlaceOrderInput struct{ OrderID, UserID int64; Side string /* "buy"|"sell" */
    Price, Qty int64; ClientOrderID, IdemKey string }
type Order struct{ ID, UserID int64; Side string; Price, Qty, FilledQty, HeldRemaining int64
    Status, ClientOrderID string; CreatedAt time.Time }
type Trade struct{ ID, BuyOrderID, SellOrderID, BuyerUserID, SellerUserID, MakerOrderID,
    TakerOrderID, BuyLimitPrice, Price, Qty int64 }
type Release struct{ OrderID, UserID int64; Side string; LimitPrice, RemainingQty int64; Reason string /* "user" | "self_trade" → status cancelled; "rejected" → status rejected */ }
type Balance struct{ Asset string; Available, Held int64 }
type MyTrade struct{ ID int64; Side string; Price, Qty, Fee int64; CreatedAt time.Time }
type ReconReport struct{ OK bool; Mismatches []string }

// internal/testdb
func Open(t *testing.T) *sql.DB   // TEST_DB_DSN or default; t.Skip("MySQL not reachable on :3307 — run make up && make migrate") if ping fails
func Reset(t *testing.T, db *sql.DB) // truncate all non-seed rows, restore seed balances
```

- [ ] **Step 1:** `ids` tests: 10,000 `NewID` from 8 goroutines are unique and each goroutine's sequence is increasing; `len(NewEventID())==26`.
- [ ] **Step 2:** Implement; `go test ./internal/ids/ -race` → PASS; `go build ./...` → OK.
- [ ] **Step 3:** `docs/openapi.yaml`: every endpoint, body, response and error code in §7; note on Idempotency-Key replay behaviour (Review Focus 4).
- [ ] **Step 4:** Commit `feat: shared contracts, ids, test db helper, openapi`. Create worktrees: `git worktree add ../arena-exchange-lane-{a,b,c} -b lane-{a,b,c}`.

---

## Lane A — Ledger (agent, Day 1 PM, worktree `lane-a`, touches `internal/ledger/` + `docs/learn/02`)

**Consumes:** `pkg/money`, `internal/ids`, `internal/testdb`, `ledger/types.go`. Read TECH-SPEC §3–§4 and GUIDE Step 5–6.

### Task A1: Core helpers, accounts, faucet, balances

**Files:** `internal/ledger/ledger.go`, `tx.go`, `accounts.go`, `faucet.go`, `*_test.go`.

**Produces:**
```go
func New(db *sql.DB) *Ledger
func (l *Ledger) CreateUserAccounts(ctx context.Context, tx *sql.Tx, userID int64) error // USDT+BTC main + balances rows
func (l *Ledger) Faucet(ctx context.Context, userID int64, now time.Time) error          // key faucet:<uid>:<UTC date>
func (l *Ledger) Balances(ctx context.Context, userID int64) ([]Balance, error)          // USDT then BTC
// unexported helpers the owner will reuse in ReleaseHold — keep names exactly:
func insertJournal(ctx, tx *sql.Tx, typ, refType, refID, idemKey string) (journalID int64, dup bool, err error)
func lockAccounts(ctx, tx *sql.Tx, accountIDs ...int64) error   // SELECT … FOR UPDATE, ascending id (§3.6)
func move(ctx, tx *sql.Tx, journalID, accountID int64, asset, bucket string, delta int64) error // entry + balances update; delta 0 → no-op (RowsAffected trap, TECH-SPEC §3.7); negative delta on available uses WHERE available >= ? → ErrInsufficientFunds
func writeOutbox(ctx, tx *sql.Tx, typ string, key string, payload any) error
func (l *Ledger) accountID(ctx, q querier, userID int64, asset string) (int64, error)
```
- [ ] **Step 1: Tests** — `TestFaucetCredits` (10,000 USDT + 1 BTC; faucet account down by same); `TestFaucetOncePerDay` (second call same UTC day → `ErrFaucetClaimed`, balances unchanged; next day OK); `TestEntriesSumZero` after faucet.
- [ ] **Step 2:** Run → FAIL. **Step 3:** Implement. **Step 4:** `go test ./internal/ledger/ -race -count=1` → PASS. **Step 5:** Commit.

### Task A2: PlaceOrder (hold + order row, one tx)

**Produces:** `func (l *Ledger) PlaceOrder(ctx context.Context, in PlaceOrderInput) (o Order, replay bool, err error)` — journal key `order:<uid>:<IdemKey>`; buy holds `money.Quote(price, qty)` USDT, sell holds `qty` BTC; `held_remaining` = that amount; status `new`; outbox `OrderPlaced`. Replay → loads order by journal `ref_id`, `replay=true`.
Also: `UserOrders(ctx, userID int64, status string) ([]Order, error)` (`"open"` = new+partially_filled), `OpenOrders(ctx) ([]Order, error)` (all users, `ORDER BY id`, for recovery), `OrderByID(ctx, id, userID int64) (Order, error)` (`ErrOrderNotFound` if not this user's).

- [ ] **Step 1: Tests** — `TestConcurrentHolds` (GUIDE Step 6 adapted: user with 50 lots' worth of USDT for orders of 1 lot at price 1.00, 100 goroutines distinct keys → exactly 50 OK, rest `ErrInsufficientFunds`; available 0, held = 50 orders' quote); `TestPlaceOrderIdempotent` (same key twice → one journal, `replay=true`, same order ID); `TestPlaceOrderReplayDifferentBody` (same key, different price → original order returned, one hold); `TestPlaceOrderRollsBackOnInsufficient` (no orders row, no journal left).
- [ ] **Steps 2–5:** FAIL → implement → PASS (`-race`) → commit.

### Task A3: SettleTrade

**Produces:** `func (l *Ledger) SettleTrade(ctx context.Context, t Trade) error` — key `trade:<id>`; dup → nil. Locks the up-to-5 accounts ascending. Entries exactly as §3.3(c) (skip zero rows): buyer USDT held −`Quote(BuyLimitPrice,Qty)`, buyer USDT available +refund, seller USDT available +`quote−fee`, fee USDT +fee, seller BTC held −qty, buyer BTC available +qty. Inserts `trades` row; updates both orders: `filled_qty += qty`, `held_remaining -=` (buy: `Quote(BuyLimitPrice,Qty)`, sell: qty), status via `CASE WHEN status='cancelled' THEN 'cancelled' WHEN filled_qty+? = qty THEN 'filled' ELSE 'partially_filled' END`, assigned **before** `filled_qty` in the SET list (left-to-right trap, TECH-SPEC §3.7). Outbox `TradeSettled`. Also `UserTrades(ctx, userID int64, limit int) ([]MyTrade, error)`.

- [ ] **Step 1: Tests** — `TestSettleWorkedExample` (Alice buy 0.5 @ 50,000 taker, Bob sell 0.5 @ 49,000 maker → Alice USDT avail +500 refund, held 0; Bob USDT avail +24,475.5; fee +24.5; Alice BTC +0.5; Bob BTC held 0; orders filled, held_remaining 0); `TestSettleIdempotent` (twice → one trades row); `TestSettlePartial` (2 fills of 0.25 → partially_filled then filled); `TestSettleKeepsCancelled` (order status cancelled stays cancelled).
- [ ] **Steps 2–5:** FAIL → implement → PASS → commit.

### Task A4: Reconcile + random-burst proof

**Produces:** `func (l *Ledger) Reconcile(ctx context.Context) (ReconReport, error)` — the three checks of §3.7 (check 3 = per account Σ `held_remaining` of open orders == `balances.held`). `cmd/recon/main.go` prints the report, exit 1 if not OK.

- [ ] **Step 1: Tests** — `TestReconCleanAfterBurst` (100 users fauceted, 1,000 random crossing order pairs placed+settled via a test-only helper that builds Trade from two orders; Σ per asset unchanged; `OK==true`); `TestReconDetectsTamper` (manually `UPDATE balances SET available=available+1` → `OK==false`, mismatch names the account).
- [ ] **Steps 2–5:** FAIL → implement → PASS → commit.

### Task A5: ReleaseHold reference → stub (hand-off to owner)

**Produces:** `func (l *Ledger) ReleaseHold(ctx context.Context, r Release) error` — key `release:<order_id>`; dup → nil; amount = buy: `Quote(LimitPrice, RemainingQty)` USDT, sell: `RemainingQty` BTC; `move` held −amt / available +amt; order `status='cancelled'`, `held_remaining=0`; outbox `HoldReleased`. Order not found for user → `ErrOrderNotFound`; already filled → `ErrOrderNotOpen`.

- [ ] **Step 1: Tests** — `TestReleaseHoldBuy`, `TestReleaseHoldSell`, `TestReleaseHoldIdempotent`, `TestReleaseHoldRejectedStatus` (Reason "rejected" → status `rejected`), `TestReleaseAfterPartialFillAtBetterPrice` (Review Focus 1), `TestReleaseHoldFilledOrder` → `ErrOrderNotOpen`; then recon OK.
- [ ] **Step 2:** Reference implementation → all ledger tests PASS; save body to `internal/ledger/release.reference.go.txt`.
- [ ] **Step 3:** Replace body with the TODO stub; add hint comment listing the 5 steps and helper names; confirm `go test ./internal/ledger/ -run ReleaseHold` FAILs with "TODO(owner)" and everything else PASSes.
- [ ] **Step 4:** Append "How our code does it" to `docs/learn/02-sql-mysql.md`; commit `feat(ledger): settle, recon; ReleaseHold left for owner`.

---

## Lane B — Matching engine (agent, Day 1 PM, worktree `lane-b`, touches `internal/engine/` + `docs/learn/03`)

**Consumes:** `engine/types.go`. Pure Go: no DB, no `time.Now`, no logging. Read TECH-SPEC §5–§6.

### Task B1: Book

**Files:** `internal/engine/book.go`, `book_test.go`.
**Produces:** `func NewBook() *Book`; `func (b *Book) rest(o *Order)` (owner); `func (b *Book) remove(orderID int64) (*Order, bool)`; `func (b *Book) best(side Side) *Level` (best bid or ask, nil if empty); `func (b *Book) View(depth int) BookView` (aggregated qty per level). Priority (price, order ID) — `rest` inserts the level by binary search (`sort.Search`) and the order inside its level by ID (append in the common case).

- [ ] **Step 1: Tests** — `TestRestSortsLevels` (bids 100,300,200 → 300,200,100; asks → 100,200,300); `TestRestSamePriceOrdersByID` (IDs 5,3,9 at one price → 3,5,9); `TestRemoveDropsEmptyLevel`; `TestViewAggregatesAndCapsDepth`.
- [ ] **Steps 2–4:** FAIL → implement (reference `rest`) → PASS.

### Task B2: Engine loop, matching, STP, recovery

**Files:** `internal/engine/engine.go`, `engine_test.go`.
**Produces:**
```go
func New(newTradeID func() int64, cmdBuf, eventBuf int) *Engine
func (e *Engine) Commands() chan<- any        // PlaceCmd | CancelCmd | SnapshotCmd
func (e *Engine) Events() <-chan Event
func (e *Engine) Load(orders []Order)         // before Run; rest() each, no matching
func (e *Engine) Run(ctx context.Context)      // returns when ctx done or Commands closed; then closes Events
func (e *Engine) TrySubmit(cmd any) bool       // non-blocking send; false = full (API → 503 BUSY)
```
Algorithm exactly §5.3; trade price = maker price; `TradeEvent.BuyLimitPrice` = buy order's limit; STP cancels taker remainder with `CancelledEvent{Reason:"self_trade"}`; `CancelCmd` → remove, then emit `CancelledEvent{Reason:"user", Reply: cmd.Reply}` (the settler replies); unknown/other user's order → reply `ErrNotFound` directly.

- [ ] **Step 1: Tests** — `TestPriceTimePriority`, `TestTradesAtMakerPrice`, `TestPartialFillRests`, `TestTakerSweepsLevels`, `TestCancelEmitsEvent`, `TestCancelOtherUserNotFound`, `TestSelfTradeCancelsTaker`, `TestDeterminism` (same 500 random cmds twice with a counter ID func → identical events), `TestPropertyNeverCrossed` (10,000 random cmds: after each, best bid < best ask; Σ trade qty per order ≤ its qty), `TestLoadDoesNotMatch`, `TestTrySubmitFullReturnsFalse`; `BenchmarkPlace` (random limit orders around a mid).
- [ ] **Step 2–4:** FAIL → implement → `go test ./internal/engine/ -race` PASS; `go test -bench . -run ^$ ./internal/engine/` prints ns/op (save output to `docs/bench-engine.txt`).
- [ ] **Step 5:** Save `rest` body to `internal/engine/book.reference.go.txt`, replace with `panic("TODO(owner): implement rest")` + hint comment (priority rule, `sort.Search`, test names). Confirm engine tests now fail at `rest`. Append "How our code does it" to `docs/learn/03-goroutines-channels.md`. Commit `feat(engine): matching engine; Book.rest left for owner`.

---

## Lane C — Web (agent, Day 1 PM, worktree `lane-c`, touches `web/` + `docs/learn/05`)

**Consumes:** `docs/openapi.yaml`, PRD §5 sketch, TECH-SPEC §10.

### Task C1: Scaffold + API client with mock

**Files:** `web/` via `pnpm create next-app@latest web --ts --app --eslint --no-tailwind --src-dir=false --import-alias "@/*"`; `web/next.config.ts` (rewrites §10); `web/lib/types.ts`, `web/lib/api.ts`, `web/lib/mock.ts`.
**Produces:** `api.register(email)`, `api.faucet()`, `api.balances()`, `api.placeOrder({side, price, qty}, idemKey)`, `api.cancel(id)`, `api.openOrders()`, `api.myTrades()`, `api.book(depth)`; `ApiError{code, message, requestId}`. `NEXT_PUBLIC_MOCK=1` serves fixtures from `mock.ts` (in-memory book that moves).
- [ ] **Step 1:** `pnpm add @tanstack/react-query`; `pnpm build` → OK.
- [ ] **Step 2:** Commit.

### Task C2: `/trade` page

**Files:** `web/app/trade/page.tsx`, `web/app/providers.tsx`, `web/components/{Banner,KeyBar,Balances,OrderForm,OrderBook,OpenOrders,MyTrades}.tsx` + CSS modules; `/` redirects to `/trade`.
Behaviour: layout = PRD §5; queries `refetchInterval: 1000`; mutations invalidate `balances`, `orders`, `book`, `trades`; Idempotency-Key from `crypto.randomUUID()` created in the submit handler; error code shown inline under the form; banner always visible; dark theme.
- [ ] **Step 1:** `NEXT_PUBLIC_MOCK=1 pnpm dev`, check in a browser: register → faucet → place buy → appears in book and open orders → cancel removes it. Take a screenshot to `docs/screenshots/trade-mock.png`.
- [ ] **Step 2:** `pnpm lint && pnpm build` → OK. Append "How our code does it" to `docs/learn/05-nextjs-react-query.md`. Commit `feat(web): trade page with mock API`.

---

## Owner tasks (Benjamin, Day 1 PM → Day 2 12:00)

### Task O1: `ReleaseHold` — `internal/ledger/release.go`
- [ ] Read `docs/learn/02` + the hint comment; write the body using `insertJournal`, `lockAccounts`, `move`, `writeOutbox`.
- [ ] `go test ./internal/ledger/ -race -count=1` → all PASS, then `make recon`-style check in the test passes.
- [ ] Walk the controller through it; commit `feat(ledger): ReleaseHold (written by owner)`.

### Task O2: `Book.rest` — `internal/engine/book.go`
- [ ] Read `docs/learn/03`; implement; `go test ./internal/engine/ -race` → all PASS.
- [ ] Walk the controller through it; commit `feat(engine): Book.rest (written by owner)`.

Fallback at Day 2 12:00: copy the `.reference.go.txt` body in; owner explains it line by line instead.

---

## Lane D — API, settler, wiring (Day 2 AM, after merging A+B; uses reference bodies until O1/O2 land)

Worktree `../arena-exchange-lane-d` from `main`. If O1/O2 aren't merged yet, copy the two `.reference.go.txt` bodies into the stubs **as an uncommitted local change** (`git update-index --skip-worktree` on those two files is not used — just never `git add` them); drop the change once the owner's versions are merged.

### Task D1: Settler

**Files:** `internal/settler/settler.go`, `settler_test.go`.
**Produces:** `type Ledger interface{ SettleTrade(context.Context, ledger.Trade) error; ReleaseHold(context.Context, ledger.Release) error }`; `func Run(ctx context.Context, events <-chan engine.Event, l Ledger, backoff func(attempt int) time.Duration)` — maps events to ledger calls in order; on error logs and retries the **same** event with backoff (cap 5s) until success or ctx done — never skip: from attempt 10 on, log at ERROR with `SETTLER_STUCK` + event + error each time (a ledger guard error means a bug; recon will also flag it; skipping would lose money); after a `CancelledEvent` with non-nil Reply, sends `CancelResult{Err}` exactly once, only after ReleaseHold has succeeded (never once per retry).
- [ ] **Tests:** `TestSettlerRetriesInOrder` (fake ledger fails trade #1 twice; calls recorded = t1,t1,t1,c2), `TestSettlerRepliesCancel`, `TestSettlerStopsOnCtx`. FAIL → implement → PASS → commit.

### Task D2: Auth + middleware

**Files:** `internal/auth/auth.go` (+test), `internal/api/middleware.go`, `internal/api/errors.go`.
**Produces:** `auth.Register(ctx, db, l *ledger.Ledger, email string) (userID int64, apiKey string, err error)` (one tx: user, `api_keys` with sha256 hex + 8-char prefix, `CreateUserAccounts`; key `ak_` + 32 base32 chars; dup email → `auth.ErrEmailTaken`); `auth.Lookup(ctx, db, apiKey string) (userID int64, err error)`. Middleware: `RequestID()`, `AccessLog()` (method, path, status, ms, request_id; headers `X-Api-Key`/`X-Admin-Key` → `[REDACTED]`; never bodies), `RequireUser(db)` (sets `user_id`), `RequireAdmin(key string)`. `writeError(c, httpStatus int, code, msg string)`.
- [ ] **Tests:** register → lookup round-trip; wrong key → error; access-log output for a request with `X-API-Key: ak_secret` does not contain `ak_secret`. FAIL → implement → PASS → commit.

### Task D3: Handlers

**Files:** `internal/api/server.go`, `handlers.go`, `api_test.go`.
**Produces:** `func NewServer(addr string, deps Deps) *server.Hertz`; `type Deps struct{ DB *sql.DB; Ledger *ledger.Ledger; Engine *engine.Engine; AdminKey string; Now func() time.Time }`. Routes and codes exactly §7. Place order: parse with `money.Parse` + `ValidatePrice/Qty` → `ids.NewID()` → `Ledger.PlaceOrder` → if not replay, `Engine.TrySubmit(PlaceCmd)` (false → `Ledger.ReleaseHold(Release{Reason:"rejected"})` then 503 `BUSY`; test `TestPlaceOrderBusyReleasesHold` with a zero-buffer engine not running) → 201 (replay → 200). Cancel: `OrderByID` (404 if not this user's) → `CancelCmd` with reply chan, 5s timeout → 200 / 404 / 409 / 504. Book: `SnapshotCmd` with 2s timeout.
- [ ] **Tests** (httptest via Hertz `ut.PerformRequest`, real ledger + engine + settler on `arena_test`): one happy path per endpoint; `TestPlaceOrderRequiresIdemKey`; `TestPlaceOrderRejectsBadNumbers` (Review Focus 2 inputs → 400, no DB rows); `TestCancelOtherUsersOrder` (Review Focus 3); `TestUnauthorized`; `TestAdminReconRequiresKey`. FAIL → implement → PASS → commit.

### Task D4: `cmd/exchange` + e2e

**Files:** `cmd/exchange/main.go`, `scripts/e2e.sh`.
Startup: env → `sql.Open` + ping → `ledger.New` → `engine.New(ids.NewID, 4096, 4096)` → `Load(OpenOrders → engine.Order with Remaining = qty−filled)` → go `engine.Run` → go `settler.Run` → HTTP. SIGINT/SIGTERM: stop HTTP → cancel engine ctx → wait settler drains (≤10s) → close DB.
- [ ] `scripts/e2e.sh` (curl + jq-free grep): register A,B → faucet both → B sells 0.1 @ 49000 → A buys 0.1 @ 50000 → poll balances until A has BTC 1.1 / USDT 5100 and B has USDT 14895.1 / BTC 0.9 → recon `"ok":true`. (0.5 BTC would need 25,000 USDT but the faucet gives 10,000.) The script builds and starts its own server on :18080. Then restart test: place resting order, kill server, start again, `GET /book` still shows it.
- [ ] `make run` + `make e2e` → PASS; commit `feat: wire exchange binary`.

---

## Lane E — Ship (Day 2 PM)

### Task E1: Web on real API
- [ ] In `web/`, default `NEXT_PUBLIC_MOCK` off; two browsers (normal + private window) trade end to end (PRD F12); screenshot `docs/screenshots/trade-live.png`; commit.

### Task E2: Load test + README
- [ ] `loadtest/orders.js` per GUIDE Step 12 adapted: `setup()` registers 50 users + faucet, VUs pick a user, random side, price `50000.00 ± k×0.01`, qty `0.0001`, unique Idempotency-Key; thresholds `http_req_failed<0.01`.
- [ ] `make run` (built binary, not `go run`), `k6 run loadtest/orders.js` → copy req/s, p50/p95/p99, error rate + `sysctl -n machdep.cpu.brand_string`, RAM, "k6 on same machine" into README; `make recon` → OK after the run.
- [ ] README: pitch, Demo banner, screenshot, architecture diagram (§1), money-correctness section (double-entry, idempotency, row locks, recon, genesis, with test names), benchmarks table (k6 + engine bench), `make up && make migrate && make test && make run && make web`, trade-offs + "Next steps" (PRD §6 list, WAL, Kafka relay, WS), link to `docs/learn/`.
- [ ] Merge all lanes to `main`, `go mod tidy`, `make lint && make test` → green, owner reads the full diff with the controller; on "push": `gh repo create yfbyek/arena-exchange --public --source . --push`.
