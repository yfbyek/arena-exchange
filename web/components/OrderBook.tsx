"use client";

import { fmtPrice, fmtQty } from "@/lib/format";
import { useBook } from "@/lib/queries";
import { errorText } from "./errorText";
import { Panel, panelStyles as styles } from "./Panel";
import book from "./OrderBook.module.css";

/**
 * Top 10 levels each side from GET /markets/BTC-USDT/book, polled every second. The API sends best
 * price first on both sides; on screen asks go on top (highest first) so both best prices meet at the
 * spread line, the standard exchange layout (PRD §5).
 * 来自 GET /markets/BTC-USDT/book 的买卖各 10 档，每秒轮询。接口两边都是最优价在前；屏幕上卖盘在上（高价在上），
 * 让两边的最优价在价差线处相遇，这是交易所的标准布局（PRD §5）。
 */
export function OrderBook() {
  const { data, isPending, isError, error } = useBook();
  const title = "Order book 订单簿";
  if (isPending) return <Panel title={title}><p className={styles.muted}>Loading…</p></Panel>;
  if (isError) return <Panel title={title}><p className={styles.error}>{errorText(error)}</p></Panel>;
  const asks = [...data.asks].reverse(); // copy, then reverse: never mutate cached data 先复制再反转，不改缓存里的数据
  return (
    <Panel title={title}>
      <table className={styles.table}>
        <thead>
          <tr><th>Price (USDT)</th><th>Qty (BTC)</th></tr>
        </thead>
        <tbody>
          {/* key = price: stable and unique per level, never the array index 用价格当 key，不用下标 */}
          {asks.map(([p, q]) => (
            <tr key={"a" + p}>
              <td className={styles.ask}>{fmtPrice(p)}</td>
              <td>{fmtQty(q)}</td>
            </tr>
          ))}
          <tr className={book.spread}>
            <td colSpan={2}>— spread 价差 —</td>
          </tr>
          {data.bids.map(([p, q]) => (
            <tr key={"b" + p}>
              <td className={styles.bid}>{fmtPrice(p)}</td>
              <td>{fmtQty(q)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {data.asks.length === 0 && data.bids.length === 0 && <p className={styles.muted}>Empty book.</p>}
    </Panel>
  );
}
