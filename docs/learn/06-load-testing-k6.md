# 06 · Load testing with k6 用 k6 压测

> **Goal 目标：** by the end of Day 2 the README has real, honestly described numbers for `POST /v1/orders` (PRD F13). This chapter explains what those numbers mean, how the script that produces them works, and how not to fool yourself or the reader. `loadtest/orders.js` is **created in lane 0** as a stub and finished on Day 2 PM; the version below follows [TECH-SPEC](../TECH-SPEC.md) §2, §7 and §12.
>
> 第二天结束时，README 里要有 `POST /v1/orders` 的真实、如实描述的数字（PRD F13）。本章讲这些数字是什么意思、产生它们的脚本怎么工作、以及怎样不骗自己也不骗读者。`loadtest/orders.js` **在 lane 0 建成空壳**，第二天下午完成；下面的版本按 [TECH-SPEC](../TECH-SPEC.md) 第 2、7、12 节写。

---

## 1. What a load test measures 压测测什么

You know `autocannon` or `ab` from the Node world: hit an endpoint many times at once and look at the numbers. A load test answers one question: **under this much concurrent traffic, how fast and how reliably does the system respond?** Four numbers answer it.

你在 Node 世界可能用过 `autocannon` 或 `ab`：同时大量请求一个接口，然后看数字。压测回答一个问题：**在这么大的并发流量下，系统响应有多快、有多可靠？** 回答它要四个数字。

| Metric 指标 | Meaning 含义 | k6 name |
|---|---|---|
| **Throughput 吞吐量** | completed requests per second (req/s) 每秒完成的请求数 | `http_reqs` (the `/s` column) |
| **Latency 延迟** | time from sending a request to receiving the full response 从发出请求到收完响应的时间 | `http_req_duration` |
| **Error rate 错误率** | share of requests that failed 失败请求的比例 | `http_req_failed` |
| **VUs 虚拟用户** | how many simulated clients run at the same time 同时在跑的模拟客户端数量 | `vus` |

### 1.1 Why averages lie: percentiles 为什么平均值会骗人：百分位

Suppose 100 requests: 98 take 5 ms and 2 take 1,000 ms (a lock wait, a GC pause). The **average** is (98×5 + 2×1000) / 100 = **24.9 ms**, a latency that not a single request actually had. The **p50** (median) is 5 ms: half the requests were faster than this. The **p95** is 5 ms: 95% were faster. The **p99** is about 1,000 ms: 1 in 100 users waited a whole second. The average hides both the typical case and the bad case. Report p50, p95, p99; the tail (p99) is what users complain about, and at 2,000 req/s "1 in 100" means 20 slow requests every second.

假设有 100 个请求：98 个耗时 5 ms，2 个耗时 1,000 ms（等锁、GC 停顿）。**平均值**是 (98×5 + 2×1000) / 100 = **24.9 ms**，没有任何一个请求真的是这个耗时。**p50**（中位数）是 5 ms：一半的请求比它快。**p95** 是 5 ms：95% 的请求比它快。**p99** 大约是 1,000 ms：每 100 个用户里有 1 个等了整整一秒。平均值把典型情况和最坏情况都藏起来了。要报 p50、p95、p99；用户抱怨的是尾部（p99），而在每秒 2,000 个请求时，「百分之一」意味着每秒 20 个慢请求。

### 1.2 VUs and throughput are linked 虚拟用户数和吞吐量是联动的

A k6 VU is a loop: send a request, wait for the response, repeat. So with 200 VUs and no sleep, **throughput ≈ VUs ÷ average iteration time**: 200 VUs at 100 ms per request gives about 2,000 req/s (Little's law). If the server slows to 200 ms, k6 automatically sends only about 1,000 req/s. This "closed model" means throughput is not an input you chose, it is a result, and it always has to be reported together with the VU count. (k6 also has an "open model", the `constant-arrival-rate` executor, which sends a fixed req/s regardless of how slow the server is. We use the simple closed model, as TECH-SPEC §12 says: 200 VUs × 60 s.)

k6 的一个 VU 就是一个循环：发请求、等响应、再来一次。所以 200 个 VU、不加 sleep 时，**吞吐量 ≈ VU 数 ÷ 平均每轮耗时**：200 个 VU、每个请求 100 ms，大约是每秒 2,000 个请求（利特尔定律）。如果服务器慢到 200 ms，k6 会自动只发大约每秒 1,000 个。这种「封闭模型」意味着吞吐量不是你设定的输入，而是测出来的结果，所以报吞吐量时一定要同时报 VU 数。（k6 也有「开放模型」，即 `constant-arrival-rate` 执行器，不管服务器多慢都按固定速率发请求。我们按 TECH-SPEC 第 12 节用简单的封闭模型：200 个 VU 跑 60 秒。）

---

## 2. How k6 works k6 怎么工作

k6 scripts are written in JavaScript, but **k6 is not Node.js**. k6 is a single Go binary with its own embedded JavaScript engine (Sobek, a fork of goja). There is no `npm install`, no `node_modules`, no `require('fs')`, no `fetch`, no `process.env`, and no event loop you control. You import only k6's built-in modules (`k6`, `k6/http`, …), local files, or remote URLs. Each VU gets its **own** JS runtime, so a global variable is never shared between VUs. Because the engine and the HTTP client are Go, one laptop can drive thousands of requests per second without Node's single-thread limit.

k6 脚本用 JavaScript 写，但 **k6 不是 Node.js**。k6 是一个 Go 写的单一可执行文件，内嵌自己的 JavaScript 引擎（Sobek，goja 的分支）。没有 `npm install`、没有 `node_modules`、没有 `require('fs')`、没有 `fetch`、没有 `process.env`，也没有你能控制的事件循环。只能导入 k6 自带的模块（`k6`、`k6/http` 等）、本地文件或远程 URL。每个 VU 有**自己独立的** JS 运行时，所以全局变量从不在 VU 之间共享。因为引擎和 HTTP 客户端都是 Go 写的，一台笔记本就能每秒打出几千个请求，不受 Node 单线程的限制。

| Node.js | k6 |
|---|---|
| `process.env.API_KEY` | `__ENV.API_KEY` (set with `k6 run -e API_KEY=…`) |
| `fetch(url, {method:'POST'})` | `http.post(url, body, params)`, **synchronous**, no `await` |
| `npm i uuid` | not possible; use built-ins, or build the value yourself |
| `expect(x).toBe(y)` (stops the test) | `check(res, {...})` (records pass/fail, **does not stop**) |
| a benchmark script you run once | `default` function, run in a loop by every VU |

The **lifecycle** has four stages. *Init code* (top-level code and `options`) runs once per VU to set it up. `setup()` runs **once** before the test; whatever it returns is copied (as JSON) into every VU. `default(data)` is the body each VU repeats for the whole duration. `teardown(data)` runs once at the end.

**生命周期**有四个阶段。*初始化代码*（顶层代码和 `options`）每个 VU 执行一次，用来准备这个 VU。`setup()` 在测试开始前**只执行一次**；它的返回值会（以 JSON 形式）复制给每个 VU。`default(data)` 是每个 VU 在整个测试期间反复执行的主体。`teardown(data)` 在最后执行一次。

---

## 3. Anatomy of `loadtest/orders.js` 剖析压测脚本

```js
// loadtest/orders.js (created in lane 0, finished Day 2 PM)
// Load test for POST /v1/orders. Run: make loadtest  (API must be running on :8080)
import http from 'k6/http';
import { check } from 'k6';

const BASE = __ENV.BASE_URL || 'http://localhost:8080/v1';
const USERS = Number(__ENV.USERS || 200); // one user per VU: no shared balance row, no self-trade
const JSON_HDR = { 'Content-Type': 'application/json' };

export const options = {
  vus: 200,
  duration: '60s',
  setupTimeout: '120s',
  // k6's default summary has no p(99); ask for it explicitly.
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    // Pass/fail lines, not results. These are first guesses; adjust after the first run.
    'http_req_failed{name:place_order}': ['rate<0.01'],
    'http_req_duration{name:place_order}': ['p(95)<200'],
    'http_reqs{name:place_order}': ['count>0'], // makes the place_order count/rate show in the summary
  },
};

// Runs once: create USERS fresh users and fund each from the faucet.
export function setup() {
  const run = Date.now(); // unique emails per run, so register never hits EMAIL_TAKEN
  const keys = [];
  for (let i = 0; i < USERS; i++) {
    const reg = http.post(`${BASE}/auth/register`,
      JSON.stringify({ email: `lt-${run}-${i}@example.test` }),
      { headers: JSON_HDR, tags: { name: 'setup' } });
    if (reg.status !== 200 && reg.status !== 201) {
      throw new Error(`register failed: ${reg.status} ${reg.body}`); // abort: no point measuring
    }
    const key = reg.json('api_key');
    const fau = http.post(`${BASE}/faucet`, null,
      { headers: { 'X-API-Key': key }, tags: { name: 'setup' } });
    if (fau.status !== 200) throw new Error(`faucet failed: ${fau.status} ${fau.body}`);
    keys.push(key);
  }
  return { keys }; // copied into every VU as `data`
}

// Builds "49999.99" from an integer tick count, without floating-point division.
function ticksToPrice(ticks) {
  return `${Math.floor(ticks / 100)}.${String(ticks % 100).padStart(2, '0')}`;
}

// Runs in a loop in every VU for 60 s.
export default function (data) {
  const key = data.keys[(__VU - 1) % data.keys.length]; // __VU starts at 1
  const side = Math.random() < 0.5 ? 'buy' : 'sell';
  // 49,900.00 … 50,100.00 in whole ticks (0.01 USDT) -> buys and sells cross often,
  // so matching and settlement run too (asynchronously, after the response).
  const ticks = 4_990_000 + Math.floor(Math.random() * 20_001);
  const body = JSON.stringify({ side, price: ticksToPrice(ticks), qty: '0.0001' }); // 1 lot

  const res = http.post(`${BASE}/orders`, body, {
    headers: {
      ...JSON_HDR,
      'X-API-Key': key,
      'Idempotency-Key': `lt-${__VU}-${__ITER}-${Date.now()}`, // new key per order = new order
    },
    tags: { name: 'place_order' },
  });

  check(res, {
    'status is 201': (r) => r.status === 201,
    'not out of play money (422)': (r) => r.status !== 422,
  });
}
```

### 3.1 What each part does, and why it differs from GUIDE Step 12 每部分做什么，为什么和 GUIDE 第 12 步不同

**Request body matches TECH-SPEC §7.** GUIDE Step 12 sent `pair`, `type`, `price: '50000'`, `qty: '0.001'`. Our API has one pair and only limit orders, so the body is just `side`, `price`, `qty`. Prices are decimal strings with 2 decimals on the 0.01 tick, quantities 4 decimals on the 0.0001 lot (TECH-SPEC §2.2, §2.4), so the script never sends something that should fail with `INVALID_TICK` or `INVALID_LOT`. `ticksToPrice` builds the string from an integer, the same "integers, never floats" rule as the Go side.

**请求体对齐 TECH-SPEC 第 7 节。** GUIDE 第 12 步发的是 `pair`、`type`、`price: '50000'`、`qty: '0.001'`。我们的接口只有一个交易对、只有限价单，所以请求体只有 `side`、`price`、`qty`。价格是按 0.01 档位保留 2 位小数的十进制字符串，数量是按 0.0001 手数保留 4 位（TECH-SPEC 第 2.2、2.4 节），所以脚本不会发出本该报 `INVALID_TICK` 或 `INVALID_LOT` 的请求。`ticksToPrice` 从整数拼出字符串，和 Go 那边「用整数、不用浮点」是同一条规则。

**Many users, not one API key.** `setup()` registers 200 fresh users and claims the faucet for each (10,000 USDT + 1 BTC), and each VU uses its own key. Section 6 explains why one shared key would make the numbers meaningless. Each buy of 0.0001 BTC near 50,000 holds about 5 USDT, so one user can place about 2,000 buys, far more than one VU sends in 60 s at realistic latencies.

**多个用户，而不是一个 API key。** `setup()` 注册 200 个新用户，每人领一次水（10,000 USDT + 1 BTC），每个 VU 用自己的 key。第 6 节解释为什么共用一个 key 会让数字失去意义。在 50,000 附近买 0.0001 BTC 每次冻结约 5 USDT，一个用户能下约 2,000 个买单，远多于一个 VU 在 60 秒内、正常延迟下能发出的数量。

**Idempotency-Key per order.** The API requires the header (`MISSING_IDEMPOTENCY_KEY` otherwise), and a repeated key returns the original order with 200 instead of creating a new one. The key must therefore be unique per order: VU number + iteration number + time. GUIDE imported `uuidv4` from `jslib.k6.io`; that is a remote import downloaded at start-up, so it needs network access, and we don't need it.

**每个订单一个幂等键。** 接口要求带这个请求头（否则报 `MISSING_IDEMPOTENCY_KEY`），重复的键会以 200 返回原订单而不是新建。所以每个订单的键必须唯一：VU 编号 + 迭代次数 + 时间。GUIDE 从 `jslib.k6.io` 导入了 `uuidv4`；那是启动时下载的远程模块，需要联网，而我们用不着。

**Tags and thresholds.** `tags: { name: 'place_order' }` labels the measured requests so the summary can show them separately from the 400 setup requests. A threshold such as `p(95)<200` is a **pass/fail line**: if it is crossed, k6 prints ✗ and exits with a non-zero code. It is a target, never a result; the README reports what was measured, not the threshold. `summaryTrendStats` adds `p(99)`, which k6 v2.3.0 does not print by default (default: avg, min, med, max, p(90), p(95)).

**标签和阈值。** `tags: { name: 'place_order' }` 给要测量的请求打上标签，汇总里就能把它们和那 400 个 setup 请求分开显示。像 `p(95)<200` 这样的阈值是一条**及格线**：越线了 k6 打印 ✗，并以非零退出码结束。它是目标，永远不是结果；README 写的是测出来的值，不是阈值。`summaryTrendStats` 加上了 `p(99)`，k6 v2.3.0 默认不打印它（默认是 avg、min、med、max、p(90)、p(95)）。

**What the latency includes.** `POST /v1/orders` returns after the hold + order row commit and the command is handed to the engine; it does **not** wait for matching or settlement (TECH-SPEC §6.1). So the measured latency is "validate → one MySQL transaction → channel send". Matching and settlement happen in the background and are verified afterwards with `make recon`, not timed by this script.

**延迟包含什么。** `POST /v1/orders` 在冻结和订单记录提交、命令交给引擎之后就返回，**不**等撮合或结算（TECH-SPEC 第 6.1 节）。所以测到的延迟是「校验 → 一个 MySQL 事务 → 发到通道」。撮合和结算在后台进行，事后用 `make recon` 验证，不在这个脚本的计时里。

---

## 4. Running it 运行

```bash
make up && make migrate                      # fresh DB (migrate drops + recreates it)
go build -o bin/exchange ./cmd/exchange      # normal optimised build: no -race, no debugger
./bin/exchange                               # terminal 1: the API on :8080
make loadtest                                # terminal 2: k6 run loadtest/orders.js
k6 run --summary-export=loadtest/summary.json loadtest/orders.js   # also save numbers as JSON
k6 run -e USERS=50 --vus 50 --duration 20s loadtest/orders.js       # quick smoke run first
make recon                                   # afterwards: the books must still balance
```

Do a 20-second smoke run first to catch a broken script cheaply. After the real run, wait a few seconds for the settler to drain, then run `make recon`: a fast exchange whose books don't balance after load is a failed test, whatever the latency.

先跑 20 秒的冒烟测试，低成本地发现脚本问题。正式跑完后，等几秒让结算 goroutine 处理完积压，再跑 `make recon`：压完之后账对不上，延迟再好也算测试失败。

---

## 5. Reading k6 output 读懂 k6 的输出

The block below is **illustrative, not measured**: the numbers are invented to be self-consistent, only so you can practise reading. Never copy them into the README. The exact layout can differ slightly between k6 versions.

下面这段输出是**示意，不是实测**：数字是为了前后自洽编出来的，只用来练习阅读。绝不要抄进 README。不同 k6 版本的排版会略有不同。

```text
  █ THRESHOLDS
    http_req_duration{name:place_order}
    ✗ 'p(95)<200' p(95)=212.40ms
    http_req_failed{name:place_order}
    ✓ 'rate<0.01' rate=0.00%

  █ TOTAL RESULTS
    checks_succeeded...: 100.00% 240000 out of 240000
    HTTP
    http_req_duration..........: avg=99.1ms min=3.2ms med=81.0ms p(90)=171.3ms p(95)=208.9ms p(99)=418.7ms max=1.31s
      { name:place_order }.....: avg=99.4ms min=3.2ms med=81.2ms p(90)=171.9ms p(95)=212.4ms p(99)=420.1ms max=1.31s
    http_req_failed............: 0.00%  0 out of 120400
    http_reqs..................: 120400 1967.3/s
      { name:place_order }.....: 120000 1960.8/s
    EXECUTION
    iterations.................: 120000 1960.8/s
    vus........................: 200    min=200 max=200
```

How to read it. **Throughput**: `http_reqs{name:place_order}` → about 1,960 orders/s (the top-level 1,967/s also counts setup). **Latency**: the `{ name:place_order }` row: median 81 ms, p95 212 ms, p99 420 ms; the max (1.31 s) is a single worst request, interesting but not a statistic. **Errors**: 0%; note that k6 counts every 4xx/5xx as failed, so 422 `INSUFFICIENT_FUNDS` would show up here too. **Consistency check**: 200 VUs ÷ 0.0994 s ≈ 2,012/s, close to the measured 1,960/s, so the numbers agree with each other. **Threshold**: ✗ on p95 means k6 exits non-zero; that does not invalidate the run, it just says the target wasn't met. Report the measured values.

怎么读。**吞吐量**：看 `http_reqs{name:place_order}` → 约每秒 1,960 个订单（上面那行 1,967/s 还算上了 setup）。**延迟**：看 `{ name:place_order }` 那一行：中位数 81 ms，p95 212 ms，p99 420 ms；max（1.31 s）只是最差的那一个请求，值得留意但不是统计量。**错误**：0%；注意 k6 把所有 4xx/5xx 都算失败，所以 422 `INSUFFICIENT_FUNDS` 也会算在这里。**自洽检查**：200 个 VU ÷ 0.0994 秒 ≈ 每秒 2,012 个，和测到的 1,960 接近，说明这些数字彼此吻合。**阈值**：p95 那条是 ✗，k6 会以非零码退出；这不代表这次测试作废，只说明没达到目标。照实报测量值。

---

## 6. Writing results into the README honestly 如实写进 README

An interviewer reads a performance claim looking for the catch. Give them every condition up front: the machine, what exactly was measured, and what was not. Fill this in only from your own k6 output (the `<…>` slots stay empty until you have run it):

面试官读性能数字时，会找里面的猫腻。把所有前提先摆出来：机器、到底测了什么、没测什么。下面的模板只能用你自己的 k6 输出填（`<…>` 的地方在你跑之前一直空着）：

```markdown
## Performance (measured <date>)

| | |
|---|---|
| Scenario | k6 `loadtest/orders.js`: 200 VUs, closed loop, 60 s; 200 users (one per VU); limit orders of 0.0001 BTC at random prices 49,900–50,100 USDT, so many orders cross |
| Measured | `POST /v1/orders` over HTTP: validation → one MySQL transaction (hold + order row) → hand-off to the engine. Matching and settlement are asynchronous and **not** included in latency |
| Throughput | <N> orders/s |
| Latency | p50 <x> ms · p95 <y> ms · p99 <z> ms |
| Errors | <e>% (all 4xx/5xx counted) |
| After the run | `make recon` → `{"ok":true}` |
| Machine | <CPU, cores, RAM, OS>; MySQL 8.0 in Docker Desktop (VM: <n> CPUs, <m> GB); k6 on the **same machine** |
| Build | `go build`, no `-race`, default log level |
```

Rules: use only numbers k6 printed; never round 1,960 up to "~2k" or "thousands of TPS"; say "on my laptop", not "in production"; don't compare with real exchanges; and if you ran it several times, give the range or the median run, not the best one. Get the machine spec with `sysctl -n machdep.cpu.brand_string hw.ncpu hw.memsize`, `sw_vers -productVersion`, and Docker's VM size with `docker info --format '{{.NCPU}} CPUs {{.MemTotal}} bytes'`.

规则：只用 k6 打印出来的数字；不要把 1,960 凑成「约 2k」或「每秒几千笔」；写「在我的笔记本上」，不写「生产环境」；不和真实交易所比较；如果跑了好几次，给出范围或中间那次的结果，不要只挑最好的。机器配置用 `sysctl -n machdep.cpu.brand_string hw.ncpu hw.memsize`、`sw_vers -productVersion` 查，Docker 虚拟机大小用 `docker info --format '{{.NCPU}} CPUs {{.MemTotal}} bytes'` 查。

---

## 7. Common mistakes 常见错误

**Testing a slowed-down build.** Go has no "debug build" switch like a webpack dev build, but three things play that role: a binary built with `-race` (2–10× slower, for tests only), running the server under the VS Code debugger (Delve disables optimisations), and per-request debug logging to the terminal. Load-test the plain `go build` binary with normal logging, and write in the README which build you used.

**测了一个被拖慢的版本。** Go 没有像 webpack 开发构建那样的「调试版」开关，但有三样东西起同样作用：带 `-race` 编译的二进制（慢 2 到 10 倍，只用于测试）、在 VS Code 调试器下跑服务（Delve 会关掉优化）、每个请求都往终端打调试日志。压测要用普通 `go build` 出来的二进制、正常日志级别，并在 README 里写明用的哪个版本。

**One API key for every VU.** With a rate limiter (SPEC's full design has one; this 2-day build doesn't), you would only be measuring how fast the server says 429. Without one, it is still wrong here: all 200 VUs update the **same** `balances` row, so every request waits on one row lock and you measure lock queueing, not the system; that one user runs out of play money within seconds (422s); and crossing orders from the same user trigger self-trade prevention, so no trades happen at all. One user per VU avoids all three.

**所有 VU 共用一个 API key。** 如果有限流（SPEC 的完整设计里有，这个两天版没有），你测到的只是服务器多快地回 429。没有限流也一样不对：200 个 VU 都在更新**同一行** `balances`，每个请求都在等同一把行锁，测到的是排队等锁而不是系统本身；这一个用户几秒钟就把模拟资金花光（一堆 422）；同一个用户的买卖单互相交叉会触发防自成交，于是根本不会有成交。每个 VU 一个用户，三个问题都避开了。

**The load generator on the same machine.** k6, the Go API, MySQL and Docker Desktop's VM all share the same CPU cores, so k6 itself steals CPU from the system under test, and nothing crosses a real network. That is acceptable for a portfolio project, but it must be **stated**, not hidden: "k6 ran on the same machine" in the README is the honest version.

**压测工具和被测系统在同一台机器上。** k6、Go 接口、MySQL 和 Docker Desktop 的虚拟机共用同一批 CPU 核，k6 自己就会抢走被测系统的 CPU，而且请求根本没有经过真实网络。对作品集项目来说可以接受，但必须**写明**而不是藏起来：README 里写「k6 与服务运行在同一台机器上」才是如实的写法。

**Other traps.** Counting a 422 as "the server failed" (it is the test running out of play money: fix the script, don't hide the rate); a 10-second run (too short for the p99 to settle); comparing runs on a fresh database with runs on a database already holding 100,000 orders; and forgetting `make recon` afterwards.

**其他陷阱。** 把 422 当成「服务器出错」（那是测试把模拟资金用完了：改脚本，而不是隐藏错误率）；只跑 10 秒（太短，p99 不稳定）；拿空库上的结果和已有 10 万订单的库上的结果比；以及跑完忘了 `make recon`。

---

## Exercises 练习

**1. Compute the percentiles 算百分位.** Ten request latencies in ms: `4, 5, 5, 6, 6, 7, 8, 9, 10, 300`. Give the average, p50 and p90. Which one belongs in the README headline, and why not the average?

**1. 算百分位。** 十个请求的延迟（毫秒）：`4, 5, 5, 6, 6, 7, 8, 9, 10, 300`。求平均值、p50 和 p90。README 标题里该放哪个？为什么不放平均值？

<details><summary>Answer 答案</summary>

Sum = 360, so average = **36 ms**, which no request actually took. Sorted, p50 is between the 5th and 6th values, **6–7 ms** (k6 interpolates to 6.5); p90 is around the 9th value, **10 ms** (k6's interpolation gives ~39 ms because the 300 is next to it; with only 10 samples percentiles are rough, another reason to run 60 s). Report p50 + p95/p99 together; the average is pulled up by one outlier and describes neither the typical nor the worst request.

总和 360，平均 **36 ms**，没有任何一个请求真的是这个耗时。排序后 p50 在第 5、6 个值之间，**6 到 7 ms**（k6 会插值成 6.5）；p90 大约在第 9 个值，**10 ms**（因为紧挨着 300，k6 插值会得到约 39 ms；只有 10 个样本时百分位很粗，这也是要跑满 60 秒的原因之一）。要把 p50 和 p95/p99 一起报；平均值被一个离群值拉高，既不代表典型请求，也不代表最差请求。
</details>

**2. Predict the throughput 预测吞吐量.** A run with 200 VUs shows an average iteration time of 50 ms. Roughly what req/s does k6 report? You add a MySQL index that makes it 25 ms: what changes, and what stays the same?

**2. 预测吞吐量。** 一次 200 个 VU 的测试，平均每轮耗时 50 ms。k6 大约会报多少 req/s？你加了个 MySQL 索引，耗时降到 25 ms：什么变了，什么没变？

<details><summary>Answer 答案</summary>

200 ÷ 0.05 s ≈ **4,000 req/s**. At 25 ms it becomes ≈ 8,000 req/s: in a closed model, faster responses automatically mean more requests, while the VU count (the concurrency) stays 200. That is why throughput is meaningless without the VU count, and why a load generator that maxes out its own CPU caps the number you can measure.

200 ÷ 0.05 秒 ≈ **每秒 4,000 个**。降到 25 ms 后约每秒 8,000 个：在封闭模型里，响应越快请求就自动越多，而 VU 数（并发数）仍是 200。这就是为什么吞吐量离开 VU 数就没有意义，也是为什么压测工具自己的 CPU 跑满时，会限制你能测到的数字。
</details>

**3. Fix the README sentence 改掉这句 README.** Rewrite honestly: *"Arena Exchange handles 2,000 TPS with sub-100ms latency, production-ready."*

**3. 改掉这句 README。** 如实改写：*「Arena Exchange 能扛 2,000 TPS，延迟低于 100ms，可用于生产。」*

<details><summary>Answer 答案</summary>

Something like: *"On an [CPU/RAM] laptop (k6, API and MySQL-in-Docker on the same machine), 200 concurrent clients placing limit orders for 60 s: [N] orders/s, p50 [x] ms, p95 [y] ms, p99 [z] ms, [e]% errors; recon clean afterwards. Latency covers order acceptance (one DB transaction), not matching or settlement."* (with your own numbers). Problems with the original: "TPS" is vague (trades? requests?), "sub-100ms" hides the tail (which percentile?), no machine or conditions, and "production-ready" is a claim no laptop benchmark supports.

大致这样写：*「在一台 [CPU/内存] 的笔记本上（k6、接口和 Docker 里的 MySQL 在同一台机器），200 个并发客户端持续 60 秒下限价单：每秒 [N] 个订单，p50 [x] ms，p95 [y] ms，p99 [z] ms，错误率 [e]%；之后对账平。延迟只覆盖接单（一个数据库事务），不含撮合和结算。」*（换成你自己的数字）。原句的问题：「TPS」含糊（是成交还是请求？），「低于 100ms」藏起了尾部（哪个百分位？），没有机器和条件，「可用于生产」是任何笔记本压测都支撑不了的说法。
</details>

---

## Cheat sheet 速查表

| I want to… 我想… | Do this 这样做 |
|---|---|
| run the load test 跑压测 | API running from `go build` binary, then `make loadtest` |
| quick smoke run 冒烟测试 | `k6 run -e USERS=50 --vus 50 --duration 20s loadtest/orders.js` |
| override a setting 改参数 | `-e BASE_URL=…`, `--vus`, `--duration`; read with `__ENV.X` |
| save the numbers 保存结果 | `--summary-export=loadtest/summary.json` (git-ignored) |
| see p99 看 p99 | `summaryTrendStats` in `options` (not shown by default) |
| throughput 吞吐量 | `http_reqs{name:place_order}` → the `/s` value |
| latency 延迟 | `http_req_duration{name:place_order}` → med, p(95), p(99) |
| error rate 错误率 | `http_req_failed` (all 4xx/5xx count, including 422) |
| sanity-check numbers 自洽检查 | req/s ≈ VUs ÷ avg iteration time |
| check money after load 压完查账 | `make recon` → `{"ok":true}` |
| README must state README 必写 | machine, Docker VM size, same-machine k6, build, what latency covers, date |
| never 绝不 | `-race` binary, debugger, one API key, best-of-N, numbers you didn't measure |
