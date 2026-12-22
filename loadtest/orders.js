// Load test for POST /v1/orders (PRD F13, TECH-SPEC §12, docs/learn/06-load-testing-k6.md).
// Run against a server built with `go build` (not `go run`, not -race):
//   k6 run loadtest/orders.js                                        # 200 VUs × 60 s, BASE_URL default :18090
//   k6 run -e BASE_URL=http://localhost:8080 loadtest/orders.js      # against `make run`
//   k6 run -e USERS=50 --vus 50 --duration 20s loadtest/orders.js    # quick smoke run first
//   k6 run -e CROSS=0 loadtest/orders.js                             # orders never cross (acceptance only)
// Afterwards run recon (`make recon`): fast numbers with unbalanced books are a failed test.
//
// Rate limits (TECH-SPEC §7.4): start the server with them raised, e.g.
//   ORDER_RATE_PER_SEC=100000 ORDER_BURST=100000 REGISTER_BURST=1000 HTTP_ADDR=:18090 ./bin/exchange
// setup() registers USERS users from ONE address (default limit: 5 per minute), and each VU loops without
// pausing: the measured 1,020–2,345 orders/s over 200 VUs is ~5–12 orders/s per user (under the default
// 20/s), but a smaller run such as 50 VUs can exceed 20/s per user and would be cut down with 429s. We measure the engine and the ledger
// here, not the limiter; its cost is one mutex-guarded map lookup per request.
//
// POST /v1/orders 的压测（PRD F13、技术方案 §12、docs/learn/06-load-testing-k6.md）。
// 要压用 `go build` 编出来的二进制（不是 `go run`，也不带 -race）。命令见上；跑完一定要对账（`make recon`）：
// 数字再快，账不平也算测试失败。
// 限流（技术方案 §7.4）：服务端要放宽限流再压（命令见上）。setup() 从**一个**地址注册 USERS 个用户（默认每分钟 5 个），
// 每个 VU 不停循环：实测 200 个 VU 每秒 1,020–2,345 单，每个用户每秒约 5–12 单（低于默认 20），但 50 个 VU 这样的小规模每个用户可能超过每秒 20 单，会被 429 削掉。
// 这里测的是引擎和账本，不是限流器；限流器每个请求只多一次加锁的 map 查找。
import http from 'k6/http';
import { check } from 'k6';

// Server origin; the API lives under /v1. 服务地址；接口都在 /v1 下。
const BASE = `${__ENV.BASE_URL || 'http://localhost:18090'}/v1`;
// One user per VU: no shared balance row (no lock queue), no self-trade prevention, no 422 from one
// user running dry. 每个 VU 一个用户：不共用余额行（不排队等同一把锁）、不触发防自成交、不会一个人把钱花光。
const USERS = Number(__ENV.USERS || 200);
// CROSS=1 (default): random prices 49,900–50,100 for both sides, so orders often cross and the matching
// engine + settler work too. CROSS=0: buys 49,900.00–49,999.99, sells 50,000.01–50,100.00, so nothing ever
// crosses and the run measures only order acceptance (validation + hold transaction + engine hand-off),
// without the single settler's throughput limit (see docs/bench-k6.txt).
// CROSS=1（默认）：买卖都在 49,900–50,100 随机，经常交叉，撮合和结算也在跑。CROSS=0：买 49,900.00–49,999.99、
// 卖 50,000.01–50,100.00，永远不交叉，只测接单（校验 + 冻结事务 + 交给引擎），不受单个结算 goroutine 吞吐量的限制。
const CROSS = (__ENV.CROSS || '1') !== '0';
const JSON_HDR = { 'Content-Type': 'application/json' };

export const options = {
  vus: 200,
  duration: '60s',
  setupTimeout: '120s',
  // k6's default summary has no p(99); ask for it explicitly. k6 默认汇总没有 p(99)，要显式加上。
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    // Pass/fail lines, not results: the README reports what was measured. 及格线，不是结果；README 写实测值。
    'http_req_failed{name:place_order}': ['rate<0.01'],
    'http_req_duration{name:place_order}': ['p(95)<200'],
    // Makes the place_order count and rate show up in the summary. 让汇总里单独显示下单的数量和速率。
    'http_reqs{name:place_order}': ['count>0'],
  },
};

// setup runs once: register USERS fresh users and claim the faucet for each (10,000 USDT + 1 BTC).
// A 0.0001 BTC buy near 50,000 holds ~5 USDT, so one user can rest ~2,000 buys and 10,000 sells.
// setup 只跑一次：注册 USERS 个新用户，每人领一次水（10,000 USDT + 1 BTC）。50,000 附近买 0.0001 BTC 冻结约 5 USDT，
// 一个用户能挂约 2,000 个买单、10,000 个卖单。
export function setup() {
  const run = Date.now(); // unique emails per run, so register never hits EMAIL_TAKEN 每次跑邮箱都不同，不会撞 EMAIL_TAKEN
  const keys = [];
  for (let i = 0; i < USERS; i++) {
    const reg = http.post(`${BASE}/auth/register`, JSON.stringify({ email: `lt-${run}-${i}@example.test` }), {
      headers: JSON_HDR,
      tags: { name: 'setup' },
    });
    if (reg.status === 429) throw new Error('register rate-limited (429): start the server with REGISTER_BURST >= USERS'); // 放宽注册限流
    if (reg.status !== 201) throw new Error(`register failed: ${reg.status} ${reg.body}`); // no point measuring 没必要继续测
    const key = reg.json('api_key');
    const fau = http.post(`${BASE}/faucet`, null, { headers: { 'X-API-Key': key }, tags: { name: 'setup' } });
    if (fau.status !== 200) throw new Error(`faucet failed: ${fau.status} ${fau.body}`);
    keys.push(key);
  }
  return { keys }; // copied into every VU as `data` 作为 `data` 复制给每个 VU
}

// "49999.99" from an integer tick count, without floating-point division (integers, like the Go side).
// 从整数档数拼出 "49999.99"，不用浮点除法（和 Go 那边一样只用整数）。
function ticksToPrice(ticks) {
  return `${Math.floor(ticks / 100)}.${String(ticks % 100).padStart(2, '0')}`;
}

// The default function runs in a loop in every VU for the whole duration. 每个 VU 在整个时长里循环执行它。
export default function (data) {
  const key = data.keys[(__VU - 1) % data.keys.length]; // __VU starts at 1 __VU 从 1 开始
  const side = Math.random() < 0.5 ? 'buy' : 'sell';
  // Whole ticks (0.01 USDT) only, so no INVALID_TICK. With CROSS, 49,900.00 … 50,100.00 for both sides:
  // buys and sells cross often, so matching and settlement run too (asynchronously, after the response;
  // not part of the measured latency). Without CROSS, bids stay below 50,000.00 and asks above it.
  // 只用整档价格（0.01 USDT），不会 INVALID_TICK。CROSS 时买卖都在 49,900.00 到 50,100.00：经常交叉，撮合和结算
  // 也在跑（异步、在响应之后，不计入延迟）。不 CROSS 时买价都低于 50,000.00、卖价都高于它。
  let ticks;
  if (CROSS) ticks = 4_990_000 + Math.floor(Math.random() * 20_001);
  else if (side === 'buy') ticks = 4_990_000 + Math.floor(Math.random() * 10_000); // 49,900.00–49,999.99
  else ticks = 5_000_001 + Math.floor(Math.random() * 10_000); // 50,000.01–50,100.00
  const body = JSON.stringify({ side, price: ticksToPrice(ticks), qty: '0.0001' }); // 1 lot 一手

  const res = http.post(`${BASE}/orders`, body, {
    headers: {
      ...JSON_HDR,
      'X-API-Key': key,
      // A new key per request = a new order; a repeated key would replay the first order (200).
      // 每个请求一个新键 = 一张新单；重复的键只会重放第一张单（200）。
      'Idempotency-Key': `lt-${__VU}-${__ITER}-${Date.now()}`,
    },
    tags: { name: 'place_order' },
  });

  check(res, {
    'status is 201': (r) => r.status === 201,
    'not out of play money (422)': (r) => r.status !== 422,
    'not rate-limited (429; raise ORDER_RATE_PER_SEC)': (r) => r.status !== 429,
  });
}
