// In-memory stand-in for the Go API, used when NEXT_PUBLIC_MOCK=1 (the dev default until Lane D lands).
// It speaks the same HTTP contract as docs/openapi.yaml: same paths, status codes, JSON fields and
// `{"error":{code,message,request_id}}` errors, so lib/api.ts and every component run unchanged.
// 用内存模拟 Go 接口，NEXT_PUBLIC_MOCK=1 时启用（D 线做完之前的开发默认）。它遵守 docs/openapi.yaml 的同一套约定：
// 路径、状态码、JSON 字段、错误格式都一样，所以 lib/api.ts 和所有组件不用改一行。
//
// Money math here mirrors TECH-SPEC §2–§3 with BigInt integers in the smallest unit (micro-USDT, sat),
// never floats; amounts leave as decimal strings, like the real API.
// 这里的金额计算照 TECH-SPEC §2–§3，用 BigInt 存最小单位整数（micro-USDT、聪），不用浮点数；出去时转成十进制字符串，和真接口一样。
//
// State lives in localStorage ("arena.mock.v1"), reloaded on every request, so a page reload or a second
// tab sees the same exchange. A built-in market maker ("mm") keeps liquidity in the book; it does not
// exist in the real system.
// 状态存在 localStorage（"arena.mock.v1"），每个请求都重新读，所以刷新页面或开第二个标签页看到的是同一个交易所。
// 内置一个做市商（"mm"）往订单簿里放流动性，真实系统里没有它。
import type { Asset, Balance, Order, OrderStatus, Side, Trade } from "./types";

// BigInt(...) instead of 10000n literals: tsconfig targets ES2017, which has no BigInt literal syntax.
// 用 BigInt(...) 而不是 10000n 字面量：tsconfig 的 target 是 ES2017，不支持 BigInt 字面量语法。
const ZERO = BigInt(0);
const TICK = BigInt(10_000); // 0.01 USDT in micro-USDT 价格档位
const LOT = BigInt(10_000); // 0.0001 BTC in sat 数量手数
const MAX_PRICE = BigInt("1000000000000"); // 1,000,000 USDT
const MAX_QTY = BigInt("10000000000"); // 100 BTC
const FAUCET_USDT = BigInt("10000000000"); // 10,000 USDT
const FAUCET_BTC = BigInt("100000000"); // 1 BTC
const SCALE: Record<Asset, number> = { USDT: 6, BTC: 8 };

const STORAGE_KEY = "arena.mock.v1";
const LATENCY_MS = 60; // pretend network delay, so loading states are visible 假装有网络延迟
const BOT = "mm"; // market-maker user id 做市商的用户 id
const TAKER = "taker"; // a second bot that sometimes trades, so the Market Trades feed moves 偶尔成交的第二个机器人，让最新成交有变化
const MID = BigInt("50000000000"); // 50,000 USDT: where the seeded book is centred 初始订单簿的中间价
const STEP = BigInt("10000000"); // 10 USDT between the bot's levels 做市商每档间隔 10 USDT
const BOT_LEVELS = 6; // the bot keeps at least this many orders per side 每边至少保留的挂单数
const BOT_TICK_MS = 1500; // how often the bot moves the book 做市商多久动一次

interface Bucket {
  available: bigint;
  held: bigint;
}
interface MockUser {
  id: string;
  email: string;
  apiKey: string; // the real server stores only a SHA-256 hash; the mock keeps it plain 真服务器只存哈希
  USDT: Bucket;
  BTC: Bucket;
  faucetDay: string | null; // UTC date of the last faucet claim 上次领水的 UTC 日期
}
interface MockOrder {
  id: bigint; // time-ordered, so id order = time priority (TECH-SPEC §5.1) 订单号随时间递增
  userId: string;
  side: Side;
  price: bigint; // micro-USDT
  qty: bigint; // sat
  filled: bigint; // sat
  status: OrderStatus;
  clientOrderId: string | null;
  createdAt: string;
}
interface MockTrade {
  id: bigint;
  buyerId: string;
  sellerId: string;
  price: bigint;
  qty: bigint;
  fee: bigint; // micro-USDT, paid by the seller 卖方付
  createdAt: string;
}
interface State {
  users: MockUser[];
  orders: MockOrder[];
  trades: MockTrade[];
  idem: Record<string, string>; // "order:<user>:<Idempotency-Key>" → order id (TECH-SPEC §3.5)
  nextId: string; // bigint as string 下一个 id
  nextReq: number;
  lastBotTick: number;
}

// ---------- persistence 持久化 ----------

// JSON can't hold BigInt, so wrap it as {"$big":"123"} on the way out and unwrap on the way in.
// JSON 存不了 BigInt，写出时包成 {"$big":"123"}，读入时再还原。
const replacer = (_k: string, v: unknown) => (typeof v === "bigint" ? { $big: v.toString() } : v);
const reviver = (_k: string, v: unknown) =>
  v && typeof v === "object" && "$big" in v ? BigInt((v as { $big: string }).$big) : v;

function seed(): State {
  const s: State = { users: [], orders: [], trades: [], idem: {}, nextId: "1000000000001", nextReq: 1, lastBotTick: Date.now() };
  // A fixed, deterministic starting book so screenshots and demos look the same every time
  // (lastBotTick = now: the bot first moves BOT_TICK_MS after a reset).
  // 固定的初始订单簿，截图和演示每次都一样（lastBotTick 设为现在：重置后过 BOT_TICK_MS 做市商才第一次动）。
  const qtys = ["300", "1200", "500", "2500", "800", "1500"].map(BigInt); // in lots 单位：手
  qtys.forEach((lots, i) => {
    const k = BigInt(i + 1);
    addOrder(s, BOT, "sell", MID + STEP * k, lots * LOT);
    addOrder(s, BOT, "buy", MID - STEP * k, lots * LOT);
  });
  return s;
}

function load(): State {
  const raw = localStorage.getItem(STORAGE_KEY);
  if (raw) {
    try {
      return JSON.parse(raw, reviver) as State;
    } catch {
      // Corrupt or from an older shape: start over. 数据坏了或格式旧了，就重新开始。
    }
  }
  return seed();
}

function save(s: State): void {
  // Keep storage small: drop finished bot orders and old trades. 控制大小：删掉机器人已结束的单和太旧的成交。
  s.orders = s.orders.filter((o) => (o.userId !== BOT && o.userId !== TAKER) || isOpen(o));
  s.trades = s.trades.slice(-500);
  localStorage.setItem(STORAGE_KEY, JSON.stringify(s, replacer));
}

/**
 * Wipe the mock exchange back to its seeded book (used by the `?demo=1` script).
 * 把 mock 交易所重置回初始订单簿（`?demo=1` 演示脚本用）。
 */
export function resetMock(): void {
  save(seed());
}

// ---------- money helpers 金额工具 ----------

/**
 * "50000.00" → 50000000000n at `scale` decimals; null if it isn't a plain decimal (no sign, no exponent,
 * no comma, digits on both sides of the dot: the same `^\d+(\.\d+)?$` rule as the server) or has more
 * decimals than `scale`.
 * 把十进制字符串按 `scale` 位小数转成整数；不是纯十进制（和服务端同一条 `^\d+(\.\d+)?$` 规则）或小数位比 scale 多就返回 null。
 */
function parseUnits(s: string, scale: number): bigint | null {
  if (!/^\d+(\.\d+)?$/.test(s)) return null;
  const [int, frac = ""] = s.split(".");
  if (frac.length > scale) return null;
  return BigInt(int + frac.padEnd(scale, "0"));
}

/** 50000000000n (scale 6) → "50000.00" with `dp` decimals (truncating). 整数转十进制字符串。 */
function formatUnits(units: bigint, scale: number, dp: number): string {
  const s = units.toString().padStart(scale + 1, "0");
  const int = s.slice(0, s.length - scale);
  const frac = s.slice(s.length - scale).slice(0, dp);
  return dp > 0 ? `${int}.${frac}` : int;
}

const fmtPrice = (p: bigint) => formatUnits(p, 6, 2); // tick → 2 dp
const fmtQty = (q: bigint) => formatUnits(q, 8, 4); // lot → 4 dp
const fmtUSDT = (a: bigint) => formatUnits(a, 6, 6);

/** quote = ticks × lots, exact and overflow-free (TECH-SPEC §2.2). 成交金额 = 档数 × 手数。 */
const quoteOf = (price: bigint, qty: bigint) => (price / TICK) * (qty / LOT);
/** Seller fee: 10 bps of the quote, rounded down (TECH-SPEC §2.3). 卖方手续费 0.1%，向下取整。 */
const feeOf = (quote: bigint) => (quote * BigInt(10)) / BigInt(10_000);

const isOpen = (o: MockOrder) => o.status === "new" || o.status === "partially_filled";
const remaining = (o: MockOrder) => o.qty - o.filled;
const minBig = (a: bigint, b: bigint) => (a < b ? a : b);

function nextId(s: State): bigint {
  const id = BigInt(s.nextId);
  s.nextId = (id + BigInt(1)).toString();
  return id;
}

/** What placing this order holds: USDT ticks×lots for a buy, the BTC qty for a sell (TECH-SPEC §3.3b). 冻结额。 */
const holdOf = (side: Side, price: bigint, qty: bigint) => (side === "buy" ? quoteOf(price, qty) : qty);

// ---------- responses 响应 ----------

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

function fail(s: State, status: number, code: string, message: string): Response {
  return json(status, { error: { code, message, request_id: `mock-${s.nextReq++}` } });
}

const orderJSON = (o: MockOrder): Order => ({
  id: o.id.toString(),
  side: o.side,
  price: fmtPrice(o.price),
  qty: fmtQty(o.qty),
  filled_qty: fmtQty(o.filled),
  status: o.status,
  client_order_id: o.clientOrderId,
  created_at: o.createdAt,
});

const balancesJSON = (u: MockUser): Balance[] =>
  (["USDT", "BTC"] as const).map((asset) => ({
    asset,
    available: formatUnits(u[asset].available, SCALE[asset], SCALE[asset]),
    held: formatUnits(u[asset].held, SCALE[asset], SCALE[asset]),
  }));

// ---------- matching + settlement 撮合和结算 ----------

/** Create an open order row (the hold, if any, was already taken by the caller). 新建一张挂单。 */
function addOrder(s: State, userId: string, side: Side, price: bigint, qty: bigint, clientOrderId: string | null = null) {
  const o: MockOrder = {
    id: nextId(s),
    userId,
    side,
    price,
    qty,
    filled: ZERO,
    status: "new",
    clientOrderId,
    createdAt: new Date().toISOString(),
  };
  s.orders.push(o);
  return o;
}

const userById = (s: State, id: string) => s.users.find((u) => u.id === id);

/** Give back the hold of the unfilled remainder (TECH-SPEC §3.3d). 退回未成交部分的冻结。 */
function releaseRemainder(s: State, o: MockOrder): void {
  const u = userById(s, o.userId);
  if (!u) return; // the bot has no balances 做市商没有余额
  const amount = holdOf(o.side, o.price, remaining(o));
  const bucket = o.side === "buy" ? u.USDT : u.BTC;
  bucket.held -= amount;
  bucket.available += amount;
}

/**
 * Settle one fill at the maker's price (TECH-SPEC §3.3c): the buyer's hold for this fill was taken at
 * the buyer's limit, so any price improvement is refunded; the seller receives quote minus fee.
 * 按 maker 价格结算一笔成交（TECH-SPEC §3.3c）：买方这部分是按自己的限价冻结的，所以更优价的差额退回；卖方收到成交额减手续费。
 */
function settle(s: State, buyOrder: MockOrder, sellOrder: MockOrder, price: bigint, qty: bigint): void {
  const quote = quoteOf(price, qty);
  const fee = feeOf(quote);
  const buyer = userById(s, buyOrder.userId);
  if (buyer) {
    const heldUsed = quoteOf(buyOrder.price, qty);
    buyer.USDT.held -= heldUsed;
    buyer.USDT.available += heldUsed - quote; // refund for price improvement 更优价退款
    buyer.BTC.available += qty;
  }
  const seller = userById(s, sellOrder.userId);
  if (seller) {
    seller.BTC.held -= qty;
    seller.USDT.available += quote - fee;
  }
  for (const o of [buyOrder, sellOrder]) {
    o.filled += qty;
    o.status = remaining(o) === ZERO ? "filled" : "partially_filled";
  }
  s.trades.push({
    id: nextId(s),
    buyerId: buyOrder.userId,
    sellerId: sellOrder.userId,
    price,
    qty,
    fee,
    createdAt: new Date().toISOString(),
  });
}

/** Opposite-side open orders, best price first, then oldest (price-time priority). 对手方挂单，价格优先、时间优先。 */
function bookSide(s: State, side: Side): MockOrder[] {
  return s.orders
    .filter((o) => isOpen(o) && o.side === side)
    .sort((a, b) => {
      if (a.price !== b.price) return side === "buy" ? (a.price > b.price ? -1 : 1) : a.price < b.price ? -1 : 1;
      return a.id < b.id ? -1 : 1;
    });
}

/**
 * Match a new taker against the book (TECH-SPEC §5.3), including self-trade prevention: meeting your
 * own resting order cancels the rest of the taker.
 * 把新订单和订单簿撮合（TECH-SPEC §5.3），带防自成交：碰到自己的挂单时，taker 剩余部分直接撤销。
 */
function match(s: State, taker: MockOrder): void {
  for (const maker of bookSide(s, taker.side === "buy" ? "sell" : "buy")) {
    if (remaining(taker) === ZERO) return;
    const crosses = taker.side === "buy" ? taker.price >= maker.price : taker.price <= maker.price;
    if (!crosses) return;
    if (maker.userId === taker.userId) {
      releaseRemainder(s, taker);
      taker.status = "cancelled";
      return;
    }
    const qty = minBig(remaining(taker), remaining(maker));
    if (taker.side === "buy") settle(s, taker, maker, maker.price, qty);
    else settle(s, maker, taker, maker.price, qty);
  }
}

// ---------- the market maker 做市商 ----------

const ceilTo = (x: bigint, step: bigint) => ((x + step - BigInt(1)) / step) * step;
const floorTo = (x: bigint, step: bigint) => (x / step) * step;
const randInt = (lo: number, hi: number) => lo + Math.floor(Math.random() * (hi - lo + 1));

/** Add one bot order on `side`, always behind the best opposite price so it never trades. 做市商挂一单，永不成交。 */
function addBotOrder(s: State, side: Side): void {
  const bestBid = bookSide(s, "buy")[0]?.price;
  const bestAsk = bookSide(s, "sell")[0]?.price;
  const k = BigInt(randInt(0, BOT_LEVELS - 1));
  const price =
    side === "sell"
      ? ceilTo((bestBid ?? MID) + TICK, STEP) + STEP * k
      : floorTo((bestAsk ?? MID) - TICK, STEP) - STEP * k;
  if (price <= ZERO) return;
  addOrder(s, BOT, side, price, BigInt(randInt(20, 3000)) * LOT);
}

/**
 * The taker bot hits the best opposite price with 1–50 lots through the normal match(), so its fills
 * follow price-time priority (it may fill YOUR resting order too, like a real market). Whatever doesn't
 * fill is cancelled; the taker has no balances, so nothing is held or released for it.
 * taker 机器人用 1–50 手吃掉对手方最优价，走的是正常的 match()，所以成交遵守价格优先、时间优先（也可能吃到你的挂单，
 * 和真实市场一样）。没成交的部分直接撤掉；taker 没有余额，不涉及冻结和解冻。
 */
function takerTrade(s: State): void {
  const side: Side = Math.random() < 0.5 ? "buy" : "sell";
  const best = bookSide(s, side === "buy" ? "sell" : "buy")[0];
  if (!best) return;
  const o = addOrder(s, TAKER, side, best.price, BigInt(randInt(1, 50)) * LOT);
  match(s, o);
  if (isOpen(o)) o.status = "cancelled";
}

/**
 * Called on book reads: at most every BOT_TICK_MS, maybe let the taker trade, swap one bot order for a
 * new one and refill each side to BOT_LEVELS, so the book moves and refills after you trade into it.
 * 读订单簿时调用：最多每 BOT_TICK_MS 一次，可能让 taker 成交一笔，换掉做市商的一张单，并把每边补到 BOT_LEVELS 张，
 * 订单簿会动，被吃掉后也会补上。
 */
function botTick(s: State): void {
  const now = Date.now();
  if (now - s.lastBotTick < BOT_TICK_MS) return;
  s.lastBotTick = now;
  if (Math.random() < 0.6) takerTrade(s);
  const side: Side = Math.random() < 0.5 ? "buy" : "sell";
  const mine = s.orders.filter((o) => o.userId === BOT && o.side === side && isOpen(o));
  if (mine.length > 0) mine[randInt(0, mine.length - 1)].status = "cancelled";
  for (const sd of ["buy", "sell"] as const) {
    let n = s.orders.filter((o) => o.userId === BOT && o.side === sd && isOpen(o)).length;
    for (; n < BOT_LEVELS; n++) addBotOrder(s, sd);
  }
}

// ---------- routes 路由 ----------

function randomKey(): string {
  const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789";
  const bytes = crypto.getRandomValues(new Uint8Array(24));
  return "ak_" + Array.from(bytes, (b) => alphabet[b % alphabet.length]).join("");
}

function readBody(body: RequestInit["body"]): Record<string, unknown> | null {
  if (typeof body !== "string") return null;
  try {
    const v: unknown = JSON.parse(body);
    return v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

/**
 * Validate price/qty like the server: format → INVALID_REQUEST, ≤0 or above max → OUT_OF_BOUNDS,
 * not a multiple of tick/lot → INVALID_TICK / INVALID_LOT. Returns the units or an error Response.
 * 和服务端一样校验价格和数量：格式错 → INVALID_REQUEST，≤0 或超上限 → OUT_OF_BOUNDS，不是档位/手数整数倍 → INVALID_TICK / INVALID_LOT。
 */
function parseAmount(s: State, v: unknown, what: "price" | "qty"): bigint | Response {
  const scale = what === "price" ? 6 : 8;
  const step = what === "price" ? TICK : LOT;
  const max = what === "price" ? MAX_PRICE : MAX_QTY;
  const notMultiple = what === "price" ? "INVALID_TICK" : "INVALID_LOT";
  if (typeof v !== "string" || !/^\d+(\.\d+)?$/.test(v)) {
    return fail(s, 400, "INVALID_REQUEST", `${what} must be a decimal string like "50000.00"`);
  }
  const units = parseUnits(v, scale);
  if (units === null) return fail(s, 400, notMultiple, `${what} has too many decimals`);
  if (units === ZERO || units > max) return fail(s, 400, "OUT_OF_BOUNDS", `${what} out of range`);
  if (units % step !== ZERO) return fail(s, 400, notMultiple, `${what} must be a multiple of ${what === "price" ? "0.01" : "0.0001"}`);
  return units;
}

function route(s: State, method: string, path: string, q: URLSearchParams, h: Headers, body: RequestInit["body"]): Response {
  // Public endpoints 公开接口
  if (method === "POST" && path === "/auth/register") {
    const email = readBody(body)?.email;
    if (typeof email !== "string" || !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) {
      return fail(s, 400, "INVALID_REQUEST", "email is required");
    }
    if (s.users.some((u) => u.email.toLowerCase() === email.toLowerCase())) {
      return fail(s, 409, "EMAIL_TAKEN", "email already registered");
    }
    const user: MockUser = {
      id: String(s.users.length + 1),
      email,
      apiKey: randomKey(),
      USDT: { available: ZERO, held: ZERO },
      BTC: { available: ZERO, held: ZERO },
      faucetDay: null,
    };
    s.users.push(user);
    return json(201, { user_id: user.id, api_key: user.apiKey });
  }
  if (method === "GET" && path === "/markets/BTC-USDT/book") {
    const depth = Number(q.get("depth") ?? "10");
    if (!Number.isInteger(depth) || depth < 1 || depth > 50) return fail(s, 400, "INVALID_REQUEST", "depth must be 1..50");
    botTick(s);
    // Aggregate orders into price levels, best first. 把订单按价格聚合成档位，最优价在前。
    const levels = (side: Side) => {
      const out: [bigint, bigint][] = [];
      for (const o of bookSide(s, side)) {
        const last = out[out.length - 1];
        if (last && last[0] === o.price) last[1] += remaining(o);
        else if (out.length < depth) out.push([o.price, remaining(o)]);
        else break;
      }
      return out.map(([p, qty]) => [fmtPrice(p), fmtQty(qty)]);
    };
    return json(200, { bids: levels("buy"), asks: levels("sell") });
  }
  if (method === "GET" && path === "/markets/BTC-USDT/trades") {
    // Public trade feed: every fill, newest first, as {id, price, qty, time}; limit 1..100, default 50.
    // 公开成交流：所有成交，新的在前，格式 {id, price, qty, time}；limit 1..100，默认 50。
    const limit = Number(q.get("limit") ?? "50");
    if (!Number.isInteger(limit) || limit < 1 || limit > 100) return fail(s, 400, "INVALID_REQUEST", "limit must be 1..100");
    const trades = s.trades
      .slice(-limit)
      .reverse()
      .map((t) => ({ id: t.id.toString(), price: fmtPrice(t.price), qty: fmtQty(t.qty), time: t.createdAt }));
    return json(200, { trades });
  }

  // Everything else needs X-API-Key. 其余接口都要 X-API-Key。
  const user = s.users.find((u) => u.apiKey === h.get("X-API-Key"));
  if (!user) return fail(s, 401, "UNAUTHORIZED", "missing or invalid API key");

  if (method === "POST" && path === "/faucet") {
    const today = new Date().toISOString().slice(0, 10); // UTC day 按 UTC 日期
    if (user.faucetDay === today) return fail(s, 409, "FAUCET_ALREADY_CLAIMED", "faucet already claimed today (UTC)");
    user.faucetDay = today;
    user.USDT.available += FAUCET_USDT;
    user.BTC.available += FAUCET_BTC;
    return json(200, { balances: balancesJSON(user) });
  }
  if (method === "GET" && path === "/balances") return json(200, balancesJSON(user));

  if (method === "POST" && path === "/orders") {
    const idemKey = h.get("Idempotency-Key");
    if (!idemKey) return fail(s, 400, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required");
    // Same key again → the ORIGINAL order with 200, even if the body differs; no second hold.
    // 同一个键再来 → 返回原订单（200），即使请求体不同；不会冻结第二次。
    const ns = `order:${user.id}:${idemKey}`;
    const prior = s.orders.find((o) => o.id.toString() === s.idem[ns]);
    if (prior) return json(200, orderJSON(prior));

    const b = readBody(body);
    if (!b || (b.side !== "buy" && b.side !== "sell")) return fail(s, 400, "INVALID_REQUEST", "side must be buy or sell");
    const price = parseAmount(s, b.price, "price");
    if (price instanceof Response) return price;
    const qty = parseAmount(s, b.qty, "qty");
    if (qty instanceof Response) return qty;
    const cid = b.client_order_id;
    if (cid !== undefined && (typeof cid !== "string" || cid.length > 64)) {
      return fail(s, 400, "INVALID_REQUEST", "client_order_id must be a string ≤ 64 chars");
    }

    const side: Side = b.side;
    const hold = holdOf(side, price, qty);
    const bucket = side === "buy" ? user.USDT : user.BTC;
    if (bucket.available < hold) return fail(s, 422, "INSUFFICIENT_FUNDS", "not enough available balance");
    bucket.available -= hold; // available → held, together with the order row 冻结和订单一起写
    bucket.held += hold;
    const order = addOrder(s, user.id, side, price, qty, (cid as string | undefined) ?? null);
    s.idem[ns] = order.id.toString();
    // The real API answers after commit, without waiting for matching, so it returns status "new".
    // 真接口提交后就返回，不等撮合，所以返回的状态是 "new"。
    const created = orderJSON(order);
    match(s, order);
    return json(201, created);
  }
  if (method === "GET" && path === "/orders") {
    const status = q.get("status") ?? "open";
    if (status !== "open" && status !== "all") return fail(s, 400, "INVALID_REQUEST", "status must be open or all");
    const mine = s.orders
      .filter((o) => o.userId === user.id && (status === "all" || isOpen(o)))
      .sort((a, b) => (a.id < b.id ? 1 : -1)); // newest first 新的在前
    return json(200, mine.map(orderJSON));
  }
  const cancelMatch = /^\/orders\/([^/]+)$/.exec(path);
  if (method === "DELETE" && cancelMatch) {
    const id = decodeURIComponent(cancelMatch[1]);
    // Someone else's order is "not found" too: don't reveal that it exists (PLAN review focus 3).
    // 别人的订单也回「不存在」，不暴露它存在。
    const o = s.orders.find((x) => x.id.toString() === id && x.userId === user.id);
    if (!o) return fail(s, 404, "ORDER_NOT_FOUND", "order not found");
    if (!isOpen(o)) return fail(s, 409, "ORDER_NOT_OPEN", `order is ${o.status}`);
    releaseRemainder(s, o); // only the unfilled remainder 只退未成交部分
    o.status = "cancelled";
    return json(200, orderJSON(o));
  }
  if (method === "GET" && path === "/trades/mine") {
    const limit = Number(q.get("limit") ?? "50");
    if (!Number.isInteger(limit) || limit < 1 || limit > 200) return fail(s, 400, "INVALID_REQUEST", "limit must be 1..200");
    const mine: Trade[] = s.trades
      .filter((t) => t.buyerId === user.id || t.sellerId === user.id)
      .reverse() // newest first 新的在前
      .slice(0, limit)
      .map((t) => {
        const side: Side = t.buyerId === user.id ? "buy" : "sell";
        return {
          id: t.id.toString(),
          side,
          price: fmtPrice(t.price),
          qty: fmtQty(t.qty),
          fee: fmtUSDT(side === "sell" ? t.fee : ZERO),
          created_at: t.createdAt,
        };
      });
    return json(200, mine);
  }
  return fail(s, 404, "INVALID_REQUEST", `no route ${method} ${path}`);
}

/**
 * A drop-in for `fetch(url, init)` that answers from the mock exchange instead of the network.
 * 可直接替换 `fetch(url, init)` 的函数：不走网络，由 mock 交易所回答。
 */
export async function mockFetch(url: string, init: RequestInit = {}): Promise<Response> {
  await new Promise((r) => setTimeout(r, LATENCY_MS));
  const u = new URL(url, "http://mock.local");
  const path = u.pathname.replace(/^\/api/, "");
  const method = (init.method ?? "GET").toUpperCase();
  const s = load();
  let res: Response;
  try {
    res = route(s, method, path, u.searchParams, new Headers(init.headers), init.body);
  } catch (e) {
    console.error("mock: unexpected error", e);
    res = fail(s, 500, "INTERNAL", "mock crashed; see the browser console");
  }
  save(s);
  return res;
}
