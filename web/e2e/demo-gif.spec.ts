// Not a test: records the README demo GIF (docs/screenshots/demo.gif) from the REAL stack. Skipped unless
// DEMO_GIF=1, and it needs a freshly reset database (empty book, no old trades):
//   cd web && pnpm demo:gif          (= DEMO_GIF=1 playwright test demo-gif; needs ffmpeg on PATH or FFMPEG=…)
// Story (~20 s): Alice registers in the browser, claims the faucet and rests a buy; Bob, a second user
// driven over HTTP, sells into it; the trade reaches Alice's page by SSE (no reload); she cancels the rest
// and the hold comes back; reconciliation is checked at the end. Captions narrate each step.
// 不是测试：用真实系统录制 README 的演示动图。除非 DEMO_GIF=1 否则跳过；需要刚重置过的数据库（订单簿为空、没有旧成交）。
// 情节（约 20 秒）：Alice 在浏览器里注册、领水、挂买单；Bob（第二个用户，走 HTTP）卖给她；成交经 SSE 推到 Alice 的页面
// （不刷新）；她撤掉剩余部分，冻结退回；最后跑对账。每一步都有字幕说明。
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { expect, test, type APIRequestContext, type Locator, type Page } from "@playwright/test";
import { balanceCells, panel, uniqueEmail } from "./helpers";

test.skip(!process.env.DEMO_GIF, "set DEMO_GIF=1 to record docs/screenshots/demo.gif");

const OUT = path.resolve(__dirname, "../../docs/screenshots/demo.gif");
const SIZE = { width: 1280, height: 720 };
const ADMIN_KEY = "e2e-admin-key"; // the key playwright.config.ts gives the API it starts 配置里给接口的管理 key

/** Register a user over HTTP (same /api rewrite as the page) and claim the faucet. 通过 HTTP 注册并领水。 */
async function newUser(request: APIRequestContext, who: string): Promise<string> {
  const reg = await request.post("/api/auth/register", { data: { email: uniqueEmail(who) } });
  expect(reg.status()).toBe(201);
  const { api_key } = (await reg.json()) as { api_key: string };
  expect((await request.post("/api/faucet", { headers: { "X-API-Key": api_key } })).ok()).toBe(true);
  return api_key;
}

/** Place one limit order over HTTP with a fresh Idempotency-Key. 通过 HTTP 下一张限价单。 */
async function order(request: APIRequestContext, key: string, side: "buy" | "sell", price: string, qty: string) {
  const res = await request.post("/api/orders", {
    headers: { "X-API-Key": key, "Idempotency-Key": crypto.randomUUID() },
    data: { side, price, qty },
  });
  expect(res.status(), await res.text()).toBe(201);
}

/** Show (or replace) the caption bar at the bottom of the page, then let the viewer read it. 显示字幕并停留。 */
async function say(page: Page, text: string, ms = 1600) {
  await page.evaluate((t) => {
    let el = document.getElementById("demo-caption");
    if (!el) {
      el = document.createElement("div");
      el.id = "demo-caption";
      el.style.cssText =
        "position:fixed;left:50%;bottom:76px;transform:translateX(-50%);z-index:9999;width:max-content;max-width:1220px;" +
        "padding:10px 18px;border-radius:8px;background:rgba(240,185,11,.96);color:#111;" +
        "font:600 19px/1.35 system-ui,sans-serif;box-shadow:0 4px 18px rgba(0,0,0,.5);text-align:center";
      document.body.appendChild(el);
    }
    el.textContent = t;
  }, text);
  await page.waitForTimeout(ms);
}

/** Outline an element for a moment before acting on it, so the viewer sees where the "click" goes. 高亮要操作的元素。 */
async function spot(target: Locator, ms = 450) {
  await target.evaluate((el: HTMLElement) => {
    el.style.outline = "3px solid #f0b90b";
    el.style.outlineOffset = "2px";
  });
  await target.page().waitForTimeout(ms);
  await target.evaluate((el: HTMLElement) => {
    el.style.outline = "";
  });
}

/** Type like a person, so the field visibly fills. 像人一样逐字输入。 */
async function type(field: Locator, text: string) {
  await field.fill("");
  await field.pressSequentially(text, { delay: 45 });
}

test("record the README demo GIF", async ({ browser, request }) => {
  test.setTimeout(180_000);

  // Before recording: a maker puts a small book around 50,000 so the page doesn't start empty.
  // 录制前：做市用户在 50,000 上下铺一个小订单簿，页面一开始就不是空的。
  const maker = await newUser(request, "maker");
  for (const [p, q] of [["50100.00", "0.0200"], ["50150.00", "0.0400"], ["50200.00", "0.0300"], ["50300.00", "0.0800"]]) {
    await order(request, maker, "sell", p, q);
  }
  for (const [p, q] of [["49900.00", "0.0300"], ["49850.00", "0.0200"], ["49800.00", "0.0500"], ["49700.00", "0.0600"]]) {
    await order(request, maker, "buy", p, q);
  }
  const bob = await newUser(request, "bob");

  const videoDir = test.info().outputPath("video");
  const context = await browser.newContext({ viewport: SIZE, recordVideo: { dir: videoDir, size: SIZE } });
  const page = await context.newPage();
  const t0 = Date.now(); // video time 0 ≈ page creation 视频零点约等于页面创建时
  // The full API key appears once after Register; blur it so the GIF never shows a key (the header shows
  // a masked one anyway). 注册后完整 key 会显示一次；模糊掉，动图里永远看不到 key（顶栏本来就遮住了）。
  await page.addInitScript(() => {
    document.addEventListener("DOMContentLoaded", () => {
      const s = document.createElement("style");
      s.textContent = "header code { filter: blur(6px); }";
      document.head.appendChild(s);
    });
  });
  await page.goto("/trade");
  await expect(panel(page, "Order book 订单簿").getByText("50,100.00")).toBeVisible();
  const start = Date.now(); // trim the blank loading frames before this 剪掉这之前的空白加载帧

  await say(page, "Arena Exchange: a play-money BTC-USDT exchange. Go + MySQL ledger, Next.js page, live over SSE", 2200);

  // 1. Register → API key saved in this browser (masked). 注册，key 存在本浏览器（遮住）。
  await say(page, "Alice registers: she gets an API key, stored in this browser and masked on screen", 400);
  await type(page.getByLabel("Email"), "alice@demo.test");
  const reg = page.getByRole("button", { name: "Register", exact: true });
  await spot(reg);
  await reg.click();
  await expect(page.getByText("Registered: your API key is saved in this browser.")).toBeVisible();
  await page.waitForTimeout(700);
  await page.getByRole("button", { name: "Hide" }).click();

  // 2. Faucet. 领水。
  await say(page, "Faucet: 10,000 USDT + 1 BTC of play money (once per UTC day)", 500);
  const faucet = page.getByRole("button", { name: "Faucet" });
  await spot(faucet);
  await faucet.click();
  await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "10,000.00", "0.00"]);
  await page.waitForTimeout(1000);

  // 3. A resting buy: 0.05 × 50,000 = 2,500 USDT moves from available to held. 挂买单，2,500 USDT 转入冻结。
  await say(page, "Alice bids 0.05 BTC @ 50,000: 2,500 USDT moves from available to held, the order rests in the book", 400);
  const form = panel(page, "Place order 下单");
  await type(form.getByLabel("Price"), "50000.00");
  await type(form.getByLabel("Qty"), "0.0500");
  const buy = form.getByRole("button", { name: "Buy BTC" });
  await spot(buy);
  await buy.click();
  await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "7,500.00", "2,500.00"]);
  await expect(panel(page, "Order book 订单簿").getByText("50,000.00")).toBeVisible();
  await page.waitForTimeout(1800);

  // 4. Bob sells into her bid over HTTP; the trade is pushed to her page. Bob 卖给她，成交推送到她的页面。
  await say(page, "Bob, another user (over the API), sells 0.02 BTC @ 49,950: it fills against Alice's bid at her price", 1200);
  await order(request, bob, "sell", "49950.00", "0.0200");
  await expect(panel(page, "Market trades 最新成交").getByText("50,000.00")).toBeVisible();
  await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "7,500.00", "1,500.00"]);
  await expect(balanceCells(page, "BTC")).toHaveText(["BTC", "1.0200", "0.0000"]);
  await say(page, "No reload: Market trades and the book arrive by SSE; My trades, balances and Filled update", 2600);

  // 5. Cancel the unfilled 0.03 → its 1,500 USDT hold comes back. 撤掉未成交的 0.03，1,500 USDT 冻结退回。
  await say(page, "Alice cancels the unfilled 0.03 BTC: its 1,500 USDT hold is released", 400);
  const cancel = panel(page, "My open orders 我的挂单").getByRole("button", { name: "Cancel buy 0.0500 at 50,000.00" });
  await spot(cancel);
  await cancel.click();
  await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "9,000.00", "0.00"]);
  await page.waitForTimeout(1600);

  // 6. Reconciliation: really run it, then say so. 真跑一次对账，再显示结果。
  const recon = await request.get("/api/admin/reconciliation", { headers: { "X-Admin-Key": ADMIN_KEY } });
  expect(await recon.json()).toEqual({ ok: true, mismatches: [] });
  await say(page, "Each money change was one MySQL transaction whose entries sum to zero. Reconciliation: ok", 2800);
  const end = Date.now();

  await context.close(); // the video file is complete only after close 关闭后视频文件才完整
  const webm = await page.video()!.path();

  // webm → GIF: trim the loading frames, 12 fps, 1024 px wide, one shared palette (palettegen/paletteuse).
  // webm → GIF：剪掉加载帧，12 帧/秒，宽 1024，整段共用一张调色板。
  const ffmpeg = process.env.FFMPEG ?? "ffmpeg";
  const from = ((start - t0) / 1000).toFixed(2);
  const length = ((end - start) / 1000 + 0.3).toFixed(2);
  const filters = "fps=12,scale=1024:-1:flags=lanczos";
  execFileSync(ffmpeg, [
    "-y", "-loglevel", "error", "-ss", from, "-t", length, "-i", webm,
    "-filter_complex", `[0:v]${filters},split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=5:diff_mode=rectangle`,
    OUT,
  ]);
  const mb = fs.statSync(OUT).size / 1e6;
  console.log(`demo.gif: ${mb.toFixed(2)} MB, ${length} s from ${webm}`);
  expect(mb).toBeLessThan(6.5);
});
