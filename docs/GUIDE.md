# Beginner Guide — How to Build Arena Exchange Step by Step
# 新手指南：一步一步搭建 Arena Exchange

Read `docs/SPEC.md` first for *what* we build and *why* (§3a).
This guide is the *how*: the order to build things in, with small examples to copy and extend.
先读 `docs/SPEC.md` 了解"做什么"和"为什么"（§3a）。本指南讲"怎么做"：按什么顺序、每一步的示例代码。

**Golden rule 黄金法则:** build the **ledger first** and make it correct, then make it fast. A fast exchange that loses money is worthless.
先做账本，先保证正确，再追求速度。丢钱的系统再快也没用。

---

## Step 0 — Install tools 安装工具

| Tool | Why 用途 |
|---|---|
| Go 1.23+ | backend 后端 |
| Node.js 20+ + pnpm | Next.js frontend 前端 |
| Docker Desktop | run MySQL (and the full demo stack) locally 本地运行 MySQL（及完整 demo） |
| make | short commands 简化命令 |
| k6 | load testing 压测 |
| VS Code + Claude Code + Go extension | coding 编码 |

Check 检查:
```bash
go version && node -v && docker -v && k6 version
```

---

## Step 1 — Create the repo 创建仓库

```bash
mkdir arena-exchange && cd arena-exchange
git init
mkdir -p services/ledger pkg/money deploy migrations docs loadtest web
go work init                                  # Go workspace: many modules, one repo 多模块单仓库
cd services/ledger && go mod init github.com/<you>/arena-exchange/services/ledger && cd ../..
go work use ./services/ledger
```
Put `SPEC.md` and this `GUIDE.md` in `docs/`, and create `CLAUDE.md` from SPEC §17.
把 SPEC.md 和 GUIDE.md 放进 docs/，并按 SPEC §17 创建 CLAUDE.md。

**Why a monorepo? 为什么用单仓库？** One place for all services makes refactors and shared code (`pkg/`) easy for a solo developer.
一个人开发时，所有服务放一个仓库，改代码、共享代码都更方便。

---

## Step 2 — Run dependencies with docker-compose 用 docker-compose 启动依赖

`deploy/docker-compose.yml` (start with only what Week 1 needs 第一周只需要这三个):
```yaml
services:
  mysql:
    image: mysql:8.4
    environment:
      MYSQL_ROOT_PASSWORD: root        # dev only 仅开发环境
      MYSQL_DATABASE: arena
    ports: ["3306:3306"]
  redis:
    image: redis:7
    ports: ["6379:6379"]
  kafka:
    image: bitnami/kafka:3.7          # KRaft mode, no Zookeeper 无需 Zookeeper
    environment:
      KAFKA_CFG_NODE_ID: 1
      KAFKA_CFG_PROCESS_ROLES: broker,controller
      KAFKA_CFG_LISTENERS: PLAINTEXT://:9092,CONTROLLER://:9093
      KAFKA_CFG_ADVERTISED_LISTENERS: PLAINTEXT://localhost:9092
      KAFKA_CFG_CONTROLLER_QUORUM_VOTERS: 1@kafka:9093
      KAFKA_CFG_CONTROLLER_LISTENER_NAMES: CONTROLLER
    ports: ["9092:9092"]
```
`Makefile`:
```makefile
up:      ; docker compose -f deploy/docker-compose.yml up -d
down:    ; docker compose -f deploy/docker-compose.yml down
test:    ; go test ./... -race -count=1
```
Run `make up`. 运行 `make up`。

---

## Step 3 — Create the tables 建表

Copy the SQL from SPEC §6 into `migrations/001_init.sql` and apply it with a migration tool (`golang-migrate` or `goose`).
把 SPEC §6 的 SQL 放到 migrations/001_init.sql，用 golang-migrate 或 goose 执行。

**Why migrations? 为什么用迁移工具？** Schema changes become versioned code, so every environment has the same tables.
表结构变更也成为有版本的代码，各环境保持一致。

---

## Step 4 — Money type 金额类型

`pkg/money/money.go`
```go
package money

// Amount is a value in the asset's smallest unit (e.g. 1 USDT = 1_000_000 when scale = 6).
// Amount 表示资产最小单位的数量（例如 USDT 精度为 6 时，1 USDT = 1_000_000）。
// We never use float64 for money: 0.1 + 0.2 != 0.3 in floating point.
// 金额绝不用 float64：浮点数里 0.1 + 0.2 不等于 0.3。
type Amount int64

// FromDecimalString parses "12.5" with the given scale into an Amount.
// FromDecimalString 按精度把字符串 "12.5" 转成 Amount。
// (Implement with strings.Split + strconv; reject too many decimals. 用 strings 和 strconv 实现，小数位过多要报错。)
```
Write tests first: `"1.000001"` with scale 6 → `1000001`; `"1.0000001"` → error.
先写测试：精度 6 时 "1.000001" → 1000001；"1.0000001" → 报错。

---

## Step 5 — The ledger: place a hold 账本：冻结资金

This is the most important code in the project. Read every comment.
这是整个项目最重要的代码，请认真读每一行注释。

`services/ledger/hold.go`
```go
package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/go-sql-driver/mysql"
	"github.com/oklog/ulid/v2"
)

var ErrInsufficientFunds = errors.New("INSUFFICIENT_FUNDS")

type Ledger struct{ db *sql.DB }

// PlaceHold moves `amount` from available to held for an order or bet.
// It is idempotent: calling it again with the same key does nothing and returns nil.
// PlaceHold 把资金从"可用"移到"冻结"（用于下单或下注）。
// 幂等：同一个 idemKey 重复调用不会重复冻结，直接返回 nil。
func (l *Ledger) PlaceHold(ctx context.Context, accountID int64, asset string, amount int64,
	idemKey, refType, refID string) error {

	// 1. Everything happens in ONE transaction: all succeed or all roll back.
	// 1. 所有操作在同一个事务里：要么全部成功，要么全部回滚。
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit 提交后调用无影响

	// 2. Idempotency: the journal's idempotency_key column is UNIQUE.
	//    A duplicate insert fails with MySQL error 1062 → the request was already processed.
	// 2. 幂等：journals.idempotency_key 有唯一索引。重复插入会报 1062 → 说明已经处理过。
	res, err := tx.ExecContext(ctx,
		`INSERT INTO journals (type, ref_type, ref_id, idempotency_key, created_at)
		 VALUES ('hold', ?, ?, ?, NOW(6))`, refType, refID, idemKey)
	if isDuplicate(err) {
		return nil
	}
	if err != nil {
		return err
	}
	journalID, _ := res.LastInsertId()

	// 3. Conditional update: only succeeds if there is enough available balance.
	//    The row lock taken by UPDATE makes concurrent holds safe — no race.
	// 3. 条件更新：只有可用余额足够时才成功。UPDATE 会加行锁，并发冻结也不会超扣。
	r, err := tx.ExecContext(ctx,
		`UPDATE balances
		    SET available = available - ?, held = held + ?, version = version + 1
		  WHERE account_id = ? AND available >= ?`,
		amount, amount, accountID, amount)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrInsufficientFunds // rollback also removes the journal row 回滚会撤销上面的 journal
	}

	// 4. Double-entry: two entries that sum to zero (−available, +held).
	// 4. 复式记账：两条分录相加为零（可用 −amount，冻结 +amount）。
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES
		 (?, ?, ?, ?, 'available'), (?, ?, ?, ?, 'held')`,
		journalID, accountID, asset, -amount,
		journalID, accountID, asset, amount); err != nil {
		return err
	}

	// 5. Outbox: record the event in the SAME transaction. A relay sends it to Kafka later.
	//    If we published to Kafka directly and then crashed, the event could be lost or sent
	//    for a hold that was rolled back.
	// 5. Outbox：在同一事务里记录事件，之后由中继发送到 Kafka。
	//    如果直接发 Kafka 再崩溃，事件可能丢失，或者为已回滚的冻结发出了事件。
	payload, _ := json.Marshal(map[string]any{
		"type": "HoldPlaced", "account_id": accountID, "asset": asset,
		"amount": amount, "ref_type": refType, "ref_id": refID,
	})
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO outbox (event_id, topic, key_, payload, created_at)
		 VALUES (?, 'ledger.events', ?, ?, NOW(6))`,
		ulid.Make().String(), accountID, payload); err != nil {
		return err
	}

	return tx.Commit()
}

// isDuplicate reports whether err is a MySQL duplicate-key error (1062).
// isDuplicate 判断是否为 MySQL 唯一键冲突错误（1062）。
func isDuplicate(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}
```

**Try yourself 自己动手:** write `ReleaseHold` (held → available, for cancel) and `SettleTrade` (buyer held quote → seller available quote, seller held base → buyer available base, plus fee to the fee account) using the same 5 steps.
用同样的 5 个步骤，自己写 `ReleaseHold`（撤单时冻结 → 可用）和 `SettleTrade`（成交结算，含手续费）。

---

## Step 6 — Prove it under concurrency 用并发测试证明正确

`services/ledger/hold_test.go`
```go
// TestConcurrentHolds: balance is 50, 100 goroutines each try to hold 1.
// Exactly 50 must succeed, and the balance must end at available=0, held=50.
// 并发测试：余额 50，100 个 goroutine 各冻结 1。必须恰好 50 个成功，最终可用 0、冻结 50。
func TestConcurrentHolds(t *testing.T) {
	l, accountID := setupLedgerWithBalance(t, 50) // testcontainers MySQL 用真实 MySQL
	var ok atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := l.PlaceHold(context.Background(), accountID, "USDT", 1,
				fmt.Sprintf("key-%d", i), "order", fmt.Sprint(i))
			if err == nil {
				ok.Add(1)
			}
		}(i)
	}
	wg.Wait()
	require.Equal(t, int64(50), ok.Load())
	requireBalance(t, l, accountID, 0, 50)
}
```
Also test: same idempotency key twice → only one hold. 还要测试：同一个幂等键调用两次 → 只冻结一次。

**This test is your interview story. 这个测试就是你面试时的故事。** "I didn't just say it's safe; I proved it with 100 concurrent requests."
"我不只是说它安全，而是用 100 个并发请求证明了它。"

---

## Step 7 — Outbox relay 事件中继

Loop every ~100 ms 每约 100 毫秒循环一次:
1. `SELECT ... FROM outbox WHERE published_at IS NULL ORDER BY created_at LIMIT 500`
2. Publish each to Kafka (key = `key_` so one account's events stay in order 同一账户的事件保持顺序).
3. `UPDATE outbox SET published_at = NOW(6) WHERE event_id IN (...)`.

If it crashes between 2 and 3, events are sent twice → that's why **consumers must dedupe by `event_id`**.
如果在第 2 和第 3 步之间崩溃，事件会重复发送 → 所以消费者必须按 event_id 去重。

---

## Step 8 — HTTP API with Hertz 用 Hertz 写接口

```go
// POST /v1/orders — requires the Idempotency-Key header.
// 下单接口，必须带 Idempotency-Key 请求头。
h.POST("/v1/orders", func(ctx context.Context, c *app.RequestContext) {
	key := string(c.GetHeader("Idempotency-Key"))
	if key == "" {
		c.JSON(400, apiError("MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required"))
		return
	}
	var req PlaceOrderRequest
	if err := c.BindAndValidate(&req); err != nil { // validates tags 校验字段
		c.JSON(400, apiError("INVALID_REQUEST", err.Error()))
		return
	}
	// 1) ledger.PlaceHold  2) send command to matching engine  3) return order id
	// 1) 冻结资金  2) 把命令发给撮合引擎  3) 返回订单号
})
```
Add middlewares in this order 中间件顺序: request ID → logging (redact secrets 隐藏敏感信息) → auth → rate limit (Redis) → handler.

---

## Step 9 — Matching engine core 撮合引擎核心 (Week 2)

Start simple and correct, then optimize. 先简单正确，再优化。
```go
// Book holds one pair's resting orders. Only the engine goroutine touches it → no locks.
// Book 保存一个交易对的挂单。只有引擎 goroutine 会修改它 → 不需要锁。
type Book struct {
	bids []*Order // sorted: highest price first, then oldest 价格高优先，同价先到先得
	asks []*Order // sorted: lowest price first, then oldest  价格低优先，同价先到先得
}

// Run is the single writer: it processes commands one by one, in order.
// Run 是唯一写者：按顺序逐个处理命令，所以结果是确定的。
func (e *Engine) Run(cmds <-chan Command) {
	for cmd := range cmds {
		trades := e.book.Apply(cmd) // match, rest the remainder 撮合，剩余部分挂单
		e.publish(trades)           // → Kafka "trades" → ledger settles 账本结算
	}
}
```
A sorted slice is fine for v1. Replace with a B-tree or skip list after the Go benchmark shows it's the bottleneck.
第一版用排序切片即可；等基准测试证明它是瓶颈，再换成 B 树或跳表。

---

## Step 10 — WebSocket gateway 推送网关

- Each client gets a goroutine for reading and one for writing, plus a **bounded send channel**.
  每个连接一个读 goroutine、一个写 goroutine，加一个有容量上限的发送 channel。
- If the channel is full, the client is too slow → close it. One slow client must not slow everyone.
  channel 满了说明客户端太慢 → 断开它。不能让一个慢客户端拖累所有人。
- Book updates carry a `seq` number; the client resyncs from a snapshot if it sees a gap.
  订单簿增量带序号 seq，客户端发现断号就重新拉快照。

---

## Step 11 — Frontend 前端 (Week 3)

```bash
cd web && pnpm create next-app . --ts --app
pnpm add @tanstack/react-query lightweight-charts next-intl
```
Build in this order 按顺序做: login → wallet/faucet → order form → open orders → order book (WebSocket) → chart → i18n.
One shared WebSocket connection for the whole app (a React context). 全站共用一个 WebSocket 连接（用 React context）。

---

## Step 12 — Load test 压测 (Week 4)

`loadtest/orders.js`
```js
import http from 'k6/http';
import { check } from 'k6';
import { uuidv4 } from 'https://jslib.k6.io/k6-utils/1.4.0/index.js';

export const options = { vus: 200, duration: '60s' }; // 200 virtual users 200 个虚拟用户

export default function () {
  const res = http.post('http://localhost:8080/v1/orders',
    JSON.stringify({ pair: 'BTC-USDT', side: Math.random() < 0.5 ? 'buy' : 'sell',
                     type: 'limit', price: '50000', qty: '0.001' }),
    { headers: { 'Content-Type': 'application/json',
                 'X-API-Key': __ENV.API_KEY, 'Idempotency-Key': uuidv4() } });
  check(res, { 'accepted': (r) => r.status === 200 || r.status === 201 });
}
```
Run `k6 run loadtest/orders.js`, then copy the real p95/p99 and requests/sec into the README with your machine spec.
运行后，把真实的 p95/p99 和每秒请求数连同机器配置写进 README。

---

## Step 13 — How to work with Claude Code 如何配合 Claude Code

Give it **one small task at a time**, pointing at the spec. 每次只给一个小任务，并指向 SPEC。

Good prompts 好的提示词:
- "Read docs/SPEC.md §5–6 and docs/GUIDE.md Step 5. Implement `ReleaseHold` with the same 5 steps, bilingual comments, and a concurrency test."
- "Run `make test`. Fix failures without changing the money rules in SPEC §5."
- "Review services/ledger for race conditions and missing idempotency. List issues before changing code."

Before each commit 每次提交前: `make test` passes, you **read and understand** the diff, and you can explain it in your own words.
`make test` 通过；你读懂了改动，并能用自己的话解释。**An interviewer will ask you to explain your own code. 面试官会让你解释自己的代码。**

---

## Week 1 checklist 第一周清单

- [ ] `make up` starts MySQL, Redis, Kafka
- [ ] Migrations applied 已建表
- [ ] `pkg/money` with tests
- [ ] `PlaceHold`, `ReleaseHold` + concurrency and idempotency tests 并发与幂等测试
- [ ] Outbox relay → Kafka, consumer dedupe test 消费者去重测试
- [ ] Register / login / faucet / balances / place-order endpoints with OpenAPI
- [ ] Reconciliation job: Σ entries per account = balances 对账任务
- [ ] README: setup + what's done so far
