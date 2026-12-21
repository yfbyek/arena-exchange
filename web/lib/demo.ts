// `/trade?demo=1` (mock mode only): reset the mock exchange and run register → faucet → one buy → one
// sell through the normal `api` client, so a screenshot or a first look shows a populated page.
// `/trade?demo=1`（只在 mock 模式）：重置 mock 交易所，然后用正常的 `api` 客户端走一遍 注册 → 领水 → 一张买单 → 一张卖单，
// 方便截图或第一次打开时看到有数据的页面。
import { api, clearApiKey, IS_MOCK, saveApiKey } from "./api";

// One shared run: React StrictMode mounts effects twice in dev, and we must not reset the mock twice.
// 只跑一次：开发模式下 React StrictMode 会把 effect 执行两次，mock 不能被重置两次。
let running: Promise<string | null> | null = null;

/**
 * If this is mock mode and the URL has ?demo=1, seed the demo and resolve to the demo user's API key;
 * otherwise resolve to null and do nothing. Browser only.
 * 如果是 mock 模式且 URL 带 ?demo=1，就预置演示数据并返回演示用户的 API key；否则返回 null，什么都不做。只能在浏览器里调。
 */
export function runDemo(): Promise<string | null> {
  if (!IS_MOCK || new URLSearchParams(window.location.search).get("demo") !== "1") return Promise.resolve(null);
  running ??= (async () => {
    const { resetMock } = await import("./mock");
    resetMock();
    clearApiKey();
    const { api_key } = await api.register("demo@arena.local");
    saveApiKey(api_key); // api.* reads the key from localStorage api.* 从 localStorage 读 key
    await api.faucet();
    // Buy 0.0500 @ 50,010.00 meets the seeded 0.0300 ask at 50,010.00: 0.0300 fills, 0.0200 rests as the best bid.
    // 买 0.0500 @ 50,010.00 碰上初始的 0.0300 卖单：成交 0.0300，剩下 0.0200 成为最优买价挂着。
    await api.placeOrder({ side: "buy", price: "50010.00", qty: "0.0500" }, crypto.randomUUID());
    // Sell 0.0100 @ 50,100.00 is above every bid, so it rests in the asks. 卖单高于所有买价，挂在卖盘。
    await api.placeOrder({ side: "sell", price: "50100.00", qty: "0.0100" }, crypto.randomUUID());
    // Drop ?demo=1 so a reload keeps the state instead of resetting it. 去掉 ?demo=1，刷新时不再重置。
    window.history.replaceState(null, "", window.location.pathname);
    return api_key;
  })();
  return running;
}
