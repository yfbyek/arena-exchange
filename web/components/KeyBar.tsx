"use client";

import { useState, type FormEvent } from "react";
import { IS_MOCK } from "@/lib/api";
import { useFaucet, useRegister } from "@/lib/queries";
import { errorText } from "./errorText";
import { panelStyles } from "./Panel";
import { useToast } from "./Toast";
import styles from "./KeyBar.module.css";

/** "ak_7K3Q9…" → "ak_••••Q9xz": enough to tell keys apart, not enough to copy. 遮住大部分 key。 */
const mask = (k: string) => `${k.slice(0, 3)}••••${k.slice(-4)}`;

/**
 * Header row: brand, market, the API key (masked), Register (email → new key) and Faucet.
 * The full key is shown once right after registering, like the real API (PRD F1). Results of Register
 * and Faucet come back as toasts.
 * 顶栏：名称、交易对、API key（遮住）、注册（邮箱 → 新 key）和领水。注册后完整 key 只显示这一次，和真接口一样（PRD F1）。
 * 注册和领水的结果以提示条显示。
 */
export function KeyBar({
  apiKey,
  onNewKey,
  onForget,
}: {
  apiKey: string | null;
  onNewKey: (key: string) => void;
  onForget: () => void;
}) {
  const [email, setEmail] = useState("");
  const [shownOnce, setShownOnce] = useState<string | null>(null); // the key to show once 只显示一次的 key
  const register = useRegister();
  const faucet = useFaucet();
  const toast = useToast();

  function onRegister(e: FormEvent) {
    e.preventDefault();
    register.mutate(email.trim(), {
      onSuccess: (r) => {
        onNewKey(r.api_key);
        setShownOnce(r.api_key);
        setEmail("");
        faucet.reset(); // a new user: forget the previous user's faucet result 新用户，清掉上个用户的领水结果
        toast("success", "Registered: your API key is saved in this browser.");
      },
      onError: (err) => toast("error", `Register failed: ${errorText(err)}`),
    });
  }

  function onFaucet() {
    faucet.mutate(undefined, {
      onSuccess: () => toast("success", "Faucet: +10,000 USDT and +1 BTC."),
      onError: (err) => toast("error", `Faucet failed: ${errorText(err)}`),
    });
  }

  return (
    <header className={styles.bar}>
      <span className={styles.brand}>Arena Exchange</span>
      <span className={styles.market}>BTC-USDT</span>
      {IS_MOCK && <span className={styles.badge} title="NEXT_PUBLIC_MOCK=1: lib/mock.ts answers instead of the Go API">mock API</span>}
      <span className={styles.spacer} />

      {/* One group, so "API key:" never wraps away from the key on a phone. 放在一组里，手机上「API key:」不会和 key 分到两行。 */}
      <span className={styles.group}>
        <span className={panelStyles.muted}>API key:</span>
        <span className={styles.key}>{apiKey ? mask(apiKey) : "none"}</span>
        {apiKey && (
          <button type="button" className={panelStyles.button} onClick={() => { setShownOnce(null); onForget(); }}>
            Forget
          </button>
        )}
      </span>

      <form onSubmit={onRegister} className={styles.form}>
        <input
          className={styles.input}
          type="email"
          required
          placeholder="email to register"
          value={email}
          onChange={(e) => setEmail(e.target.value)}
          aria-label="Email"
        />
        <button className={panelStyles.button} disabled={register.isPending}>
          {register.isPending ? "Registering…" : "Register"}
        </button>
      </form>
      <button
        type="button"
        className={panelStyles.button}
        disabled={!apiKey || faucet.isPending}
        onClick={onFaucet}
        title="10,000 USDT + 1 BTC, once per UTC day"
      >
        {faucet.isPending ? "Claiming…" : "Faucet"}
      </button>

      {shownOnce && (
        <p className={`${styles.line} ${styles.notice}`}>
          Your API key (shown once, saved in this browser): <code>{shownOnce}</code>{" "}
          <button type="button" className={panelStyles.button} onClick={() => setShownOnce(null)}>
            Hide
          </button>
        </p>
      )}
    </header>
  );
}
