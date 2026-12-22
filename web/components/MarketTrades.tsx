"use client";

import { useMemo } from "react";
import { ApiError } from "@/lib/api";
import { fmtPrice, fmtQty, fmtTime } from "@/lib/format";
import { useMarketTrades } from "@/lib/marketTrades";
import { tickDirections } from "@/lib/ticks";
import { Panel, panelStyles as styles } from "./Panel";
import { Skeleton } from "./Skeleton";
import mt from "./MarketTrades.module.css";

/** Rows shown; the query keeps up to 50 so the last shown row still has a previous trade to compare with. 显示的行数。 */
const SHOWN = 20;

/**
 * MARKET TRADES: everyone's trades on BTC-USDT, newest on top (useMarketTrades, 1 s poll). The price is
 * green when it ticked up from the trade before, red when down; an unchanged price keeps the colour
 * (lib/ticks.ts). Any error shows the empty state with a short reason, because a missing feed should
 * not look like a broken page (e.g. 404 from an API version without this endpoint).
 * 最新成交：BTC-USDT 上所有人的成交，新的在上（useMarketTrades，每秒轮询）。价格比上一笔高显示绿色，低显示红色，
 * 不变就沿用颜色（lib/ticks.ts）。出错时显示空状态和一句原因，因为成交流缺失不应该看起来像页面坏了
 * （比如还没有这个接口的 API 版本返回 404）。
 */
export function MarketTrades() {
  const q = useMarketTrades();
  // Derived data, recomputed only when the trade list changes. 派生数据，只在成交列表变化时重算。
  const ticks = useMemo(() => tickDirections(q.data ?? []), [q.data]);
  const title = "Market trades 最新成交";
  if (q.isPending) return <Panel title={title}><Skeleton rows={6} /></Panel>;
  if (q.isError || q.data.length === 0) {
    const code = q.error instanceof ApiError ? q.error.code : q.error ? "NETWORK" : null;
    return (
      <Panel title={title}>
        <p className={styles.empty}>No trades yet.</p>
        {code && <p className={mt.reason}>Feed unavailable ({code}).</p>}
      </Panel>
    );
  }
  return (
    <Panel title={title}>
      <table className={styles.table}>
        <thead>
          <tr><th>Price (USDT)</th><th>Qty (BTC)</th><th>Time</th></tr>
        </thead>
        <tbody>
          {q.data.slice(0, SHOWN).map((t, i) => (
            <tr key={t.id}>
              <td className={ticks[i] === "up" ? styles.bid : ticks[i] === "down" ? styles.ask : undefined}>
                {fmtPrice(t.price)}
                {/* Shape as well as colour, for colour-blind users. 除了颜色还有形状，照顾色弱用户。 */}
                <span className={mt.arrow} aria-hidden="true">{ticks[i] === "up" ? "▲" : ticks[i] === "down" ? "▼" : ""}</span>
              </td>
              <td>{fmtQty(t.qty)}</td>
              <td className={styles.muted}>{fmtTime(t.time)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </Panel>
  );
}
