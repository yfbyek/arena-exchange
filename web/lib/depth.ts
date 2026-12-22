// Depth bars for the order book: each level's bar shows the CUMULATIVE qty from the best price out to
// that level, so you can read "how much BTC can I buy before the price reaches X" at a glance.
// 订单簿的深度条：每一档的条表示从最优价累计到这一档的总数量，一眼就能看出「价格涨到 X 之前能买到多少 BTC」。
import { toUnits } from "./format";
import type { Book, Decimal } from "./types";

/** One level ready to draw: the API's strings plus the bar width in percent (0–100). 一档：原始字符串 + 条宽百分比。 */
export interface DepthRow {
  price: Decimal;
  qty: Decimal;
  pct: number;
}

/** Running totals in sat, best price first (same order as the API). 按最优价开始的累计数量（聪）。 */
function cumulative(levels: [Decimal, Decimal][]): bigint[] {
  let sum = BigInt(0);
  // An unparsable qty counts as 0 instead of throwing: the bar is decoration, not money.
  // 解析不了的数量按 0 算，不抛错：深度条只是装饰，不是钱。
  return levels.map(([, qty]) => (sum += toUnits(qty, 8) ?? BigInt(0)));
}

/**
 * Add a bar width to every level. Both sides are scaled against the LARGER side's total, so a thin side
 * looks thin next to a deep one (comparing buy vs sell pressure is the point of the chart).
 * bookDepth({bids: [["100.00","1.0000"], ["99.00","1.0000"]], asks: [["101.00","4.0000"]]})
 * → bids pct 25 and 50, asks pct 100.
 * 给每一档加上条宽。两边都按「累计量更大的那一边」的总量来缩放，所以薄的一边在厚的一边旁边看起来就是薄的（这张图要比较的就是买卖力量）。
 */
export function bookDepth(book: Book): { bids: DepthRow[]; asks: DepthRow[] } {
  const bidCum = cumulative(book.bids);
  const askCum = cumulative(book.asks);
  const last = (xs: bigint[]) => (xs.length ? xs[xs.length - 1] : BigInt(0));
  const max = last(bidCum) > last(askCum) ? last(bidCum) : last(askCum);
  // cum × 10000 / max in BigInt, then ÷ 100 as a Number: a percentage with 2 decimals. Number() is fine
  // here because this is a screen width, never an amount.
  // 先用 BigInt 算 cum × 10000 / max，再转 Number 除以 100，得到两位小数的百分比。这里用 Number() 没问题，因为它只是屏幕宽度，不是金额。
  const pct = (cum: bigint) => (max === BigInt(0) ? 0 : Number((cum * BigInt(10_000)) / max) / 100);
  return {
    bids: book.bids.map(([price, qty], i) => ({ price, qty, pct: pct(bidCum[i]) })),
    asks: book.asks.map(([price, qty], i) => ({ price, qty, pct: pct(askCum[i]) })),
  };
}
