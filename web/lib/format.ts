// Display helpers. Pure string work: amounts never go through Number(), so nothing gets rounded by a
// float (TECH-SPEC §2.4, learn/05 §5).
// 显示用的工具函数。全是字符串操作：金额从不经过 Number()，不会被浮点数舍入（TECH-SPEC §2.4，learn/05 §5）。

/**
 * Add thousands separators and cut/pad to `dp` decimals, for display only (it truncates).
 * formatDecimal("9500.000000", 2) → "9,500.00"; formatDecimal("0.5", 4) → "0.5000".
 * 加千分位、小数截断或补零到 `dp` 位，只用于显示（是截断，不是四舍五入）。
 */
export function formatDecimal(s: string, dp: number): string {
  const [int, frac = ""] = s.split(".");
  const withCommas = int.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  return dp === 0 ? withCommas : `${withCommas}.${frac.padEnd(dp, "0").slice(0, dp)}`;
}

/** Price shown at tick precision (2 dp). 价格按档位显示 2 位小数。 */
export const fmtPrice = (s: string) => formatDecimal(s, 2);
/** Quantity shown at lot precision (4 dp). 数量按手数显示 4 位小数。 */
export const fmtQty = (s: string) => formatDecimal(s, 4);

/**
 * "12.5" at `scale` decimals → 12500000n; null if it isn't a plain decimal or has too many decimals.
 * Exported for lib/validate.ts and lib/depth.ts, which compare amounts without floats.
 * 把十进制字符串按 `scale` 位小数转成 BigInt；格式不对或小数位太多返回 null。导出给 lib/validate.ts 和 lib/depth.ts，
 * 它们比较金额时也不用浮点数。
 */
export function toUnits(s: string, scale: number): bigint | null {
  if (!/^\d+(\.\d+)?$/.test(s)) return null;
  const [int, frac = ""] = s.split(".");
  return frac.length > scale ? null : BigInt(int + frac.padEnd(scale, "0"));
}

/**
 * The form's "Total" preview in USDT, exact: ticks × lots like TECH-SPEC §2.2, using BigInt.
 * Display-only: this number is never sent; the server computes the real hold. "—" if inputs are invalid.
 * previewTotal("50000.00", "0.0100") → "500.000000".
 * 表单里「合计」的预览（USDT），用 BigInt 按 TECH-SPEC §2.2 的「档数 × 手数」精确计算。只做显示，从不发给服务器，
 * 真正的冻结额由服务器算。输入不合法时显示 "—"。
 */
export function previewTotal(price: string, qty: string): string {
  const p = toUnits(price, 6); // micro-USDT
  const q = toUnits(qty, 8); // sat
  if (p === null || q === null) return "—";
  const TEN_K = BigInt(10000); // BigInt() not 10000n: tsconfig target is ES2017 目标是 ES2017，不能写 10000n
  const micro = (p / TEN_K) * (q / TEN_K); // ticks × lots = micro-USDT, exact 精确
  const s = micro.toString().padStart(7, "0");
  return `${s.slice(0, -6)}.${s.slice(-6)}`;
}

/** "2026-12-21T12:01:03Z" → "12:01:03" in the viewer's local time, 24h. 显示本地时间（24 小时制）。 */
export const fmtTime = (iso: string) => new Date(iso).toLocaleTimeString("en-GB", { hour12: false });
