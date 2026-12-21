import { ApiError } from "@/lib/api";

/**
 * One line for an inline error: "INSUFFICIENT_FUNDS: not enough available balance (req 7f3…)".
 * The code comes first because it is what you grep for; request_id finds the server log line.
 * 行内错误的一行文字：错误码在前（方便搜索），request_id 用来查服务端日志。
 */
export function errorText(e: unknown): string {
  if (e instanceof ApiError) return `${e.code}: ${e.message}${e.requestId ? ` (req ${e.requestId})` : ""}`;
  return e instanceof Error ? `NETWORK: ${e.message}` : String(e);
}
