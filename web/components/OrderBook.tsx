"use client";

import { useMemo, type CSSProperties } from "react";
import { bookDepth, type DepthRow } from "@/lib/depth";
import { fmtPrice, fmtQty } from "@/lib/format";
import { useBook } from "@/lib/queries";
import type { Side } from "@/lib/types";
import { errorText } from "./errorText";
import { Panel, panelStyles as styles } from "./Panel";
import { Skeleton } from "./Skeleton";
import book from "./OrderBook.module.css";

/**
 * Top 10 levels each side from GET /markets/BTC-USDT/book, polled every second. The API sends best
 * price first on both sides; on screen asks go on top (highest first) so both best prices meet at the
 * spread line, the standard exchange layout (PRD §5). Each row has a depth bar (cumulative qty, see
 * lib/depth.ts), and its price is a button: clicking it calls onPick(price, side) with the side that
 * would TRADE against that level, an ask → "buy", a bid → "sell".
 * 来自 GET /markets/BTC-USDT/book 的买卖各 10 档，每秒轮询。接口两边都是最优价在前；屏幕上卖盘在上（高价在上），
 * 让两边的最优价在价差线处相遇，这是交易所的标准布局（PRD §5）。每行有一条深度条（累计数量，见 lib/depth.ts），
 * 价格是一个按钮：点击时调用 onPick(价格, 方向)，方向取能和这一档成交的那一边：点卖单 → "buy"，点买单 → "sell"。
 */
export function OrderBook({ onPick }: { onPick: (price: string, side: Side) => void }) {
  const { data, isPending, isError, error } = useBook();
  // Derived data: recomputed only when `data` changes. TanStack Query keeps the same object when a poll
  // returns identical JSON (structural sharing), so most seconds this is a cache hit.
  // 派生数据：只有 `data` 变了才重新计算。轮询返回的 JSON 没变时 TanStack Query 会保留同一个对象（结构共享），
  // 所以大多数时候直接命中缓存。
  const depth = useMemo(() => (data ? bookDepth(data) : null), [data]);
  const title = "Order book 订单簿";
  if (isPending) return <Panel title={title}><Skeleton rows={8} /></Panel>;
  if (isError || !depth) return <Panel title={title}><p className={styles.error}>{errorText(error)}</p></Panel>;
  if (depth.asks.length === 0 && depth.bids.length === 0) {
    return <Panel title={title}><p className={styles.empty}>No orders in the book yet. Place the first one.</p></Panel>;
  }
  const asks = [...depth.asks].reverse(); // copy, then reverse: never mutate cached data 先复制再反转，不改缓存里的数据

  // One level. Clicking an ask means "I want to buy at that price", so it picks "buy"; a bid picks "sell".
  // 一档。点卖单表示「我要按这个价买」，所以选 "buy"；点买单选 "sell"。
  const row = (r: DepthRow, kind: "ask" | "bid") => {
    const pick: Side = kind === "ask" ? "buy" : "sell";
    // The bar width goes in a CSS variable; the CSS draws it (OrderBook.module.css). 条宽放进 CSS 变量，由 CSS 画出来。
    const style = { "--depth": `${r.pct}%` } as CSSProperties;
    return (
      // key = price: stable and unique per level, never the array index 用价格当 key，不用下标
      <tr key={kind + r.price} className={`${book.level} ${kind === "ask" ? book.askLevel : book.bidLevel}`} style={style}>
        <td>
          {/* A real <button>: focusable with Tab, pressed with Enter/Space, announced as a button.
              真正的 <button>：Tab 能聚焦，回车或空格能按，读屏软件读作按钮。 */}
          <button
            type="button"
            className={`${book.price} ${kind === "ask" ? styles.ask : styles.bid}`}
            onClick={() => onPick(r.price, pick)}
            aria-label={`${fmtPrice(r.price)}: ${pick} at this price`}
            title={`Fill the form: ${pick === "buy" ? "Buy" : "Sell"} at ${fmtPrice(r.price)}`}
          >
            {fmtPrice(r.price)}
          </button>
        </td>
        <td>{fmtQty(r.qty)}</td>
      </tr>
    );
  };

  return (
    <Panel title={title}>
      <table className={styles.table}>
        <thead>
          <tr><th>Price (USDT)</th><th>Qty (BTC)</th></tr>
        </thead>
        <tbody>
          {asks.map((r) => row(r, "ask"))}
          <tr className={book.spread}>
            <td colSpan={2}>— spread 价差 —</td>
          </tr>
          {depth.bids.map((r) => row(r, "bid"))}
        </tbody>
      </table>
      <p className={book.hint}>Click a price to fill the order form. 点击价格填入下单表单。</p>
    </Panel>
  );
}
