"use client";

import { useEffect, useState } from "react";
import { Balances } from "@/components/Balances";
import { Banner } from "@/components/Banner";
import { KeyBar } from "@/components/KeyBar";
import { MyTrades } from "@/components/MyTrades";
import { OpenOrders } from "@/components/OpenOrders";
import { OrderBook } from "@/components/OrderBook";
import { OrderForm } from "@/components/OrderForm";
import { clearApiKey, getApiKey, saveApiKey } from "@/lib/api";
import { runDemo } from "@/lib/demo";
import styles from "./trade.module.css";

/**
 * /trade, the only page (PRD §5). A client component: it keeps the API key in state, and every panel
 * polls the API through TanStack Query. The page itself computes nothing; it only lays panels out.
 * /trade，唯一的页面（PRD §5）。客户端组件：把 API key 放在 state 里，每个面板通过 TanStack Query 轮询接口。
 * 页面本身不计算任何东西，只负责摆放面板。
 */
export default function TradePage() {
  // null on the server and on the first browser render; localStorage is read after mount, below.
  // 服务器上和浏览器第一次渲染时都是 null；挂载后再从 localStorage 读（见下面）。
  const [apiKey, setApiKey] = useState<string | null>(null);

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

  return (
    <main>
      <Banner />
      <KeyBar apiKey={apiKey} onNewKey={onNewKey} onForget={onForget} />
      <div className={styles.grid}>
        <OrderBook />
        <OrderForm disabled={!apiKey} />
        <Balances apiKey={apiKey} />
      </div>
      <div className={styles.bottom}>
        <OpenOrders apiKey={apiKey} />
        <MyTrades apiKey={apiKey} />
      </div>
    </main>
  );
}
