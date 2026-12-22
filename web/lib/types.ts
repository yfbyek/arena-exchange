// API types, derived from the GENERATED lib/api-types.ts, which `pnpm gen:api` writes from
// docs/openapi.yaml (the single source of truth for field names). Nothing here is typed by hand: change
// the spec, run `pnpm gen:api`, and TypeScript points at every line that no longer fits. CI re-runs the
// generator and fails if lib/api-types.ts is out of date (TECH-SPEC §10, learn/09).
// 接口类型，全部从**生成的** lib/api-types.ts 推导出来；那个文件由 `pnpm gen:api` 根据 docs/openapi.yaml（字段名的唯一来源）生成。
// 这里没有一个字段是手写的：改规范、跑 `pnpm gen:api`，TypeScript 就会指出每一行对不上的代码。CI 会重新生成，
// lib/api-types.ts 过期就失败（TECH-SPEC §10，learn/09）。
//
// Amounts and IDs are STRINGS on purpose: a JS number is a float64, so money would pick up rounding
// errors and int64 IDs above 2^53 would silently change (TECH-SPEC §2.4, learn/05 §5).
// 金额和 ID 故意用字符串：JS 的 number 是 float64，金额会有舍入误差，超过 2^53 的 int64 ID 会悄悄变掉。
import type { components } from "./api-types";

/** Every named schema of docs/openapi.yaml (`components.schemas`). 规范里所有具名结构。 */
type Schemas = components["schemas"];

/** A decimal amount as the API sends it, e.g. "50000.00", "0.5000", "9500.000000". 十进制金额字符串。 */
export type Decimal = string;

/** An int64 ID sent as a string. 用字符串传的 int64 ID。 */
export type Id = Schemas["Id"];

/** Order side. 买卖方向。 */
export type Side = Schemas["Side"];

/** Every status an order can have (TECH-SPEC §6.3; `rejected` = engine queue was full). 订单状态。 */
export type OrderStatus = Schemas["OrderStatus"];

/** The two assets of the BTC-USDT market. 两种资产。 */
export type Asset = Schemas["Asset"];

/** One row of GET /balances. 余额一行：可用 + 冻结。 */
export type Balance = Schemas["Balance"];

/** An order as returned by POST/GET/DELETE /orders. 订单对象。 */
export type Order = Schemas["Order"];

/** One of my trades (GET /trades/mine). `fee` is USDT and non-zero only for the seller. 我的一笔成交。 */
export type Trade = Schemas["MyTrade"];

/** One book level: [price, total qty at that price] (a tuple thanks to `--array-length`). 订单簿一档。 */
export type Level = Schemas["BookLevel"];

/** GET /markets/BTC-USDT/book and the `book` stream event. Best price first: bids high→low, asks low→high. 最优价在前。 */
export type Book = Schemas["Book"];

/** One public trade (GET /markets/BTC-USDT/trades, `trades` stream event): no users, no fee. 一笔公开成交。 */
export type MarketTrade = Schemas["MarketTrade"];

/** Body of GET /markets/BTC-USDT/trades and data of the `trades` stream event: `{trades}`, newest first. 公开成交列表。 */
export type MarketTradesResult = Schemas["MarketTrades"];

/** Body of POST /orders. 下单请求体。 */
export type PlaceOrderInput = Schemas["PlaceOrderRequest"];

/** Response of POST /auth/register. The key is shown once; the server keeps only its hash. 注册返回，key 只显示一次。 */
export type RegisterResult = Schemas["RegisterResponse"];

/** Response of POST /faucet. 领水返回。 */
export type FaucetResult = Schemas["FaucetResponse"];

/** Error codes from TECH-SPEC §7 / openapi `ErrorCode`. 错误码。 */
export type ErrorCode = Schemas["ErrorCode"];

/** The one error shape every endpoint uses. 所有接口共用的错误格式。 */
export type ApiErrorBody = Schemas["Error"];
