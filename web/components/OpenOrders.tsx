"use client";

import { fmtPrice, fmtQty } from "@/lib/format";
import { useCancelOrder, useOpenOrders } from "@/lib/queries";
import { errorText } from "./errorText";
import { Panel, panelStyles as styles } from "./Panel";
import { Skeleton } from "./Skeleton";
import { useToast } from "./Toast";

/**
 * MY OPEN ORDERS: GET /orders?status=open (polled every second), each row with a Cancel button.
 * The result of a cancel comes back as a toast; an error (e.g. ORDER_NOT_OPEN when it filled a moment
 * ago) shows its code and request id there.
 * 我的挂单：GET /orders?status=open（每秒轮询），每行一个撤单按钮。撤单结果以提示条显示；出错时（比如刚成交完的
 * ORDER_NOT_OPEN）提示条里有错误码和 request id。
 */
export function OpenOrders({ apiKey }: { apiKey: string | null }) {
  const q = useOpenOrders(apiKey);
  const cancel = useCancelOrder();
  const toast = useToast();
  const title = "My open orders 我的挂单";
  if (!apiKey) return <Panel title={title}><p className={styles.empty}>Register to see your open orders.</p></Panel>;
  if (q.isPending) return <Panel title={title}><Skeleton rows={3} /></Panel>;
  if (q.isError) return <Panel title={title}><p className={styles.error}>{errorText(q.error)}</p></Panel>;

  const onCancel = (id: string) =>
    cancel.mutate(id, {
      onSuccess: (o) => toast("success", `Order cancelled: ${o.side} ${fmtQty(o.qty)} @ ${fmtPrice(o.price)}`),
      onError: (err) => toast("error", `Cancel failed: ${errorText(err)}`),
    });

  return (
    <Panel title={title}>
      {q.data.length === 0 ? (
        <p className={styles.empty}>No open orders. Orders that don&apos;t fill at once wait here.</p>
      ) : (
        // Wide tables scroll sideways inside the panel on a phone instead of widening the page.
        // 手机上宽表格在面板内横向滚动，不把整个页面撑宽。
        <div className={styles.scroll}>
          <table className={styles.table}>
            <thead>
              <tr><th>Side</th><th>Qty</th><th>Price</th><th>Filled</th><th><span className={styles.srOnly}>Action</span></th></tr>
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
                      onClick={() => onCancel(o.id)}
                      aria-label={`Cancel ${o.side} ${fmtQty(o.qty)} at ${fmtPrice(o.price)}`}
                    >
                      Cancel
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Panel>
  );
}
