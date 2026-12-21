"use client";

import { fmtPrice, fmtQty, fmtTime, formatDecimal } from "@/lib/format";
import { useMyTrades } from "@/lib/queries";
import { errorText } from "./errorText";
import { Panel, panelStyles as styles } from "./Panel";

/**
 * MY TRADES: GET /trades/mine (newest first, polled every second). Fee is USDT and only non-zero on
 * the sell side, because the seller pays it (TECH-SPEC §2.3).
 * 我的成交：GET /trades/mine（新的在前，每秒轮询）。手续费单位是 USDT，只有卖出时不为零，因为由卖方支付（TECH-SPEC §2.3）。
 */
export function MyTrades({ apiKey }: { apiKey: string | null }) {
  const q = useMyTrades(apiKey);
  const title = "My trades 我的成交";
  if (!apiKey) return <Panel title={title}><p className={styles.muted}>—</p></Panel>;
  if (q.isPending) return <Panel title={title}><p className={styles.muted}>Loading…</p></Panel>;
  if (q.isError) return <Panel title={title}><p className={styles.error}>{errorText(q.error)}</p></Panel>;
  return (
    <Panel title={title}>
      {q.data.length === 0 ? (
        <p className={styles.muted}>No trades yet.</p>
      ) : (
        <table className={styles.table}>
          <thead>
            <tr><th>Side</th><th>Qty</th><th>Price</th><th>Fee (USDT)</th><th>Time</th></tr>
          </thead>
          <tbody>
            {q.data.map((t) => (
              <tr key={t.id}>
                <td className={t.side === "buy" ? styles.bid : styles.ask}>{t.side === "buy" ? "Buy" : "Sell"}</td>
                <td>{fmtQty(t.qty)}</td>
                <td>{fmtPrice(t.price)}</td>
                <td className={styles.muted}>{formatDecimal(t.fee, 6)}</td>
                <td className={styles.muted}>{fmtTime(t.created_at)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Panel>
  );
}
