// API types, field-for-field from docs/openapi.yaml (the source of truth for field names).
// 接口类型，字段和 docs/openapi.yaml 一一对应（字段名以它为准）。
//
// Amounts and IDs are STRINGS on purpose: a JS number is a float64, so money would pick up rounding
// errors and int64 IDs above 2^53 would silently change (TECH-SPEC §2.4, learn/05 §5).
// 金额和 ID 故意用字符串：JS 的 number 是 float64，金额会有舍入误差，超过 2^53 的 int64 ID 会悄悄变掉。

/** A decimal amount as the API sends it, e.g. "50000.00", "0.5000", "9500.000000". 十进制金额字符串。 */
export type Decimal = string;

/** An int64 ID sent as a string. 用字符串传的 int64 ID。 */
export type Id = string;

/** Order side. 买卖方向。 */
export type Side = "buy" | "sell";

/** Every status an order can have (TECH-SPEC §6.3; `rejected` = engine queue was full). 订单状态。 */
export type OrderStatus = "new" | "partially_filled" | "filled" | "cancelled" | "rejected";

/** The two assets of the BTC-USDT market. 两种资产。 */
export type Asset = "USDT" | "BTC";

/** One row of GET /balances. 余额一行：可用 + 冻结。 */
export interface Balance {
  asset: Asset;
  available: Decimal;
  held: Decimal;
}

/** An order as returned by POST/GET/DELETE /orders. 订单对象。 */
export interface Order {
  id: Id;
  side: Side;
  price: Decimal;
  qty: Decimal;
  filled_qty: Decimal;
  status: OrderStatus;
  client_order_id: string | null;
  created_at: string; // RFC 3339 UTC
}

/** One of my trades (GET /trades/mine). `fee` is USDT and non-zero only for the seller. 我的一笔成交。 */
export interface Trade {
  id: Id;
  side: Side;
  price: Decimal;
  qty: Decimal;
  fee: Decimal;
  created_at: string;
}

/** One book level: [price, total qty at that price]. 订单簿一档：[价格, 该价总数量]。 */
export type Level = [Decimal, Decimal];

/** GET /markets/BTC-USDT/book. Best price first: bids high→low, asks low→high. 最优价在前。 */
export interface Book {
  bids: Level[];
  asks: Level[];
}

/** Body of POST /orders. 下单请求体。 */
export interface PlaceOrderInput {
  side: Side;
  price: Decimal;
  qty: Decimal;
  client_order_id?: string;
}

/** Response of POST /auth/register. The key is shown once; the server keeps only its hash. 注册返回，key 只显示一次。 */
export interface RegisterResult {
  user_id: Id;
  api_key: string;
}

/** Response of POST /faucet. 领水返回。 */
export interface FaucetResult {
  balances: Balance[];
}

/** Error codes from TECH-SPEC §7 / openapi `Error.code`. 错误码。 */
export type ErrorCode =
  | "INVALID_REQUEST"
  | "MISSING_IDEMPOTENCY_KEY"
  | "INVALID_TICK"
  | "INVALID_LOT"
  | "OUT_OF_BOUNDS"
  | "UNAUTHORIZED"
  | "ORDER_NOT_FOUND"
  | "EMAIL_TAKEN"
  | "FAUCET_ALREADY_CLAIMED"
  | "ORDER_NOT_OPEN"
  | "CLIENT_ORDER_ID_TAKEN"
  | "INSUFFICIENT_FUNDS"
  | "BUSY"
  | "TIMEOUT"
  | "INTERNAL";

/** The one error shape every endpoint uses. 所有接口共用的错误格式。 */
export interface ApiErrorBody {
  error: { code: ErrorCode; message: string; request_id: string };
}
