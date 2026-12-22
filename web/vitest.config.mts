import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";

/**
 * Vitest runs the unit tests in lib/ (pure functions, so plain Node, no browser or jsdom needed).
 * e2e/ holds Playwright tests, which Vitest must not pick up. "@/…" maps to this folder, like tsconfig.
 * Vitest 跑 lib/ 下的单元测试（纯函数，用普通 Node 就行，不需要浏览器或 jsdom）。e2e/ 里是 Playwright 测试，
 * Vitest 不能把它们也当成自己的。"@/…" 指向本目录，和 tsconfig 一样。
 */
export default defineConfig({
  resolve: { alias: { "@": fileURLToPath(new URL(".", import.meta.url)) } },
  test: {
    include: ["lib/**/*.test.ts"],
    environment: "node",
  },
});
