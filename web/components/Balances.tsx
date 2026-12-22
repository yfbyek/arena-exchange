"use client";

import { formatDecimal } from "@/lib/format";
import { useBalances } from "@/lib/queries";
import { errorText } from "./errorText";
import { Panel, panelStyles as styles } from "./Panel";
import { Skeleton } from "./Skeleton";

// Display precision from PRD §5: USDT 2 dp, BTC 4 dp (truncated; the API sends the full scale).
// 显示精度照 PRD §5：USDT 2 位、BTC 4 位（截断；接口给的是完整精度）。
const DISPLAY_DP = { USDT: 2, BTC: 4 } as const;

/**
 * Available and held per asset, straight from GET /balances (polled every second). Nothing is
 * calculated here, only formatted.
 * 每种资产的可用和冻结，直接来自 GET /balances（每秒轮询）。这里不计算，只格式化。
 */
export function Balances({ apiKey }: { apiKey: string | null }) {
  const q = useBalances(apiKey);
  const title = "Balances 余额";
  if (!apiKey) return <Panel title={title}><p className={styles.empty}>Register to get an API key, then press Faucet.</p></Panel>;
  if (q.isPending) return <Panel title={title}><Skeleton rows={2} /></Panel>;
  if (q.isError) return <Panel title={title}><p className={styles.error}>{errorText(q.error)}</p></Panel>;
  return (
    <Panel title={title}>
      <table className={styles.table}>
        <thead>
          <tr><th>Asset</th><th>Available</th><th>Held</th></tr>
        </thead>
        <tbody>
          {q.data.map((b) => (
            <tr key={b.asset}>
              <td><strong>{b.asset}</strong></td>
              <td>{formatDecimal(b.available, DISPLAY_DP[b.asset])}</td>
              <td className={styles.muted}>{formatDecimal(b.held, DISPLAY_DP[b.asset])}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </Panel>
  );
}
