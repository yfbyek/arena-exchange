import { defineConfig, devices } from "@playwright/test";

// Browser tests against the REAL stack: Playwright starts the Go API and the built Next.js app itself
// (webServer below), then drives Chromium through /trade. Ports and the database come from env vars so
// CI, a laptop and parallel checkouts don't collide:
//   E2E_API_PORT (default 18081), E2E_WEB_PORT (default 13001),
//   E2E_DB_DSN   (default the `arena` DB of `make up`; it needs the schema and an EMPTY order book).
// 针对真实系统的浏览器测试：Playwright 自己启动 Go 接口和构建好的 Next.js（见下面的 webServer），再用 Chromium 操作
// /trade。端口和数据库来自环境变量，CI、本机和多个检出目录互不冲突。E2E_DB_DSN 默认是 `make up` 的 arena 库，
// 需要已建表且订单簿为空。
const API_PORT = Number(process.env.E2E_API_PORT ?? 18081);
const WEB_PORT = Number(process.env.E2E_WEB_PORT ?? 13001);
const DB_DSN = process.env.E2E_DB_DSN ?? "root:root@tcp(127.0.0.1:3307)/arena?parseTime=true&loc=UTC";

export default defineConfig({
  testDir: "./e2e",
  // The tests share one order book, so they run one at a time, in file order.
  // 所有测试共用一个订单簿，所以一个一个按顺序跑。
  workers: 1,
  fullyParallel: false,
  forbidOnly: !!process.env.CI, // a stray test.only fails CI instead of silently skipping the rest 防止误留 test.only
  reporter: [["list"], ["html", { open: "never" }]], // HTML report in playwright-report/ (uploaded by CI on failure)
  use: {
    baseURL: `http://127.0.0.1:${WEB_PORT}`,
    trace: "retain-on-failure", // a step-by-step recording of failed tests 失败的测试留下逐步录像
    screenshot: "only-on-failure",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: [
    {
      // Build and run the exchange from the repo root, like scripts/e2e.sh. `exec` makes the binary the
      // process Playwright stops at the end, so it gets the SIGTERM (graceful shutdown). Its access log
      // (one line per request) goes to bin/e2e-api.log instead of flooding the test output.
      // 和 scripts/e2e.sh 一样在仓库根目录编译并运行交易所。`exec` 让二进制成为 Playwright 最后要停的那个进程，
      // 所以 SIGTERM 直接发给它（优雅关闭）。它的访问日志（每个请求一行）写到 bin/e2e-api.log，不刷屏。
      name: "api",
      command: "cd .. && go build -o bin/exchange ./cmd/exchange && exec ./bin/exchange 2> bin/e2e-api.log",
      url: `http://127.0.0.1:${API_PORT}/v1/docs`,
      // Every browser request reaches the API through the Next server below, from 127.0.0.1: that server is
      // the proxy, so it is trusted exactly like the web container in compose (TECH-SPEC §7.2, §7.4). Without
      // it, all tests would share one client IP: 5 registrations per minute and 5 streams in total.
      // 所有浏览器请求都经下面的 Next 服务从 127.0.0.1 到达接口：它就是代理，所以和 compose 里的 web 容器一样受信任
      // （技术方案 §7.2、§7.4）。不设的话，所有测试共用一个客户端 IP：每分钟只能注册 5 次、推送一共 5 条。
      env: { DB_DSN, HTTP_ADDR: `127.0.0.1:${API_PORT}`, ADMIN_KEY: "e2e-admin-key", TRUSTED_PROXIES: "127.0.0.1,::1" },
      reuseExistingServer: false, // always our own fresh process; a busy port fails fast 总是自己启动；端口被占就直接失败
      timeout: 180_000,
    },
    {
      // The production build, run the way web/Dockerfile runs it (standalone server.js + static files).
      // API_ORIGIN must be set at BUILD time: Next bakes rewrites into the build. NEXT_PUBLIC_MOCK=0 so a
      // mock setting in your shell can't turn this into a mock test.
      // 生产构建，按 web/Dockerfile 的方式运行（standalone 的 server.js 加静态文件）。API_ORIGIN 必须在构建时设置：
      // Next 会把 rewrites 写死进构建产物。NEXT_PUBLIC_MOCK=0，免得你 shell 里的 mock 设置把它变成 mock 测试。
      name: "web",
      command:
        "pnpm build && cp -R .next/static .next/standalone/.next/ && exec node .next/standalone/server.js",
      url: `http://127.0.0.1:${WEB_PORT}/trade`,
      env: {
        API_ORIGIN: `http://127.0.0.1:${API_PORT}`,
        NEXT_PUBLIC_MOCK: "0",
        PORT: String(WEB_PORT),
        HOSTNAME: "127.0.0.1",
      },
      reuseExistingServer: false,
      timeout: 300_000,
    },
  ],
});
