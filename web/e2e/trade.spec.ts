// The /trade page against the real Go API and MySQL (playwright.config.ts starts both).
// Covers PRD F1–F4, F6, F7 and F12 through the browser, the way a demo trader uses them.
// /trade 页面对真实的 Go 接口和 MySQL 的测试（playwright.config.ts 会启动两者）。
// 按演示用户的用法，从浏览器覆盖 PRD F1–F4、F6、F7、F12。
import { expect, test } from "@playwright/test";
import { balanceCells, faucet, panel, placeOrder, register } from "./helpers";

test("register → faucet → buy holds USDT → cancel releases it", async ({ page }) => {
  await register(page, "holder");
  await faucet(page);

  // 50,000.00 × 0.0100 = 500.00 USDT moves from available to held. 500 USDT 从可用转到冻结。
  const form = panel(page, "Place order 下单");
  await form.getByLabel("Price").fill("50000.00");
  await form.getByLabel("Qty").fill("0.0100");
  await expect(form.getByText("500.00 USDT")).toBeVisible(); // the display-only preview 只做显示的预览
  await placeOrder(page, "buy", "50000.00", "0.0100");
  await expect(page.getByText("Order placed: buy 0.0100 @ 50,000.00")).toBeVisible();
  await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "9,500.00", "500.00"]);

  const open = panel(page, "My open orders 我的挂单");
  await expect(open.getByRole("row", { name: /Buy 0\.0100 50,000\.00/ })).toBeVisible();

  // Cancel → the whole hold comes back (nothing was filled). 撤单 → 冻结全部退回（没有成交）。
  await open.getByRole("button", { name: "Cancel buy 0.0100 at 50,000.00" }).click();
  await expect(page.getByText("Order cancelled: buy 0.0100 @ 50,000.00")).toBeVisible();
  await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "10,000.00", "0.00"]);
  await expect(open.getByText("No open orders.")).toBeVisible();
});

test("the form blocks off-tick prices before sending anything", async ({ page }) => {
  await register(page, "validator");
  const form = panel(page, "Place order 下单");
  await form.getByLabel("Price").fill("50000.005");
  await expect(form.getByText("Must be a multiple of 0.01")).toBeVisible();
  await expect(form.getByLabel("Price")).toHaveAttribute("aria-invalid", "true");
  await expect(form.getByRole("button", { name: "Buy BTC" })).toBeDisabled();

  // No faucet yet: a valid buy shows the insufficient-funds warning but can still be sent.
  // 还没领水：合法的买单会显示余额不足警告，但仍然可以提交。
  await form.getByLabel("Price").fill("50000.00");
  await expect(form.getByText("Not enough USDT: this order holds 500.00, available 0.00.")).toBeVisible();
  await form.getByRole("button", { name: "Buy BTC" }).click();
  await expect(page.getByText(/^Order failed: INSUFFICIENT_FUNDS/)).toBeVisible(); // the server has the last word 服务器说了算
});

test("two users cross: click-to-fill, then both see the trade", async ({ browser }) => {
  // Two browser contexts = two separate localStorage = two users (PRD F12). 两个浏览器上下文 = 两个用户。
  const seller = await (await browser.newContext()).newPage();
  const buyer = await (await browser.newContext()).newPage();

  await register(seller, "seller");
  await faucet(seller);
  await placeOrder(seller, "sell", "50000.00", "0.0100");
  await expect(balanceCells(seller, "BTC")).toHaveText(["BTC", "0.9900", "0.0100"]);

  await register(buyer, "buyer");
  await faucet(buyer);
  // Click the seller's ask in the book: the form gets its price and switches to Buy.
  // 点订单簿里卖家的那一档：表单填入价格并切换到买入。
  const form = panel(buyer, "Place order 下单");
  await form.getByLabel("Sell 卖").check(); // start from Sell to prove the click switches it 先切到卖出，证明点击会切回来
  await buyer.getByRole("button", { name: "50,000.00: buy at this price" }).click();
  await expect(form.getByLabel("Price")).toHaveValue("50000.00");
  await expect(form.getByLabel("Buy 买")).toBeChecked();
  await form.getByLabel("Qty").fill("0.0100");
  await form.getByRole("button", { name: "Buy BTC" }).click();

  // Both sides settled at the maker's price; the seller pays the 0.1% fee (TECH-SPEC §2.3).
  // 双方按 maker 价格结算；卖方付 0.1% 手续费（TECH-SPEC §2.3）。
  const time = /^\d\d:\d\d:\d\d$/;
  await expect(panel(buyer, "My trades 我的成交").getByRole("row").nth(1).getByRole("cell")).toHaveText([
    "Buy", "0.0100", "50,000.00", "0.000000", time,
  ]);
  await expect(panel(seller, "My trades 我的成交").getByRole("row").nth(1).getByRole("cell")).toHaveText([
    "Sell", "0.0100", "50,000.00", "0.500000", time,
  ]);
  await expect(balanceCells(buyer, "USDT")).toHaveText(["USDT", "9,500.00", "0.00"]);
  await expect(balanceCells(buyer, "BTC")).toHaveText(["BTC", "1.0100", "0.0000"]);
  await expect(balanceCells(seller, "USDT")).toHaveText(["USDT", "10,499.50", "0.00"]); // 10,000 + 500 − 0.50 fee
  await expect(balanceCells(seller, "BTC")).toHaveText(["BTC", "0.9900", "0.0000"]);
  await expect(panel(seller, "My open orders 我的挂单").getByText("No open orders.")).toBeVisible();
});

test("fits a 375 px phone: panels stack, nothing scrolls sideways", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 812 });
  await register(page, "phone");
  await faucet(page);
  // Wider tables may scroll inside their panel, but the page itself must not. 表格可以在面板里滚动，页面本身不能横向滚动。
  const pageWidth = await page.evaluate(() => document.documentElement.scrollWidth);
  expect(pageWidth).toBeLessThanOrEqual(375);
  // Stacked: the order form starts below the order book. 一栏排列：下单表单在订单簿下面。
  const book = await panel(page, "Order book 订单簿").boundingBox();
  const form = await panel(page, "Place order 下单").boundingBox();
  expect(form!.y).toBeGreaterThan(book!.y + book!.height - 1);
});
