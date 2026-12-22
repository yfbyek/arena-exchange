// Unit tests for lib/ticks.ts: up/down colours of the public trade feed. lib/ticks.ts 的单元测试：成交流的涨跌颜色。
import { describe, expect, it } from "vitest";
import { tickDirections } from "./ticks";

const p = (...prices: string[]) => prices.map((price) => ({ price }));

describe("tickDirections (input newest first)", () => {
  it("compares each trade with the one before it in time", () => {
    // Oldest → newest: 100, 101, 99. Newest first: 99 (down), 101 (up), 100 (flat).
    expect(tickDirections(p("99.00", "101.00", "100.00"))).toEqual(["down", "up", "flat"]);
  });

  it("keeps the previous colour on an unchanged price (zero tick)", () => {
    expect(tickDirections(p("3.00", "3.00", "2.00", "1.00"))).toEqual(["up", "up", "up", "flat"]);
    expect(tickDirections(p("1.00", "1.00", "2.00"))).toEqual(["down", "down", "flat"]);
  });

  it("compares as numbers, not as text", () => {
    // As strings "9.00" > "10.00"; as amounts it is lower. 按字符串比 "9.00" 更大，按金额比它更小。
    expect(tickDirections(p("9.00", "10.00"))).toEqual(["down", "flat"]);
    expect(tickDirections(p("100000.00", "99999.99"))).toEqual(["up", "flat"]);
  });

  it("handles empty and single lists", () => {
    expect(tickDirections([])).toEqual([]);
    expect(tickDirections(p("5.00"))).toEqual(["flat"]);
  });

  it("treats invalid prices as flat", () => {
    expect(tickDirections(p("abc", "1.00"))).toEqual(["flat", "flat"]);
    expect(tickDirections(p("2.00", "-1"))).toEqual(["flat", "flat"]);
  });
});
