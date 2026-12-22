"use client";

import { useEffect, useState } from "react";
import { Balances } from "@/components/Balances";
import { Banner } from "@/components/Banner";
import { KeyBar } from "@/components/KeyBar";
import { MarketTrades } from "@/components/MarketTrades";
import { MyTrades } from "@/components/MyTrades";
import { OpenOrders } from "@/components/OpenOrders";
import { OrderBook } from "@/components/OrderBook";
import { OrderForm } from "@/components/OrderForm";
import { ToastProvider } from "@/components/Toast";
import { clearApiKey, getApiKey, saveApiKey } from "@/lib/api";
import { runDemo } from "@/lib/demo";
import type { Side } from "@/lib/types";
import styles from "./trade.module.css";

/**
 * /trade, the only page (PRD §5). A client component: it keeps the API key in state, and every panel
 * polls the API through TanStack Query. The page itself computes nothing; it only lays panels out.
 * /trade，唯一的页面（PRD §5）。客户端组件：把 API key 放在 state 里，每个面板通过 TanStack Query 轮询接口。
 * 页面本身不计算任何东西，只负责摆放面板。
 *
 * It also owns the order form's side and price ("lifting state up"): OrderBook and OrderForm are
 * siblings, and the closest common parent is the only place both can read and change the same value.
 * 它还掌管下单表单的方向和价格（「状态提升」）：OrderBook 和 OrderForm 是兄弟组件，只有它们最近的共同父组件才能让两边
 * 读写同一个值。
 */
export default function TradePage() {
  // null on the server and on the first browser render; localStorage is read after mount, below.
  // 服务器上和浏览器第一次渲染时都是 null；挂载后再从 localStorage 读（见下面）。
  const [apiKey, setApiKey] = useState<string | null>(null);
  // Lifted from OrderForm so a click in OrderBook can set them. 从 OrderForm 提升上来，订单簿的点击才能改它们。
  const [side, setSide] = useState<Side>("buy");
  const [price, setPrice] = useState("50000.00");

  useEffect(() => {
    let alive = true; // ignore the answer if the component unmounted meanwhile 组件已卸载就忽略结果
    // runDemo() resolves to null unless this is mock mode with ?demo=1; then we use the saved key.
    // 除非是 mock 模式且带 ?demo=1，runDemo() 都返回 null，这时用已保存的 key。
    runDemo()
      .catch((e: unknown) => {
        console.error("demo seed failed", e);
        return null;
      })
      .then((demoKey) => {
        if (alive) setApiKey(demoKey ?? getApiKey());
      });
    return () => {
      alive = false;
    };
  }, []);

  const onNewKey = (k: string) => {
    saveApiKey(k);
    setApiKey(k);
  };
  const onForget = () => {
    clearApiKey();
    setApiKey(null);
  };
  // Click-to-fill: the book passes the level's raw price ("50010.00", no commas) and the side to use.
  // 点价填单：订单簿传来这一档的原始价格（"50010.00"，没有逗号）和要用的方向。
  const onPick = (p: string, s: Side) => {
    setPrice(p);
    setSide(s);
  };

  // Each panel sits in a wrapper div that names its grid area, so the layout (trade.module.css) can move
  // panels around per screen width while the components know nothing about layout.
  // 每个面板放在一个标明网格区域的 div 里，布局（trade.module.css）可以按屏幕宽度挪动面板，组件本身不用关心布局。
  return (
    <ToastProvider>
      <main>
        <Banner />
        <KeyBar apiKey={apiKey} onNewKey={onNewKey} onForget={onForget} />
        <div className={styles.grid}>
          <div className={styles.book}>
            <OrderBook onPick={onPick} />
          </div>
          <div className={styles.form}>
            <OrderForm apiKey={apiKey} side={side} price={price} onSideChange={setSide} onPriceChange={setPrice} />
          </div>
          <div className={styles.balances}>
            <Balances apiKey={apiKey} />
          </div>
          <div className={styles.trades}>
            <MarketTrades />
          </div>
        </div>
        <div className={styles.bottom}>
          <OpenOrders apiKey={apiKey} />
          <MyTrades apiKey={apiKey} />
        </div>
      </main>
    </ToastProvider>
  );
}
