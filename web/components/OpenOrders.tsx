"use client";

import { fmtPrice, fmtQty } from "@/lib/format";
import { useCancelOrder, useOpenOrders } from "@/lib/queries";
import { errorText } from "./errorText";
import { Panel, panelStyles as styles } from "./Panel";

/**
 * MY OPEN ORDERS: GET /orders?status=open (polled every second), each row with a Cancel button.
 * A cancel error (e.g. ORDER_NOT_OPEN when it filled a moment ago) is shown inline under the table.
 * 我的挂单：GET /orders?status=open（每秒轮询），每行一个撤单按钮。撤单出错（比如刚成交完的 ORDER_NOT_OPEN）显示在表格下方。
 */
export function OpenOrders({ apiKey }: { apiKey: string | null }) {
  const q = useOpenOrders(apiKey);
  const cancel = useCancelOrder();
  const title = "My open orders 我的挂单";
  if (!apiKey) return <Panel title={title}><p className={styles.muted}>—</p></Panel>;
  if (q.isPending) return <Panel title={title}><p className={styles.muted}>Loading…</p></Panel>;
  if (q.isError) return <Panel title={title}><p className={styles.error}>{errorText(q.error)}</p></Panel>;
  return (
    <Panel title={title}>
      {q.data.length === 0 ? (
        <p className={styles.muted}>No open orders.</p>
      ) : (
        <table className={styles.table}>
          <thead>
            <tr><th>Side</th><th>Qty</th><th>Price</th><th>Filled</th><th /></tr>
          </thead>
          <tbody>
            {q.data.map((o) => (
              <tr key={o.id}>
                <td className={o.side === "buy" ? styles.bid : styles.ask}>{o.side === "buy" ? "Buy" : "Sell"}</td>
                <td>{fmtQty(o.qty)}</td>
                <td>{fmtPrice(o.price)}</td>
                <td className={styles.muted}>{fmtQty(o.filled_qty)}</td>
                <td>
                  {/* v5 exposes the running mutation's variables, so only this row's button waits.
                      v5 能拿到正在执行的 mutation 的参数，所以只有这一行的按钮在等待。 */}
                  <button
                    type="button"
                    className={styles.button}
                    disabled={cancel.isPending && cancel.variables === o.id}
                    onClick={() => cancel.mutate(o.id)}
                  >
                    Cancel
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {cancel.isError && <p className={styles.error}>{errorText(cancel.error)}</p>}
    </Panel>
  );
}
