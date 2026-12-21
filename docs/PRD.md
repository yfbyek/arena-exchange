# PRD — Arena Exchange (2-day build)
# 产品需求文档 — Arena Exchange（两天版）

Owner: Benjamin Yek · Version: v1.0 · Date: 2026-12-21 · Status: Draft for approval
Related: [TECH-SPEC.md](TECH-SPEC.md) (how) · [SPEC.md](SPEC.md) (full 4-week vision) · [design record](superpowers/specs/2026-12-21-two-day-scope-design.md)

> **How to read this 怎么读：** A PRD answers *what* we build, *for whom*, *why*, and *how we know it's done*. It does not say how the code works — that's the tech spec.
> PRD 回答「做什么、给谁用、为什么做、怎样算做完」，不讲代码怎么写，代码在技术方案里。

---

## 1. Background and problem 背景与问题

Most portfolio projects are CRUD apps. They don't show that you can handle **money** — where one race condition or one float rounding error means users lose funds.
大多数作品集是增删改查应用，体现不出你能处理「钱」。在钱的系统里，一个并发漏洞或一次浮点误差就会让用户丢钱。

Arena Exchange is a **demo crypto exchange with play money**. It shows, in code someone can clone and run, that the owner can build a correct, concurrent money system from database to browser.
Arena Exchange 是一个用模拟资金的演示交易所。别人可以克隆下来直接跑，证明作者能从数据库到浏览器搭一个正确、扛并发的资金系统。

**Why now 为什么现在做：** job applications; only 2 days available. 找工作要用，只有两天。

---

## 2. Audience 目标用户

| Who 谁 | What they do 他们做什么 | What they need to see 他们要看到什么 |
|---|---|---|
| **Interviewer / hiring manager** 面试官 | Reads README, maybe clones and runs it, asks questions 读 README，可能克隆运行，然后提问 | Clear architecture, money-correctness proof, real numbers 架构清楚、资金正确性有证明、性能数字真实 |
| **Demo trader** 演示用户 | Opens the web page, gets free funds, trades 打开网页，领模拟资金，下单交易 | It works and feels like an exchange 能用，像个交易所 |
| **Admin (owner)** 管理员 | Checks the books balance 检查账目平衡 | A reconciliation result 对账结果 |
| **The owner** 作者本人 | Explains every line in an interview 面试时讲清每一行 | Learning notes + code he wrote himself 学习笔记 + 亲手写的代码 |

---

## 3. User stories 用户故事

Format: *As a … I want … so that …* 格式：作为……我想要……以便……

1. **Register 注册** — As a demo trader, I register with an email and get an API key, so I can use the exchange.
   作为演示用户，我用邮箱注册并拿到 API key，然后就能使用交易所。
2. **Faucet 领水** — I claim 10,000 USDT + 1 BTC of play money once per day, so I have something to trade.
   每天可以领一次 10,000 USDT + 1 BTC 模拟资金，用来交易。
3. **Balances 余额** — I see *available* and *held* per asset, so I know what I can spend and what is locked in orders.
   我能看到每种资产的「可用」和「冻结」金额，知道哪些能花、哪些被挂单锁住了。
4. **Place order 下单** — I place a limit buy or sell on BTC-USDT. Funds are locked immediately; if a matching order exists, it trades.
   我在 BTC-USDT 上挂限价买单或卖单。资金立刻冻结；如果有能成交的对手单，就直接成交。
5. **Order book 订单簿** — I see the top 10 bid and ask price levels, updated every second.
   我能看到买卖各前 10 档价格，每秒刷新。
6. **Cancel 撤单** — I cancel an open order and my locked funds come back.
   我撤掉一个未成交的订单，冻结的资金退回可用。
7. **My orders & trades 我的订单和成交** — I see my open orders and my recent trades.
   我能看到自己的挂单和最近成交。
8. **Reconcile 对账** — As admin, I run reconciliation and see "clean" or a list of mismatches.
   作为管理员，我跑对账，结果要么是「平」，要么列出对不上的账户。
9. **Run it 跑起来** — As an interviewer, I run `make up && make test` on a clean clone and everything passes.
   作为面试官，我在干净的克隆上跑 `make up && make test`，全部通过。

---

## 4. Features and acceptance criteria 功能与验收标准

"Done when" = the test or check that proves it. 「验收」= 能证明它做完的测试或检查。

| # | Feature 功能 | Done when 验收 |
|---|---|---|
| F1 | Register + API key 注册 | Key shown once; only its SHA-256 hash is stored; same email twice → `EMAIL_TAKEN`. key 只显示一次，库里只存哈希；同一邮箱注册两次报错。 |
| F2 | Faucet 领水 | Second claim on the same UTC day → `FAUCET_ALREADY_CLAIMED`, balance unchanged. 同一天第二次领报错，余额不变。 |
| F3 | Balances 余额 | Shows available + held for USDT and BTC, as decimal strings. 显示两种资产的可用和冻结，金额用十进制字符串。 |
| F4 | Place limit order 下限价单 | Funds move available → held in the same DB transaction as the order row; insufficient funds → `INSUFFICIENT_FUNDS`; retry with same `Idempotency-Key` → same order, no second hold. 冻结和订单写在同一事务；余额不足报错；同一幂等键重试返回同一订单、不重复冻结。 |
| F5 | Matching 撮合 | Price-time priority; trades at the maker's price; partial fills work; never a crossed book. 价格优先、时间优先；按挂单方（maker）价格成交；支持部分成交；订单簿永远不会交叉。 |
| F6 | Settlement 结算 | Buyer gets BTC, seller gets USDT minus 0.1% fee, buyer gets refund for price improvement; each trade settles exactly once. 买方得 BTC，卖方得 USDT 减 0.1% 手续费，买方按更优价成交的差额退回；每笔成交只结算一次。 |
| F7 | Cancel 撤单 | Only the unfilled remainder is released; cancelling a filled/unknown order → 409/404. 只退未成交部分；撤已成交或不存在的订单报错。 |
| F8 | Order book view 订单簿 | `GET /book` returns top 10 levels each side. 返回买卖各 10 档。 |
| F9 | Reconciliation 对账 | After 1,000 random trades across 100 accounts: Σ supply unchanged, recon clean. 100 个账户随机成交 1,000 笔后，总量不变，对账平。 |
| F10 | Concurrency proof 并发证明 | Balance 50, 100 concurrent holds of 1 → exactly 50 succeed. 余额 50，100 个并发冻结 1 → 恰好 50 个成功。 |
| F11 | Restart 重启恢复 | Kill and restart the server → open orders are back in the book, no money moved. 重启服务后挂单回到订单簿，资金不变。 |
| F12 | Web `/trade` page 交易页 | Two browsers (two users) can trade with each other end to end. 两个浏览器（两个用户）能互相成交。 |
| F13 | Load test 压测 | k6 numbers (req/s, p95, p99) + machine spec in README. README 里有实测的每秒请求数、p95、p99 和机器配置。 |
| F14 | Learning notes 学习笔记 | 7 chapters in `docs/learn/`, each with exercises. `docs/learn/` 下 7 章，每章带练习。 |

---

## 5. The page 页面

One page: `/trade`. Every number on it comes from the API; nothing is calculated in the browser except formatting.
只有一个页面 `/trade`。页面上每个数字都来自接口，浏览器只负责格式化显示。

```
┌──────────────────────────────────────────────────────────────────────┐
│ ⚠ DEMO — NO REAL FUNDS 演示 — 非真实资金                              │
├──────────────────────────────────────────────────────────────────────┤
│ Arena Exchange   BTC-USDT        API key: [••••••••] [Register] [Faucet]│
├───────────────────────┬─────────────────────┬────────────────────────┤
│ ORDER BOOK 订单簿      │ PLACE ORDER 下单     │ BALANCES 余额           │
│  price      qty       │ (•) Buy  ( ) Sell   │ USDT  avail 9,500.00   │
│  50,200.00  0.1200 ▲  │ Price [50,000.00]   │       held    500.00   │
│  50,100.00  0.0500 ▲  │ Qty   [0.0100   ]   │ BTC   avail   1.0000   │
│  ───── spread ─────   │ Total  500.00 USDT  │       held    0.0000   │
│  50,000.00  0.0100 ▼  │ [ Place order ]     │                        │
│  49,900.00  0.3000 ▼  │                     │                        │
├───────────────────────┴─────────────────────┴────────────────────────┤
│ MY OPEN ORDERS 我的挂单          │ MY TRADES 我的成交                   │
│ Buy 0.0100 @ 50,000.00 [Cancel] │ Sell 0.0200 @ 50,100.00  12:01:03   │
└──────────────────────────────────┴───────────────────────────────────┘
```
Asks (sell, ▲) are on top, bids (buy, ▼) below — the standard exchange layout. 卖单在上、买单在下，是交易所的标准布局。

---

## 6. Out of scope (README "Next steps") 不做的（写进 README「下一步」）

Kafka + outbox relay · WebSocket push · Redis · ClickHouse · games · risk service · admin UI · Kubernetes · CI · real market data · i18n · charts · passwords/sessions · market/IOC/post-only orders · more pairs · WAL.
**Why 为什么：** 2 days. A small system you fully understand beats a big one you can't explain. 两天时间。一个你完全懂的小系统，胜过一个讲不清的大系统。

---

## 7. Success metrics 成功标准

1. A stranger can clone, `make up && make test`, and it's green. 陌生人克隆后一条命令跑通测试。
2. Recon is clean after every test run. 每次测试后对账都平。
3. README has real measured numbers, not targets. README 里是实测数字，不是目标。
4. The owner can answer, without notes: *"How do you stop two requests from spending the same money?"*, *"What happens if the server crashes mid-trade?"*, *"Why integers, not floats?"*
   作者不看笔记就能回答：「怎么防止两个请求花同一笔钱？」「成交到一半服务器崩了怎么办？」「为什么用整数不用浮点数？」

---

## 8. Timeline 排期

| When 时间 | What 内容 |
|---|---|
| Day 1 AM | Foundation: repo, DB tables, money type, shared contracts. Learn ch. 00–01. 打地基：仓库、建表、金额类型、各线共用的接口约定；学第 00–01 章。 |
| Day 1 PM | Parallel: ledger · matching engine · web page (mocked). Owner writes `ReleaseHold`. Learn ch. 02–03. 并行：账本、撮合引擎、页面（假数据）；作者写 `ReleaseHold`；学第 02–03 章。 |
| Day 2 AM | API + settlement wiring; web connects to real API. Owner writes `Book.rest` (deadline 12:00). Learn ch. 04–05. 接口和结算串起来；页面接真接口；作者写 `Book.rest`（12:00 截止）；学第 04–05 章。 |
| Day 2 PM | k6 load test, README, owner reviews all diffs, push to GitHub. Learn ch. 06. 压测、README、作者审完所有改动、推到 GitHub；学第 06 章。 |

---

## 9. Risks 风险

| Risk 风险 | Mitigation 应对 |
|---|---|
| Too much code to understand in 2 days 两天读不完 | Small scope; one chapter per lane; diffs read lane by lane 范围小；每条线一章笔记；按线逐段读 |
| Owner's functions not done in time 自己写的函数没按时写完 | Reference version saved; fallback at Day 2 12:00 存有参考版本；第二天 12:00 兜底 |
| Matching/settlement bugs found late 撮合或结算的 bug 发现太晚 | Each lane fully tested on Day 1 with reference code 第一天每条线都用参考版本测通 |
| Numbers look fake 数字看着像编的 | Only publish what k6 measured, with machine spec 只写 k6 实测结果并附机器配置 |
