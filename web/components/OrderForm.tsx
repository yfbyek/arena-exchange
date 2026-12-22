"use client";

import { useId, useRef, useState, type FormEvent } from "react";
import { ApiError } from "@/lib/api";
import { fmtPrice, fmtQty, formatDecimal, previewTotal } from "@/lib/format";
import { useBalances, usePlaceOrder } from "@/lib/queries";
import type { PlaceOrderInput, Side } from "@/lib/types";
import { fundsWarning, validateOrder } from "@/lib/validate";
import { errorText } from "./errorText";
import { Panel, panelStyles } from "./Panel";
import { useToast } from "./Toast";
import styles from "./OrderForm.module.css";

/**
 * Should a later manual re-submit of the same order reuse this attempt's Idempotency-Key?
 * Yes when we can't know whether the server committed it (network error, timeout, 5xx), because then
 * the same key makes the retry safe. No when the server clearly said no (4xx) or BUSY (the order was
 * already marked rejected under that key, openapi POST /orders 503).
 * 之后手动再提交同一张单时，要不要沿用这次的幂等键？如果我们不知道服务器有没有提交（网络错误、超时、5xx），要沿用，
 * 这样重试才安全。如果服务器明确拒绝（4xx）或 BUSY（这个键下的订单已被标成 rejected），就不沿用。
 */
const outcomeUnknown = (e: unknown) => !(e instanceof ApiError) || (e.status >= 500 && e.code !== "BUSY");

/** What the trade page passes in. Side and price live in the page, so the order book can set them too. 页面传进来的参数。 */
export interface OrderFormProps {
  apiKey: string | null;
  side: Side;
  price: string;
  onSideChange: (side: Side) => void;
  onPriceChange: (price: string) => void;
}

/**
 * The PLACE ORDER panel: side, price, qty (all strings), a display-only Total, and the submit button.
 * Side and price are CONTROLLED BY THE PAGE (lifted state) because OrderBook's click-to-fill changes
 * them; qty is local because nothing else needs it. Inputs are checked as you type (lib/validate.ts);
 * the API's answer comes back as a toast.
 * 下单面板：方向、价格、数量（都是字符串）、只做显示的合计、提交按钮。方向和价格由页面掌管（状态提升），因为订单簿的
 * 「点价填单」也要改它们；数量只有这里用，所以留在本地。输入时就校验（lib/validate.ts），接口的结果以提示条显示。
 */
export function OrderForm({ apiKey, side, price, onSideChange, onPriceChange }: OrderFormProps) {
  // Controlled inputs hold strings, never numbers: "0.0100" must reach the API exactly as typed.
  // 受控输入框存字符串，不存数字："0.0100" 要原样发给接口。
  const [qty, setQty] = useState("0.0100");
  const place = usePlaceOrder();
  const toast = useToast();
  // Same query key as the Balances panel, so TanStack Query shares one cache entry and one poll.
  // 和余额面板同一个查询键，TanStack Query 共用一份缓存、一个轮询。
  const balances = useBalances(apiKey);
  // The key of a submission whose outcome is unknown, with the body it was for. A ref, not state:
  // changing it must not re-render. 结果未知的那次提交的键和请求体。用 ref 不用 state：改它不需要重新渲染。
  const pending = useRef<{ body: string; key: string } | null>(null);
  const ids = { price: useId(), qty: useId(), funds: useId() }; // for aria-describedby 给 aria-describedby 用

  // Derived on every render from the current strings: cheap, so no useMemo and no extra state to sync.
  // 每次渲染从当前字符串算出来：很便宜，所以不用 useMemo，也不用再存一份要同步的 state。
  const errors = validateOrder(price, qty);
  const invalid = Boolean(errors.price || errors.qty);
  const warning = fundsWarning(side, price, qty, balances.data);

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    if (invalid || !apiKey) return; // the button is disabled too; this also covers Enter 按钮也禁用了；这里兜住回车提交
    const input: PlaceOrderInput = { side, price: price.trim(), qty: qty.trim() };
    const body = JSON.stringify(input);
    // ONE key per submission, made here in the handler (never inside mutationFn, which runs again on each
    // automatic retry). If the last identical submission's outcome is unknown, reuse its key so this
    // retry can't create a second order. 每次提交一个键，在处理函数里生成（不能在 mutationFn 里，它每次自动重试都会再跑）。
    // 如果上一次相同的提交结果未知，就沿用它的键，这次重试就不会下出第二张单。
    const idempotencyKey = pending.current?.body === body ? pending.current.key : crypto.randomUUID();
    pending.current = { body, key: idempotencyKey };
    place.mutate(
      { input, idempotencyKey },
      {
        onSuccess: (o) => {
          pending.current = null;
          toast("success", `Order placed: ${o.side} ${fmtQty(o.qty)} @ ${fmtPrice(o.price)}`);
        },
        onError: (err) => {
          if (!outcomeUnknown(err)) pending.current = null;
          toast("error", `Order failed: ${errorText(err)}`);
        },
      },
    );
  }

  const disabled = !apiKey;
  return (
    <Panel title="Place order 下单">
      <form className={styles.form} onSubmit={onSubmit} noValidate>
        <div className={styles.sides} role="radiogroup" aria-label="Side">
          {(["buy", "sell"] as const).map((s) => (
            <label key={s} className={`${styles.side} ${side === s ? (s === "buy" ? styles.buyOn : styles.sellOn) : ""}`}>
              <input type="radio" name="side" checked={side === s} onChange={() => onSideChange(s)} />
              {s === "buy" ? "Buy 买" : "Sell 卖"}
            </label>
          ))}
        </div>
        {/* type="text" + inputMode="decimal", not type="number": number inputs turn "0.0100" into a float.
            aria-invalid + aria-describedby make screen readers say "invalid" and read the message.
            用 text + decimal 键盘，不用 type="number"：数字输入框会把 "0.0100" 变成浮点数。
            aria-invalid 和 aria-describedby 让读屏软件读出「无效」和提示内容。 */}
        <label className={styles.field}>
          <span className={panelStyles.muted}>Price</span>
          <input
            className={styles.input}
            type="text"
            inputMode="decimal"
            value={price}
            onChange={(e) => onPriceChange(e.target.value)}
            aria-invalid={Boolean(errors.price)}
            aria-describedby={errors.price ? ids.price : undefined}
          />
        </label>
        {errors.price && <p id={ids.price} className={styles.fieldError}>{errors.price}</p>}
        <label className={styles.field}>
          <span className={panelStyles.muted}>Qty</span>
          <input
            className={styles.input}
            type="text"
            inputMode="decimal"
            value={qty}
            onChange={(e) => setQty(e.target.value)}
            aria-invalid={Boolean(errors.qty)}
            aria-describedby={errors.qty ? ids.qty : undefined}
          />
        </label>
        {errors.qty && <p id={ids.qty} className={styles.fieldError}>{errors.qty}</p>}
        <div className={panelStyles.row}>
          <span className={panelStyles.muted}>Total (preview)</span>
          {/* Display-only (TECH-SPEC §10): the server computes the real hold. 只做显示，真正的冻结额由服务器算。 */}
          <span className={panelStyles.num}>{formatTotal(previewTotal(price.trim(), qty.trim()))} USDT</span>
        </div>
        {/* A warning, not a block: the server's INSUFFICIENT_FUNDS is the real check (lib/validate.ts).
            只是警告，不拦截：真正的检查是服务器的 INSUFFICIENT_FUNDS（见 lib/validate.ts）。 */}
        {warning && <p id={ids.funds} className={styles.warn}>{warning}</p>}
        <button
          className={`${styles.submit} ${side === "buy" ? styles.submitBuy : styles.submitSell}`}
          disabled={disabled || invalid || place.isPending}
          aria-describedby={warning ? ids.funds : undefined}
        >
          {place.isPending ? "Placing…" : disabled ? "Register first" : `${side === "buy" ? "Buy" : "Sell"} BTC`}
        </button>
      </form>
    </Panel>
  );
}

/** "500.000000" → "500.00" for the preview; "—" stays as is. 预览只显示 2 位小数。 */
const formatTotal = (t: string) => (t === "—" ? t : formatDecimal(t, 2));
