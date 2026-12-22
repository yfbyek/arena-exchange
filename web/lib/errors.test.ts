// Unit tests for how the page treats API errors: which ones are retried automatically, and the inline text.
// A 429 RATE_LIMITED must never be retried by TanStack Query (it would only add load and be refused again);
// the user waits and clicks again, and that click may even reuse the key (the server never stored it).
// 页面怎么处理接口错误的单元测试：哪些会自动重试，以及行内文字。429 RATE_LIMITED 绝不能被 TanStack Query 自动重试
// （只会加重负载、再被拒一次）；用户稍等再点就行。
import { describe, expect, it } from "vitest";
import { errorText } from "@/components/errorText";
import { ApiError, retryPlaceOrder, retryTransient } from "./api";

const rateLimited = new ApiError(429, "RATE_LIMITED", "too many requests, retry after 1 s", "REQ1");

describe("retry policies", () => {
  it("never retries a 429", () => {
    expect(retryTransient(0, rateLimited)).toBe(false);
    expect(retryPlaceOrder(0, rateLimited)).toBe(false);
  });

  it("still retries network errors and 5xx (except BUSY for orders)", () => {
    expect(retryTransient(0, new TypeError("fetch failed"))).toBe(true);
    expect(retryTransient(0, new ApiError(504, "TIMEOUT", "late"))).toBe(true);
    expect(retryPlaceOrder(0, new ApiError(503, "BUSY", "busy"))).toBe(false);
  });
});

describe("errorText", () => {
  it("explains RATE_LIMITED in plain words, keeping code and request id", () => {
    expect(errorText(rateLimited)).toBe("RATE_LIMITED: Too many requests — wait a moment 请求太频繁，请稍等片刻 (req REQ1)");
  });

  it("uses the server's message for other codes", () => {
    expect(errorText(new ApiError(422, "INSUFFICIENT_FUNDS", "not enough available balance"))).toBe(
      "INSUFFICIENT_FUNDS: not enough available balance",
    );
  });
});
