"use client";

import { useRef, useState, type FormEvent } from "react";
import { ApiError } from "@/lib/api";
import { fmtPrice, fmtQty, formatDecimal, previewTotal } from "@/lib/format";
import { usePlaceOrder } from "@/lib/queries";
import type { PlaceOrderInput, Side } from "@/lib/types";
import { errorText } from "./errorText";
import { Panel, panelStyles } from "./Panel";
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

/**
 * The PLACE ORDER panel: side, price, qty (all strings), a display-only Total, and the submit button.
 * Errors from the API are shown inline as "CODE: message".
 * 下单面板：方向、价格、数量（都是字符串）、只做显示的合计、提交按钮。接口返回的错误以「错误码: 信息」显示在表单下方。
 */
export function OrderForm({ disabled }: { disabled: boolean }) {
  const [side, setSide] = useState<Side>("buy");
  // Controlled inputs hold strings, never numbers: "0.0100" must reach the API exactly as typed.
  // 受控输入框存字符串，不存数字："0.0100" 要原样发给接口。
  const [price, setPrice] = useState("50000.00");
  const [qty, setQty] = useState("0.0100");
  const place = usePlaceOrder();
  // The key of a submission whose outcome is unknown, with the body it was for. A ref, not state:
  // changing it must not re-render. 结果未知的那次提交的键和请求体。用 ref 不用 state：改它不需要重新渲染。
  const pending = useRef<{ body: string; key: string } | null>(null);

  function onSubmit(e: FormEvent) {
    e.preventDefault();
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
        onSuccess: () => {
          pending.current = null;
        },
        onError: (err) => {
          if (!outcomeUnknown(err)) pending.current = null;
        },
      },
    );
  }

  const busy = disabled || place.isPending;
  return (
    <Panel title="Place order 下单">
      <form className={styles.form} onSubmit={onSubmit}>
        <div className={styles.sides} role="radiogroup" aria-label="Side">
          {(["buy", "sell"] as const).map((s) => (
            <label key={s} className={`${styles.side} ${side === s ? (s === "buy" ? styles.buyOn : styles.sellOn) : ""}`}>
              <input type="radio" name="side" checked={side === s} onChange={() => setSide(s)} />
              {s === "buy" ? "Buy 买" : "Sell 卖"}
            </label>
          ))}
        </div>
        {/* type="text" + inputMode="decimal", not type="number": number inputs turn "0.0100" into a float.
            用 text + decimal 键盘，不用 type="number"：数字输入框会把 "0.0100" 变成浮点数。 */}
        <label className={styles.field}>
          <span className={panelStyles.muted}>Price</span>
          <input className={styles.input} type="text" inputMode="decimal" value={price} onChange={(e) => setPrice(e.target.value)} />
        </label>
        <label className={styles.field}>
          <span className={panelStyles.muted}>Qty</span>
          <input className={styles.input} type="text" inputMode="decimal" value={qty} onChange={(e) => setQty(e.target.value)} />
        </label>
        <div className={panelStyles.row}>
          <span className={panelStyles.muted}>Total (preview)</span>
          {/* Display-only (TECH-SPEC §10): the server computes the real hold. 只做显示，真正的冻结额由服务器算。 */}
          <span className={panelStyles.num}>{formatTotal(previewTotal(price.trim(), qty.trim()))} USDT</span>
        </div>
        <button className={`${styles.submit} ${side === "buy" ? styles.submitBuy : styles.submitSell}`} disabled={busy}>
          {place.isPending ? "Placing…" : disabled ? "Register first" : `${side === "buy" ? "Buy" : "Sell"} BTC`}
        </button>
        {place.isError && <p className={panelStyles.error}>{errorText(place.error)}</p>}
        {place.isSuccess && (
          <p className={panelStyles.muted}>
            Order {place.data.id}: {place.data.side} {fmtQty(place.data.qty)} @ {fmtPrice(place.data.price)} — {place.data.status}
          </p>
        )}
      </form>
    </Panel>
  );
}

/** "500.000000" → "500.00" for the preview; "—" stays as is. 预览只显示 2 位小数。 */
const formatTotal = (t: string) => (t === "—" ? t : formatDecimal(t, 2));
