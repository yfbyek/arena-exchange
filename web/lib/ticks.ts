// Up/down colouring for the public trade feed, the way exchanges do it: a trade is "up" if its price is
// above the trade before it, "down" if below, and an unchanged price keeps the previous colour.
// 公开成交流的涨跌颜色，和交易所的做法一样：价格比上一笔高是「涨」，低是「跌」，价格不变就沿用上一笔的颜色。
import { toUnits } from "./format";

/** Direction of one trade versus the previous one in time. 相对时间上前一笔成交的方向。 */
export type Tick = "up" | "down" | "flat";

/**
 * One Tick per trade. Input is NEWEST FIRST (like the API), so trade i is compared with trade i + 1.
 * The oldest trade has nothing to compare with: "flat". Invalid prices are "flat" too.
 * tickDirections([{price:"3"}, {price:"3"}, {price:"2"}, {price:"1"}]) → ["up", "up", "up", "flat"].
 * 每笔成交一个方向。输入是新的在前（和接口一样），所以第 i 笔和第 i + 1 笔比较。最老的一笔没有可比的，是 "flat"；
 * 价格不合法也是 "flat"。
 */
export function tickDirections(trades: { price: string }[]): Tick[] {
  const out: Tick[] = new Array(trades.length);
  // Walk from the oldest to the newest so a zero tick can copy the older trade's result.
  // 从最老的往最新的走，价格不变时才能抄上一笔（更老那笔）的结果。
  for (let i = trades.length - 1; i >= 0; i--) {
    const cur = toUnits(trades[i].price, 6);
    const prev = i + 1 < trades.length ? toUnits(trades[i + 1].price, 6) : null;
    if (cur === null || prev === null) out[i] = "flat";
    else if (cur > prev) out[i] = "up";
    else if (cur < prev) out[i] = "down";
    else out[i] = out[i + 1]; // zero tick: same colour as before 价格不变：沿用之前的颜色
  }
  return out;
}
