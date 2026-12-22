import { ApiError } from "@/lib/api";

/**
 * Friendlier words for codes where the server's message alone doesn't tell a person what to do.
 * RATE_LIMITED (429): the user clicked faster than the per-user order limit (or registered too often from
 * one address); nothing happened on the server, so waiting a moment and trying again is the whole fix.
 * 有些错误码只看服务端消息不知道该怎么办，这里换成更友好的话。RATE_LIMITED（429）：点得比每个用户的下单限额还快
 * （或同一地址注册太频繁）；服务端什么都没做，稍等一下再试就行。
 */
const FRIENDLY: Record<string, string> = {
  RATE_LIMITED: "Too many requests — wait a moment 请求太频繁，请稍等片刻",
};

/**
 * One line for an inline error: "INSUFFICIENT_FUNDS: not enough available balance (req 7f3…)".
 * The code comes first because it is what you grep for; request_id finds the server log line.
 * 行内错误的一行文字：错误码在前（方便搜索），request_id 用来查服务端日志。
 */
export function errorText(e: unknown): string {
  if (e instanceof ApiError) {
    const message = FRIENDLY[e.code] ?? e.message;
    return `${e.code}: ${message}${e.requestId ? ` (req ${e.requestId})` : ""}`;
  }
  return e instanceof Error ? `NETWORK: ${e.message}` : String(e);
}
