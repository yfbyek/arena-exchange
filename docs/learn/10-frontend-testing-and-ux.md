# 10 · Front-end tests and UX: Vitest, Playwright, lifted state, responsive CSS
# 10 · 前端测试和体验：Vitest、Playwright、状态提升、响应式 CSS

> **Where this fits 本章位置：** Lane I (web). Chapter 05 built the `/trade` page; this chapter tests it (unit tests for the pure helpers, browser tests against the real Go API) and polishes it: depth bars, click-to-fill, inline validation, toasts, skeletons, a Market Trades panel and a phone layout. You know Node.js and Jest-style tests; this chapter maps them to the tools used here.
> I 线（前端）。第 05 章搭好了 `/trade` 页面；本章给它加测试（纯函数的单元测试、对真实 Go 接口的浏览器测试），并打磨体验：深度条、点价填单、行内校验、提示条、骨架屏、最新成交面板和手机布局。你会 Node.js 和 Jest 风格的测试，本章把它们对应到这里用的工具。
>
> Versions 版本: Vitest 5, Playwright 1.66, Next.js 16, React 19 (see `web/package.json`). Snippets marked *illustrative* are simplified; the real code is linked in the last section.
> 标了 *示意* 的代码片段是简化版，真实代码见最后一节的链接。

---

## 1. Two kinds of tests 两种测试

| | Unit test 单元测试 | Browser (end-to-end) test 浏览器端到端测试 |
|---|---|---|
| Tool 工具 | Vitest | Playwright |
| Tests 测什么 | one pure function: input → output | the whole stack: Chromium → Next → Go → MySQL |
| Speed 速度 | ~100 ms for all 36 | ~10 s plus a build |
| Finds 能发现 | a rounding bug in `formatDecimal` | a broken rewrite, a wrong locator, money that doesn't come back after cancel |
| Run 运行 | `pnpm test` | `pnpm test:e2e` |

Rule of thumb: put logic in **pure functions** (`lib/*.ts`, no React, no fetch) and unit-test them hard; keep components thin; then a few browser tests prove the pieces are wired together. This is the "test pyramid": many cheap tests at the bottom, few expensive ones at the top.
经验法则：把逻辑放进**纯函数**（`lib/*.ts`，不碰 React、不发请求），用单元测试狠狠地测；组件保持很薄；再用少量浏览器测试证明各部分接得上。这就是「测试金字塔」：底下很多便宜的测试，顶上少量昂贵的测试。

---

## 2. Vitest vs Jest Vitest 和 Jest 的区别

If you have written Jest, you can already write Vitest: `describe`, `it`, `expect(x).toBe(y)`, `toEqual`, `toBeNull` are the same. The differences are underneath:

| | Jest | Vitest |
|---|---|---|
| TypeScript / ESM | needs `ts-jest` or Babel config | native (uses Vite's transformer, esbuild) |
| Config 配置 | `jest.config.js` | `vitest.config.mts` (or reuse `vite.config`) |
| Globals | `describe/it/expect` are global | **import them** (`import { describe, it, expect } from "vitest"`) unless `globals: true` |
| Watch mode | `jest --watch` | `vitest` (watch is the default); `vitest run` runs once (CI) |
| Mocks | `jest.fn()` | `vi.fn()` |

会写 Jest 就会写 Vitest：`describe`、`it`、`expect(x).toBe(y)`、`toEqual`、`toBeNull` 都一样。区别在底层：Vitest 原生支持 TypeScript 和 ESM（用 Vite 的转换器），不用配 `ts-jest` 或 Babel；默认是监听模式，`vitest run` 才是跑一次就退出（CI 用这个）；`describe/it/expect` 要显式导入；`jest.fn()` 换成 `vi.fn()`。

```ts
// web/lib/ticks.test.ts (real)
import { describe, expect, it } from "vitest";
import { tickDirections } from "./ticks";

const p = (...prices: string[]) => prices.map((price) => ({ price }));

it("compares as numbers, not as text", () => {
  // As strings "9.00" > "10.00"; as amounts it is lower. 按字符串比 "9.00" 更大，按金额比它更小。
  expect(tickDirections(p("9.00", "10.00"))).toEqual(["down", "flat"]);
});
```

**What to test in a money UI 金额界面要测什么：** rounding vs truncation (`"0.999999"` at 2 dp must show `0.99`, not `1.00`), values above 2^53 (`"9007199254740993"` must keep its last digit, which a `Number` would lose), and bad input (`"-1"`, `"1e5"`, `"50,000"`, `""`). Our helpers never call `Number()` on an amount, and the tests prove it.
四舍五入还是截断（2 位小数时 `"0.999999"` 要显示 `0.99` 而不是 `1.00`）、超过 2^53 的值（`"9007199254740993"` 最后一位不能变，`Number` 会弄丢它）、坏输入（`"-1"`、`"1e5"`、`"50,000"`、`""`）。我们的工具函数从不对金额调用 `Number()`，测试证明了这一点。

---

## 3. Playwright vs Cypress Playwright 和 Cypress 的区别

Both drive a real browser. The practical differences:
两者都驱动真实浏览器。实际区别：

| | Cypress | Playwright |
|---|---|---|
| Where the test runs 测试代码在哪跑 | inside the browser, next to your app | in Node, talking to the browser over a protocol (CDP) |
| Multiple users / tabs 多用户、多标签页 | awkward (one tab) | easy: `browser.newContext()` = a fresh profile with its own `localStorage` |
| Browsers | Chromium family, Firefox, (WebKit experimental) | Chromium, Firefox, WebKit |
| Async style | chained commands `cy.get().click()` | plain `async/await` |
| Waiting 等待 | automatic retries | automatic: `expect(locator).toHaveText(...)` retries until it passes or times out |
| Starting servers 启动服务 | external tool (`start-server-and-test`) | built in: `webServer` in the config (§4) |

The deciding feature here is **contexts**: PRD F12 is "two browsers (two users) trade with each other". In Playwright that is two lines (`const seller = await (await browser.newContext()).newPage()`), and each context has its own `localStorage`, so its own API key.
这里起决定作用的是**上下文（context）**：PRD F12 要求「两个浏览器（两个用户）互相成交」。Playwright 里两行就够，每个 context 有自己的 `localStorage`，也就有自己的 API key。

**Auto-waiting 自动等待.** The page polls every second, so a balance changes "a bit later". Never write `sleep(1000)`. Write the expectation and let it retry:
页面每秒轮询，余额是「过一会儿」才变。不要写 `sleep(1000)`，直接写期望，让它自己重试：

```ts
// web/e2e/trade.spec.ts (real): retries for up to 5 s until the row shows the hold 最多重试 5 秒
await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "9,500.00", "500.00"]);
```

---

## 4. The webServer config webServer 配置

A browser test needs the app running. Playwright's `webServer` starts it before the tests, waits until a URL answers, and stops it after. It can be an **array**, so we start two servers: the Go API and the Next app.
浏览器测试需要应用在跑。Playwright 的 `webServer` 在测试前启动它，等某个 URL 能访问，测试完再停掉。它可以是**数组**，所以我们启动两个服务：Go 接口和 Next 应用。

```ts
// web/playwright.config.ts (illustrative)
webServer: [
  {
    command: "cd .. && go build -o bin/exchange ./cmd/exchange && exec ./bin/exchange",
    url: `http://127.0.0.1:${API_PORT}/v1/docs`,            // "ready" = this URL answers 这个地址能访问就算就绪
    env: { DB_DSN, HTTP_ADDR: `127.0.0.1:${API_PORT}`, ADMIN_KEY: "e2e-admin-key" },
    reuseExistingServer: false,                              // never test against a stale server 不复用旧进程
  },
  {
    command: "pnpm build && cp -R .next/static .next/standalone/.next/ && exec node .next/standalone/server.js",
    url: `http://127.0.0.1:${WEB_PORT}/trade`,
    env: { API_ORIGIN: `http://127.0.0.1:${API_PORT}`, PORT: String(WEB_PORT), HOSTNAME: "127.0.0.1" },
  },
],
```

Three details worth explaining in an interview:
面试时值得讲的三个细节：

1. **Ports and the DSN are env vars** (`E2E_API_PORT`, `E2E_WEB_PORT`, `E2E_DB_DSN`), so CI, your laptop and a second checkout don't fight over :8080. 端口和 DSN 都是环境变量，CI、本机和另一个检出目录不会抢同一个端口。
2. **`API_ORIGIN` is a build-time value.** Next writes `rewrites()` into the build (`.next/routes-manifest.json`), so the web server must be *built* with the test API's address. That's why the command runs `pnpm build` itself. `API_ORIGIN` 是构建时的值：Next 把 rewrites 写进构建产物，所以必须用测试接口的地址*构建*，命令里才自己跑 `pnpm build`。
3. **We test the production artifact**, started exactly like `web/Dockerfile` does (standalone `server.js` + copied static files), not `next dev`. A dev-only bug can't hide a prod-only bug. 我们测的是生产构建，启动方式和 `web/Dockerfile` 一模一样，而不是 `next dev`。

`exec` replaces the shell with the real process, so when Playwright stops the server, the SIGTERM reaches Go directly and its graceful shutdown runs (TECH-SPEC §8).
`exec` 让真正的进程替换掉 shell，Playwright 停服务时 SIGTERM 直接发给 Go，它的优雅关闭才会执行（TECH-SPEC §8）。

**Test data 测试数据.** The tests share one database, so: unique emails per run (`Date.now()`), `workers: 1` (one test at a time, one order book), and every test leaves the book as it found it (the buy is cancelled, the cross fills completely). CI starts from an empty DB; locally reset the DB you point `E2E_DB_DSN` at.
所有测试共用一个库，所以：每次运行用唯一邮箱，`workers: 1`（一次一个测试，一个订单簿），每个测试结束时订单簿恢复原样（买单撤掉，对冲的两单完全成交）。CI 从空库开始；本地要重置 `E2E_DB_DSN` 指向的那个库。

---

## 5. Accessible buttons, and why tests find things by role 无障碍按钮，以及测试为什么按角色找元素

A clickable price could be a `<td onClick>`. Don't. A `<div>`/`<td>` with a click handler can't be reached with Tab, doesn't react to Enter/Space and is announced as plain text. A real `<button type="button">` gets all three for free. Style it to look like text if you want.
可点击的价格可以写成 `<td onClick>`，但别这样。带点击事件的 `<div>`/`<td>` 用 Tab 到不了，回车、空格没反应，读屏软件也只把它当普通文字。真正的 `<button type="button">` 这三样都自带。想让它看起来像文字，用 CSS 改样式就行。

```tsx
// web/components/OrderBook.tsx (illustrative)
<button
  type="button"                                     // not "submit": it's not inside a form's submit flow 不是提交按钮
  onClick={() => onPick(r.price, "buy")}
  aria-label={`${fmtPrice(r.price)}: buy at this price`} // what a screen reader says; starts with the visible text
>
  {fmtPrice(r.price)}
</button>
```

Other accessibility pieces used here: each `<section>` is labelled by its `<h2>` (`aria-labelledby`), which makes it a named **region**; invalid inputs get `aria-invalid` and `aria-describedby` pointing at the message; toasts live in a `role="status"` region that is always in the DOM; `:focus-visible` draws a ring only for keyboard focus.
这里用到的其他无障碍做法：每个 `<section>` 用自己的 `<h2>` 命名（`aria-labelledby`），成为有名字的**区域**；不合法的输入框带 `aria-invalid`，并用 `aria-describedby` 指向提示文字；提示条放在一直存在的 `role="status"` 区域里；`:focus-visible` 只在键盘聚焦时画焦点环。

The payoff in tests: Playwright locators can use the same names a screen reader uses, so the tests don't depend on CSS classes.
测试上的好处：Playwright 定位器可以用读屏软件用的同一套名字，测试不依赖 CSS 类名。

```ts
page.getByRole("region", { name: "Balances 余额" })          // the panel 面板
page.getByRole("button", { name: "50,000.00: buy at this price" }) // a book level 订单簿的一档
form.getByLabel("Price")                                       // <label>Price <input/></label>
```

If a locator is hard to write, the page is probably hard to use with a keyboard or screen reader too.
如果一个定位器很难写，这个页面多半用键盘或读屏软件也很难用。

---

## 6. Lifting state up 状态提升

Click-to-fill means the **OrderBook** changes the **OrderForm**'s price and side. They are siblings, and React data flows only down (props) and up (callbacks). So the state moves to their closest common parent, the trade page, which passes the value down to the form and a setter down to the book:
点价填单意味着**订单簿**要改**下单表单**的价格和方向。它们是兄弟组件，而 React 的数据只能往下（props）和往上（回调）流。所以把状态挪到它们最近的共同父组件，也就是交易页，由它把值传给表单、把修改函数传给订单簿：

```tsx
// web/app/trade/page.tsx (illustrative)
const [side, setSide] = useState<Side>("buy");
const [price, setPrice] = useState("50000.00");
const onPick = (p: string, s: Side) => { setPrice(p); setSide(s); };

<OrderBook onPick={onPick} />
<OrderForm side={side} price={price} onSideChange={setSide} onPriceChange={setPrice} apiKey={apiKey} />
```

`qty` stays inside OrderForm because nobody else needs it. Lift only what is shared: lifting everything turns the page into a god component. A global store (Redux, Zustand) would also work, but for one page and two siblings it adds a dependency and indirection for no gain.
`qty` 留在 OrderForm 里，因为别的组件用不到。只提升共享的状态：全部提升会让页面变成什么都管的「上帝组件」。用全局状态库（Redux、Zustand）也行，但一个页面两个兄弟组件，多一个依赖、多一层间接，没有好处。

Which side does a click pick? Clicking an **ask** (someone selling at 50,100) means "I want to buy at 50,100", so it picks **Buy**; a **bid** picks **Sell**. That's what every exchange does.
点击选哪个方向？点**卖单**（有人在 50,100 卖）表示「我想按 50,100 买」，所以选**买入**；点**买单**选**卖出**。所有交易所都这么做。

---

## 7. Derived data and useMemo 派生数据和 useMemo

Depth bars are **derived**: they are computed from the book, never stored next to it. Storing them in state would mean two copies that can disagree. Compute during render; add `useMemo` when the computation isn't trivial and its input is often the same object:
深度条是**派生数据**：从订单簿算出来，不和订单簿存在一起。存进 state 就会有两份可能不一致的数据。在渲染时计算；当计算不算简单、而且输入经常是同一个对象时，加上 `useMemo`：

```tsx
// web/components/OrderBook.tsx (real)
const depth = useMemo(() => (data ? bookDepth(data) : null), [data]);
```

Why it pays off here: the book is polled every second, but TanStack Query uses **structural sharing**: if the new JSON equals the old, `data` keeps the same object reference, so `useMemo` returns the cached result. And hooks must run before any early `return` (Rules of Hooks), which is why the memo handles `data === undefined` itself.
为什么这里值得：订单簿每秒轮询，但 TanStack Query 有**结构共享**：新 JSON 和旧的一样时，`data` 还是同一个对象引用，`useMemo` 直接返回缓存结果。另外 hook 必须在任何提前 `return` 之前调用（Hooks 规则），所以 memo 自己处理 `data === undefined` 的情况。

Counter-example: the form's `validateOrder(price, qty)` is a few string checks, so it runs on every render with no `useMemo`. Memoising cheap work only adds noise.
反例：表单里的 `validateOrder(price, qty)` 只是几个字符串检查，每次渲染直接算，不加 `useMemo`。给便宜的计算加缓存只会增加噪音。

The bar itself is drawn by CSS from one custom property per row, so no extra DOM:
条本身由 CSS 按每行一个自定义属性画出来，不需要额外的 DOM：

```css
/* web/components/OrderBook.module.css (real) */
.level { background: linear-gradient(to left, var(--bar) var(--depth), transparent var(--depth)); }
```

---

## 8. A responsive grid with CSS modules 用 CSS Module 写响应式网格

Mobile first: the default CSS is the phone layout (one column), and `@media (min-width: …)` adds columns as the screen grows. `grid-template-areas` names the slots, so moving a panel is one line of CSS, not a JSX change:
移动端优先：默认 CSS 就是手机布局（一栏），屏幕变宽时用 `@media (min-width: …)` 加栏。`grid-template-areas` 给格子起名字，挪一个面板只改一行 CSS，不用改 JSX：

```css
/* web/app/trade/trade.module.css (illustrative) */
.grid { display: grid; grid-template-columns: minmax(0, 1fr); grid-template-areas: "book" "form" "balances" "trades"; }
.book { grid-area: book; }  /* …form, balances, trades… */
@media (min-width: 1100px) {
  .grid { grid-template-columns: repeat(3, minmax(0, 1fr));
          grid-template-areas: "book form trades" "book balances trades"; }
}
```

`minmax(0, 1fr)` instead of `1fr`: a plain `1fr` column can't shrink below its widest content (a long table), which makes the page scroll sideways on a phone. With `minmax(0, …)` the column shrinks and the table scrolls inside its own `overflow-x: auto` box. The browser test checks this: at 375 px, `document.documentElement.scrollWidth` must be ≤ 375.
用 `minmax(0, 1fr)` 而不是 `1fr`：普通的 `1fr` 列不能比它最宽的内容（比如一张长表格）更窄，手机上整页就会横向滚动。用 `minmax(0, …)` 列可以缩小，表格在自己的 `overflow-x: auto` 容器里滚动。浏览器测试会检查这一点：375 px 宽时 `document.documentElement.scrollWidth` 必须 ≤ 375。

Keep DOM order = reading order on every screen (book → form → balances → trades), because Tab follows the DOM, not the grid.
在所有屏幕上都让 DOM 顺序等于阅读顺序（订单簿 → 表单 → 余额 → 成交），因为 Tab 键按 DOM 顺序走，不按网格位置走。

---

## 9. Feedback: validation, toasts, skeletons, empty states 反馈：校验、提示条、骨架屏、空状态

- **Validate before sending, but the server decides.** The form mirrors the server's rules (tick 0.01, lot 0.0001, > 0, price ≤ 1,000,000, qty ≤ 100) and disables the button when they fail. Insufficient balance is only a **warning**: balances on screen can be a second old, so the server's `INSUFFICIENT_FUNDS` stays the real check. 发送前校验，但服务器说了算。余额不足只是**警告**：屏幕上的余额可能是一秒前的。
- **Toasts** report the result of a click (placed, cancelled, faucet, registered, or the error code + request id). The provider keeps the list; the context only carries the `toast()` function, so a new toast doesn't re-render the components that call it. 提示条报告一次点击的结果；context 里只放 `toast()` 函数。
- **Skeletons** (grey bars) on first load keep the layout from jumping; **empty states** say what to do next ("Register to see your open orders."), not just "—". 首次加载时的骨架屏让布局不跳动；空状态告诉用户下一步做什么。
- **A missing feed is not an error page.** Market Trades shows "No trades yet." plus a muted reason on any error, e.g. a 404 from an API version without the endpoint. 成交流缺失不是错误页面。

---

## Exercises 练习

**1. Write the missing test 补一个测试.** `formatDecimal` truncates. Write a Vitest test proving `formatDecimal("1999.999", 2)` is `"1,999.99"` and explain in one sentence why truncation (not rounding) is the right choice for a balance.
`formatDecimal` 是截断。写一个 Vitest 测试证明 `formatDecimal("1999.999", 2)` 是 `"1,999.99"`，并用一句话解释为什么余额显示用截断而不是四舍五入。

<details><summary>Answer 答案</summary>

```ts
import { expect, it } from "vitest";
import { formatDecimal } from "./format";

it("truncates a balance instead of rounding it up", () => {
  expect(formatDecimal("1999.999", 2)).toBe("1,999.99");
});
```
Rounding up would show 2,000.00, money the user doesn't have; if they then place an order for 2,000 it fails with INSUFFICIENT_FUNDS. Showing less than you have is safe, showing more is not.
四舍五入会显示 2,000.00，这是用户没有的钱；用户按 2,000 下单就会收到 INSUFFICIENT_FUNDS。少显示是安全的，多显示不行。
</details>

**2. Find the flaky test 找出不稳定的测试.** A teammate writes `await page.click("text=Faucet"); await page.waitForTimeout(1000); expect(await page.textContent(".balance")).toBe("10,000.00")`. List what is fragile and rewrite it in our style.
同事写了上面这段。指出哪里脆弱，并按我们的风格重写。

<details><summary>Answer 答案</summary>

Fragile: a fixed 1 s sleep races the 1 s poll (sometimes the balance arrives at 1.05 s); `textContent` reads once and never retries; `.balance` is a CSS class (a restyle breaks the test) and may match several elements; `text=Faucet` could also match the toast text. Rewrite with role locators and a retrying assertion:
脆弱之处：固定睡 1 秒和 1 秒轮询赛跑；`textContent` 只读一次不重试；`.balance` 是 CSS 类名，改样式就坏，还可能匹配多个元素；`text=Faucet` 也可能匹配到提示条文字。用角色定位器和会重试的断言重写：

```ts
await page.getByRole("button", { name: "Faucet" }).click();
await expect(balanceCells(page, "USDT")).toHaveText(["USDT", "10,000.00", "0.00"]);
```
</details>

**3. Lift one more piece of state 再提升一个状态.** Product wants: clicking a book level fills the **qty** too, with that level's qty. What changes, and what is the risk for the user?
产品要求：点击订单簿某一档时，把那一档的**数量**也填进表单。要改什么？对用户有什么风险？

<details><summary>Answer 答案</summary>

`qty` is now shared, so it moves from OrderForm into the trade page like price: `const [qty, setQty] = useState("0.0100")`, OrderForm takes `qty` + `onQtyChange`, and `onPick(price, side, qty)` sets all three; OrderBook passes `r.qty` (the raw `"0.0400"`, not the formatted text). Risk: the level's qty can be large (e.g. 12 BTC), and one click + Enter would try to take all of it. Mitigations: keep the funds warning visible, or cap the filled qty at what the balance allows.
`qty` 变成共享状态，所以像价格一样从 OrderForm 挪到交易页：页面里加 `useState`，OrderForm 接收 `qty` 和 `onQtyChange`，`onPick(price, side, qty)` 同时设三个值；OrderBook 传 `r.qty`（原始的 `"0.0400"`，不是格式化后的文字）。风险：某一档的数量可能很大（比如 12 BTC），点一下再回车就会想把它全吃掉。应对：让余额不足警告保持可见，或者把填入的数量限制在余额允许的范围内。
</details>

---

## How our code does it 我们的代码怎么做

- [`web/vitest.config.mts`](../../web/vitest.config.mts) L11–15: `@` alias like tsconfig, `include: ["lib/**/*.test.ts"]` so Vitest never picks up the Playwright files in `e2e/`, plain Node environment (the helpers are pure). 只收 `lib/` 下的测试，不碰 `e2e/`。
- [`web/lib/format.test.ts`](../../web/lib/format.test.ts), [`validate.test.ts`](../../web/lib/validate.test.ts), [`depth.test.ts`](../../web/lib/depth.test.ts), [`ticks.test.ts`](../../web/lib/ticks.test.ts): 36 tests: truncation, values above 2^53, negative/garbage input, tick/lot/max, exact funds boundary (500.00 vs 500.00 is not a warning), depth scaling, zero ticks. 36 个测试。
- [`web/lib/validate.ts`](../../web/lib/validate.ts) L66 `validateOrder`, L84 `fundsWarning` (§9); [`web/lib/depth.ts`](../../web/lib/depth.ts) L29 `bookDepth` (§7); [`web/lib/ticks.ts`](../../web/lib/ticks.ts) L16 `tickDirections`.
- [`web/app/trade/page.tsx`](../../web/app/trade/page.tsx) L34–35 lifted `side`/`price`, L64 `onPick`, L79 and L82 passing them down (§6). 状态提升。
- [`web/components/OrderBook.tsx`](../../web/components/OrderBook.tsx) L29 `useMemo` (§7), L43 the `--depth` custom property, L50–58 the price `<button>` (§5); [`OrderBook.module.css`](../../web/components/OrderBook.module.css) L16 the gradient bar.
- [`web/components/OrderForm.tsx`](../../web/components/OrderForm.tsx) L57–59 validation derived on every render, L111/L124 `aria-invalid`, L139 the disabled submit.
- [`web/components/Toast.tsx`](../../web/components/Toast.tsx) L31 `ToastProvider`, L68 `useToast`; [`web/components/MarketTrades.tsx`](../../web/components/MarketTrades.tsx) L27 the tick memo; [`web/lib/marketTrades.ts`](../../web/lib/marketTrades.ts) L17 the `["marketTrades"]` key whose value is a plain `MarketTrade[]`, so a push source can `setQueryData` into it later.
- [`web/app/trade/trade.module.css`](../../web/app/trade/trade.module.css) L13, L46–68: mobile-first areas (§8); [`web/app/globals.css`](../../web/app/globals.css) L41 `:focus-visible`.
- [`web/playwright.config.ts`](../../web/playwright.config.ts) L19 `workers: 1`, L29–62 the two `webServer`s (§4); [`web/e2e/helpers.ts`](../../web/e2e/helpers.ts) L10 `panel()` by role; [`web/e2e/trade.spec.ts`](../../web/e2e/trade.spec.ts) L8 hold → cancel, L31 validation, L47 two users + click-to-fill, L85 375 px layout.
- [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml): the web job runs `pnpm test`; the `browser` job starts MySQL 8.0, applies the schema, `playwright install --with-deps chromium`, runs `pnpm test:e2e` and uploads `playwright-report/` + `bin/e2e-api.log` on failure. CI 的 web 任务跑单元测试，browser 任务跑浏览器测试，失败时上传报告。

Run it 运行:

```bash
cd web
pnpm test                       # unit tests, ~1 s
# browser tests: needs MySQL (make up) and an empty book in the DB you point at
E2E_DB_DSN='root:root@tcp(127.0.0.1:3307)/arena?parseTime=true&loc=UTC' pnpm test:e2e
pnpm exec playwright show-report   # open the HTML report 打开 HTML 报告
SCREENSHOTS=1 pnpm test:e2e screenshots   # regenerate docs/screenshots (fresh DB first) 重新生成截图（先重置库）
```
