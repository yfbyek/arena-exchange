// Small page helpers shared by the browser tests. Locators use what a user sees (roles, labels, text),
// not CSS classes, so a restyle doesn't break the tests and the page stays accessible.
// 浏览器测试共用的小工具。定位用用户看得到的东西（角色、标签、文字），不用 CSS 类名：改样式不会弄坏测试，页面也保持无障碍。
import { expect, type Page } from "@playwright/test";

/** A unique email per run, so reruns against the same DB never hit EMAIL_TAKEN. 每次运行唯一的邮箱。 */
export const uniqueEmail = (who: string) => `${who}-${Date.now()}-${Math.floor(Math.random() * 1e6)}@e2e.test`;

/** One panel, found by its heading (Panel.tsx labels each <section> with its <h2>). 按标题找到一个面板。 */
export const panel = (page: Page, title: string) => page.getByRole("region", { name: title });

/** The cells of one asset's row in Balances: [asset, available, held]. 余额面板里某资产那一行的单元格。 */
export const balanceCells = (page: Page, asset: "USDT" | "BTC") =>
  panel(page, "Balances 余额").getByRole("row", { name: asset }).getByRole("cell");

/** Open /trade, register a new user through the header and wait for the success toast. 打开页面并注册新用户。 */
export async function register(page: Page, who: string) {
  await page.goto("/trade");
  await page.getByLabel("Email").fill(uniqueEmail(who));
  await page.getByRole("button", { name: "Register", exact: true }).click();
  await expect(page.getByText("Registered: your API key is saved in this browser.")).toBeVisible();
}

/** Press Faucet and wait until the balances show the 10,000 USDT + 1 BTC. 领水并等余额到账。 */
export async function faucet(page: Page) {
  await page.getByRole("button", { name: "Faucet" }).click();
  await expect(page.getByText("Faucet: +10,000 USDT and +1 BTC.")).toBeVisible();
  await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "10,000.00", "0.00"]);
  await expect(balanceCells(page, "BTC")).toHaveText(["BTC", "1.0000", "0.0000"]);
}

/** Fill the order form and submit it. 填写下单表单并提交。 */
export async function placeOrder(page: Page, side: "buy" | "sell", price: string, qty: string) {
  const form = panel(page, "Place order 下单");
  await form.getByLabel(side === "buy" ? "Buy 买" : "Sell 卖").check();
  await form.getByLabel("Price").fill(price);
  await form.getByLabel("Qty").fill(qty);
  await form.getByRole("button", { name: side === "buy" ? "Buy BTC" : "Sell BTC" }).click();
}
