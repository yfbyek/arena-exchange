// Unit tests for lib/validate.ts: the form's tick/lot/max rules and the insufficient-funds warning.
// lib/validate.ts 的单元测试：表单的档位、手数、上限规则和余额不足警告。
import { describe, expect, it } from "vitest";
import type { Balance } from "./types";
import { fundsWarning, validateOrder } from "./validate";

describe("validateOrder", () => {
  it("accepts valid price and qty", () => {
    expect(validateOrder("50000.00", "0.0100")).toEqual({});
    expect(validateOrder("50000", "1")).toEqual({}); // fewer decimals are fine 小数位少没关系
    expect(validateOrder(" 0.01 ", "0.0001")).toEqual({}); // trimmed 会去掉首尾空格
  });

  it("accepts the exact maximums", () => {
    expect(validateOrder("1000000.00", "100.0000")).toEqual({});
  });

  it("requires both fields", () => {
    expect(validateOrder("", "  ")).toEqual({ price: "Required", qty: "Required" });
  });

  it("rejects negative, exponent, comma and other non-decimal input", () => {
    for (const bad of ["-1", "1e5", "50,000", "abc", ".5", "5."]) {
      expect(validateOrder(bad, "1").price, bad).toBe("Use digits and one dot, e.g. 50000.00");
    }
  });

  it("rejects zero", () => {
    expect(validateOrder("0.00", "0")).toEqual({ price: "Must be greater than 0", qty: "Must be greater than 0" });
  });

  it("rejects values off the tick (0.01) and lot (0.0001)", () => {
    expect(validateOrder("50000.005", "0.0100").price).toBe("Must be a multiple of 0.01");
    expect(validateOrder("50000.00", "0.00015").qty).toBe("Must be a multiple of 0.0001");
    // More decimals than the asset has at all. 小数位比资产精度还多。
    expect(validateOrder("1.0000001", "0.000000001")).toEqual({
      price: "Must be a multiple of 0.01",
      qty: "Must be a multiple of 0.0001",
    });
  });

  it("rejects values above the maximum", () => {
    expect(validateOrder("1000000.01", "1").price).toBe("Must be at most 1,000,000");
    expect(validateOrder("1", "100.0001").qty).toBe("Must be at most 100");
  });

  it("handles huge numbers without losing digits", () => {
    expect(validateOrder("99999999999999999999.00", "1").price).toBe("Must be at most 1,000,000");
  });
});

describe("fundsWarning", () => {
  const balances: Balance[] = [
    { asset: "USDT", available: "500.000000", held: "0.000000" },
    { asset: "BTC", available: "0.01000000", held: "0.00000000" },
  ];

  it("is null when the hold fits exactly", () => {
    expect(fundsWarning("buy", "50000.00", "0.0100", balances)).toBeNull(); // 500 = 500
    expect(fundsWarning("sell", "50000.00", "0.0100", balances)).toBeNull();
  });

  it("warns when a buy needs more USDT than available", () => {
    expect(fundsWarning("buy", "50000.01", "0.0100", balances)).toBe(
      "Not enough USDT: this order holds 500.00, available 500.00.",
    );
    expect(fundsWarning("buy", "60000.00", "0.0100", balances)).toBe(
      "Not enough USDT: this order holds 600.00, available 500.00.",
    );
  });

  it("warns when a sell needs more BTC than available", () => {
    expect(fundsWarning("sell", "1.00", "0.0101", balances)).toBe(
      "Not enough BTC: this order holds 0.0101, available 0.0100.",
    );
  });

  it("stays quiet when inputs are invalid or balances are unknown", () => {
    expect(fundsWarning("buy", "abc", "0.0100", balances)).toBeNull();
    expect(fundsWarning("buy", "60000.00", "0.0100", undefined)).toBeNull();
    expect(fundsWarning("buy", "60000.00", "0.0100", [])).toBeNull();
  });
});
