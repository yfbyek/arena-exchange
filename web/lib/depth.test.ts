// Unit tests for lib/depth.ts: cumulative depth bars. lib/depth.ts 的单元测试：累计深度条。
import { describe, expect, it } from "vitest";
import { bookDepth } from "./depth";

describe("bookDepth", () => {
  it("accumulates from the best price outward and scales by the larger side", () => {
    const d = bookDepth({
      bids: [["100.00", "1.0000"], ["99.00", "1.0000"]], // cumulative 1, 2
      asks: [["101.00", "4.0000"]], // cumulative 4 = the max
    });
    expect(d.bids.map((r) => r.pct)).toEqual([25, 50]);
    expect(d.asks.map((r) => r.pct)).toEqual([100]);
  });

  it("keeps the API's strings and order untouched", () => {
    const d = bookDepth({ bids: [["49,000.00", "0.5000"]], asks: [] });
    expect(d.bids[0]).toMatchObject({ price: "49,000.00", qty: "0.5000" });
  });

  it("gives 100% to the last level of the deeper side", () => {
    const d = bookDepth({
      bids: [["1.00", "0.0001"], ["0.99", "0.0002"], ["0.98", "0.0003"]],
      asks: [["1.01", "0.0003"]],
    });
    expect(d.bids.map((r) => r.pct)).toEqual([16.66, 50, 100]); // 1/6, 3/6, 6/6 truncated to 2 dp
    expect(d.asks[0].pct).toBe(50);
  });

  it("returns zero widths for an empty or all-zero book", () => {
    expect(bookDepth({ bids: [], asks: [] })).toEqual({ bids: [], asks: [] });
    expect(bookDepth({ bids: [["1.00", "0.0000"]], asks: [] }).bids[0].pct).toBe(0);
  });

  it("treats an unparsable qty as zero instead of throwing", () => {
    const d = bookDepth({ bids: [["1.00", "oops"], ["0.99", "1.0000"]], asks: [] });
    expect(d.bids.map((r) => r.pct)).toEqual([0, 100]);
  });

  it("stays exact with quantities far above 2^53 sat", () => {
    // 1e9 BTC per level is absurd for the exchange, but shows the BigInt path has no float error.
    // 每档 10 亿 BTC 对交易所来说不现实，但能说明 BigInt 计算没有浮点误差。
    const big = "1000000000.00000000";
    const d = bookDepth({ bids: [["1.00", big], ["0.99", big], ["0.98", big]], asks: [] });
    expect(d.bids.map((r) => r.pct)).toEqual([33.33, 66.66, 100]);
  });
});
