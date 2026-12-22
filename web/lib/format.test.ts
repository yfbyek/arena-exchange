// Unit tests for lib/format.ts: display formatting is string work, so every case is a plain input → output.
// lib/format.ts 的单元测试：显示格式化是纯字符串操作，每个用例都是简单的输入 → 输出。
import { describe, expect, it } from "vitest";
import { fmtPrice, fmtQty, formatDecimal, previewTotal, toUnits } from "./format";

describe("formatDecimal", () => {
  it("adds thousands separators and pads to dp", () => {
    expect(formatDecimal("9500.000000", 2)).toBe("9,500.00");
    expect(formatDecimal("0.5", 4)).toBe("0.5000");
    expect(formatDecimal("1234567", 2)).toBe("1,234,567.00");
  });

  it("truncates, never rounds (display only)", () => {
    // 0.999999 would round to 1.00; we show what you have, not more. 四舍五入会变成 1.00，这里只截断。
    expect(formatDecimal("0.999999", 2)).toBe("0.99");
    expect(formatDecimal("49999.995", 2)).toBe("49,999.99");
  });

  it("keeps big values exact because it never calls Number()", () => {
    // Above 2^53 a float would change the digits. 超过 2^53 浮点数会改掉数字。
    expect(formatDecimal("12345678901234567890.123456", 6)).toBe("12,345,678,901,234,567,890.123456");
    expect(formatDecimal("9007199254740993", 0)).toBe("9,007,199,254,740,993");
  });

  it("dp 0 drops the fraction", () => {
    expect(formatDecimal("1000.99", 0)).toBe("1,000");
  });

  it("does not crash on a sign or garbage (it formats, it does not validate)", () => {
    // The API never sends these; documenting today's behaviour so a change is noticed.
    // 接口不会发这些；这里记录现在的行为，以后行为变了能发现。
    expect(formatDecimal("-1234.5", 2)).toBe("-1,234.50");
    expect(formatDecimal("", 2)).toBe(".00");
  });
});

describe("fmtPrice / fmtQty", () => {
  it("use tick (2) and lot (4) precision", () => {
    expect(fmtPrice("50010.000000")).toBe("50,010.00");
    expect(fmtQty("0.12345678")).toBe("0.1234");
  });
});

describe("toUnits", () => {
  it("scales a decimal string to an integer of smallest units", () => {
    expect(toUnits("12.5", 6)).toBe(BigInt(12_500_000));
    expect(toUnits("0.0001", 8)).toBe(BigInt(10_000));
    expect(toUnits("1000000", 6)).toBe(BigInt("1000000000000"));
  });

  it("returns null for anything that is not a plain decimal", () => {
    for (const bad of ["", "-1", "+1", "1e5", "1,000", ".5", "5.", "abc", " 1"]) {
      expect(toUnits(bad, 6), bad).toBeNull();
    }
  });

  it("returns null when there are more decimals than the scale", () => {
    expect(toUnits("1.0000001", 6)).toBeNull();
  });
});

describe("previewTotal", () => {
  it("is ticks × lots, exact", () => {
    expect(previewTotal("50000.00", "0.0100")).toBe("500.000000");
    // A float would say 0.30000000000000004 for 0.1 + 0.2-like cases; BigInt is exact.
    // 浮点数会算出 0.30000000000000004 这类结果；BigInt 是精确的。
    expect(previewTotal("0.10", "3.0000")).toBe("0.300000");
  });

  it("handles the largest order without overflow", () => {
    // 1,000,000 × 100 = 100,000,000 USDT: far beyond 2^53 micro-USDT, still exact.
    // 1,000,000 × 100 = 1 亿 USDT：换成 micro-USDT 远超 2^53，仍然精确。
    expect(previewTotal("1000000.00", "100.0000")).toBe("100000000.000000");
  });

  it("pads tiny results", () => {
    expect(previewTotal("0.01", "0.0001")).toBe("0.000001");
  });

  it("shows — for invalid input", () => {
    expect(previewTotal("abc", "1")).toBe("—");
    expect(previewTotal("-5", "1")).toBe("—");
    expect(previewTotal("50000", "")).toBe("—");
  });
});
