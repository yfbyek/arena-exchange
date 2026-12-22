// Not a test: regenerates docs/screenshots/trade-live.png (1440×900) and trade-mobile.png (390×844,
// full page) from the REAL stack. Skipped unless SCREENSHOTS=1, and it needs a freshly reset database
// so the book holds only the orders made here:
//   SCREENSHOTS=1 pnpm test:e2e screenshots
// 不是测试：用真实系统重新生成 docs/screenshots 下的两张截图。除非 SCREENSHOTS=1 否则跳过；需要刚重置过的数据库，
// 这样订单簿里只有这里下的单。
import path from "node:path";
import { expect, test, type APIRequestContext } from "@playwright/test";
import { balanceCells, panel, uniqueEmail } from "./helpers";

test.skip(!process.env.SCREENSHOTS, "set SCREENSHOTS=1 to regenerate the README screenshots");

const SHOTS = path.resolve(__dirname, "../../docs/screenshots");

/** Register a user over HTTP (through the same /api rewrite as the page) and claim the faucet. 通过 HTTP 注册并领水。 */
async function newUser(request: APIRequestContext, who: string): Promise<string> {
  const reg = await request.post("/api/auth/register", { data: { email: uniqueEmail(who) } });
  expect(reg.status()).toBe(201);
  const { api_key } = (await reg.json()) as { api_key: string };
  expect((await request.post("/api/faucet", { headers: { "X-API-Key": api_key } })).ok()).toBe(true);
  return api_key;
}

/** Place one limit order over HTTP, with a fresh Idempotency-Key. 通过 HTTP 下一张限价单。 */
async function order(request: APIRequestContext, key: string, side: "buy" | "sell", price: string, qty: string) {
  const res = await request.post("/api/orders", {
    headers: { "X-API-Key": key, "Idempotency-Key": crypto.randomUUID() },
    data: { side, price, qty },
  });
  expect(res.status(), await res.text()).toBe(201);
}

test("README screenshots from the real API", async ({ page, request }) => {
  // A maker builds a book: five asks and five bids around 50,000. 做市用户先铺一个订单簿：50,000 上下各五档。
  const maker = await newUser(request, "maker");
  for (const [p, q] of [["50100.00", "0.0200"], ["50150.00", "0.0500"], ["50200.00", "0.0300"], ["50250.00", "0.0800"], ["50300.00", "0.1200"]]) {
    await order(request, maker, "sell", p, q);
  }
  for (const [p, q] of [["49950.00", "0.0100"], ["49900.00", "0.0300"], ["49850.00", "0.0200"], ["49800.00", "0.0400"], ["49700.00", "0.0600"]]) {
    await order(request, maker, "buy", p, q);
  }

  // The viewer trades into it from both sides (4 fills at the maker's prices), then rests two orders.
  // 截图用户从两边吃单（按 maker 价成交 4 笔），再挂两张单。
  const viewer = await newUser(request, "viewer");
  await order(request, viewer, "buy", "50150.00", "0.0300"); // fills 0.02 @ 50,100 + 0.01 @ 50,150
  await order(request, viewer, "sell", "49900.00", "0.0200"); // fills 0.01 @ 49,950 + 0.01 @ 49,900
  await order(request, viewer, "buy", "49600.00", "0.0100");
  await order(request, viewer, "sell", "50400.00", "0.0150");

  // Open /trade as the viewer: put the key where lib/api.ts reads it before any page script runs.
  // 以截图用户身份打开 /trade：在页面脚本运行前把 key 放到 lib/api.ts 读取的位置。
  await page.addInitScript((k) => localStorage.setItem("arena.apiKey", k), viewer);
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/trade");
  await expect(panel(page, "My trades 我的成交").getByRole("row")).toHaveCount(5); // header + 4 fills
  await expect(panel(page, "My open orders 我的挂单").getByRole("row")).toHaveCount(3); // header + 2
  await expect(balanceCells(page, "BTC")).toContainText(["BTC"]);
  // Show click-to-fill: pick the 50,200.00 ask, so the form reads "Buy @ 50200.00". 演示点价填单。
  await page.getByRole("button", { name: "50,200.00: buy at this price" }).click();
  await page.mouse.move(0, 0); // no hover underline in the picture 截图里不要悬停下划线
  await page.screenshot({ path: path.join(SHOTS, "trade-live.png") });

  await page.setViewportSize({ width: 390, height: 844 });
  await page.screenshot({ path: path.join(SHOTS, "trade-mobile.png"), fullPage: true });
});
