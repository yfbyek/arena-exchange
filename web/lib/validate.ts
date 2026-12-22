// Client-side checks for the order form, so obvious mistakes get an inline message BEFORE a request is
// sent. The server still validates everything (TECH-SPEC §7): these rules only mirror it, they never
// replace it. Pure string + BigInt work, no floats (TECH-SPEC §2).
// 下单表单的前端校验：明显的错误在发请求之前就在输入框下面提示。服务器照样全部校验（TECH-SPEC §7），这里只是照抄规则，
// 不能代替服务器。全是字符串和 BigInt 运算，不用浮点数（TECH-SPEC §2）。
import { formatDecimal, previewTotal, toUnits } from "./format";
import type { Balance, Side } from "./types";

/** The tick/lot/max rules for one field (TECH-SPEC §2.2, CLAUDE.md "Units"). 一个字段的档位、手数、上限规则。 */
interface AmountRule {
  scale: number; // smallest-unit decimals: USDT 6, BTC 8 最小单位的小数位
  step: bigint; // tick or lot in smallest units 档位或手数（最小单位）
  stepText: string; // "0.01" / "0.0001", for the message 用于提示文字
  max: bigint; // inclusive upper bound in smallest units 上限（含）
  maxText: string;
}

// BigInt("…") instead of 10000n literals: tsconfig targets ES2017. 用 BigInt(...)：tsconfig 目标是 ES2017。
const PRICE: AmountRule = {
  scale: 6,
  step: BigInt(10_000), // 0.01 USDT
  stepText: "0.01",
  max: BigInt("1000000000000"), // 1,000,000 USDT
  maxText: "1,000,000",
};
const QTY: AmountRule = {
  scale: 8,
  step: BigInt(10_000), // 0.0001 BTC
  stepText: "0.0001",
  max: BigInt("10000000000"), // 100 BTC
  maxText: "100",
};

/**
 * One amount against one rule, in the order a user fixes things: empty → format → zero → step → max.
 * Returns the message to show, or null when it is valid.
 * 按用户改错的顺序检查一个金额：空 → 格式 → 零 → 档位/手数 → 上限。返回要显示的提示，合法时返回 null。
 */
function checkAmount(raw: string, rule: AmountRule): string | null {
  const s = raw.trim();
  if (s === "") return "Required";
  // Same pattern as the server: no sign, no exponent, no commas, digits on both sides of the dot.
  // 和服务端同一个格式：没有正负号、没有指数、没有逗号，小数点两边都要有数字。
  if (!/^\d+(\.\d+)?$/.test(s)) return "Use digits and one dot, e.g. 50000.00";
  const units = toUnits(s, rule.scale);
  // null here = more decimals than the asset has, so it can't be on the tick/lot either.
  // 这里为 null 表示小数位比资产精度还多，肯定也不在档位/手数上。
  if (units === null) return `Must be a multiple of ${rule.stepText}`;
  if (units === BigInt(0)) return "Must be greater than 0";
  if (units % rule.step !== BigInt(0)) return `Must be a multiple of ${rule.stepText}`;
  if (units > rule.max) return `Must be at most ${rule.maxText}`;
  return null;
}

/** Inline messages per field; a missing key means that field is fine. 每个字段的提示；没有这个键表示该字段没问题。 */
export interface FieldErrors {
  price?: string;
  qty?: string;
}

/**
 * Validate the form's price and qty strings. validateOrder("50000.005", "0") →
 * { price: "Must be a multiple of 0.01", qty: "Must be greater than 0" }.
 * 校验表单里的价格和数量字符串。
 */
export function validateOrder(price: string, qty: string): FieldErrors {
  const errors: FieldErrors = {};
  const p = checkAmount(price, PRICE);
  const q = checkAmount(qty, QTY);
  if (p) errors.price = p;
  if (q) errors.qty = q;
  return errors;
}

/**
 * A warning when this order would hold more than the available balance: USDT price × qty for a buy, the
 * BTC qty for a sell (TECH-SPEC §3.3b). Only a warning, not a block: balances on screen can be up to one
 * poll (1 s) old, so the server's INSUFFICIENT_FUNDS stays the real answer. null = no warning (also when
 * the inputs are invalid or balances aren't loaded yet).
 * 当这张单要冻结的金额超过可用余额时给出警告：买单冻结 USDT 价格 × 数量，卖单冻结 BTC 数量（TECH-SPEC §3.3b）。只是警告，
 * 不拦截：屏幕上的余额可能是一次轮询（1 秒）之前的，真正的结论还是服务器的 INSUFFICIENT_FUNDS。返回 null 表示没有警告
 * （输入不合法或余额还没加载时也是 null）。
 */
export function fundsWarning(side: Side, price: string, qty: string, balances: Balance[] | undefined): string | null {
  if (!balances) return null;
  const errors = validateOrder(price, qty);
  if (errors.price || errors.qty) return null;
  const asset = side === "buy" ? "USDT" : "BTC";
  const available = balances.find((b) => b.asset === asset)?.available;
  if (available === undefined) return null;
  // Exact amounts: the buy hold is previewTotal's ticks × lots; the sell hold is the qty itself.
  // 精确金额：买单冻结额就是 previewTotal 的「档数 × 手数」，卖单冻结额就是数量本身。
  const need = side === "buy" ? previewTotal(price.trim(), qty.trim()) : qty.trim();
  const scale = side === "buy" ? 6 : 8;
  const needUnits = toUnits(need, scale);
  const haveUnits = toUnits(available, scale);
  if (needUnits === null || haveUnits === null || needUnits <= haveUnits) return null;
  const dp = side === "buy" ? 2 : 4;
  return `Not enough ${asset}: this order holds ${formatDecimal(need, dp)}, available ${formatDecimal(available, dp)}.`;
}
