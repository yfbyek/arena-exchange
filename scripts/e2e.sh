#!/bin/sh
# End-to-end check of the whole exchange (TECH-SPEC §12), POSIX sh + curl only (no jq).
# It builds cmd/exchange, starts its OWN server on E2E_PORT (default 18080, so it never collides with
# `make run` on :8080), and stops only that process. Exits non-zero on the first failed check.
#   1. register A and B → faucet both → B sells 0.1 @ 49000 → A buys 0.1 @ 50000
#   2. poll until A has 1.1 BTC; check both users' balances, B's fee, the replay, recon ok
#   3. restart: A rests a buy, server is stopped (SIGTERM) and started again, the book still has it
# Needs MySQL up with the schema applied (make up && make migrate) and an EMPTY book in DB_DSN's database
# (to reset only `arena`: DROP + CREATE it and apply migrations/001_init.sql; `make migrate` resets both DBs).
#
# 整个交易所的端到端检查（技术方案 §12），只用 POSIX sh 和 curl（不用 jq）。
# 它编译 cmd/exchange，在 E2E_PORT（默认 18080，不和 make run 的 :8080 冲突）上启动**自己的**服务，最后只停这个进程。
# 任何一项检查失败就以非零退出。步骤见上。需要 MySQL 已启动并建好表，且 DB_DSN 所指库的订单簿为空。
set -u

ROOT=$(cd "$(dirname "$0")/.." && pwd)
PORT=${E2E_PORT:-18080}
BASE="http://127.0.0.1:$PORT/v1"
ADMIN_KEY=${ADMIN_KEY:-e2e-admin-key}
HTTP_ADDR="127.0.0.1:$PORT" # loopback only, like the default 和默认值一样只绑本机
export ADMIN_KEY HTTP_ADDR # DB_DSN is passed through as is (default: the arena DB) DB_DSN 原样传下去

TMP=$(mktemp -d)
BIN="$TMP/exchange"
LOG="$TMP/server.log"
PID=""
CODE=""
BODY=""

# stop_server sends SIGTERM (graceful shutdown) to the server we started, and waits for it to exit.
# stop_server 给我们启动的服务发 SIGTERM（优雅关闭）并等它退出。
stop_server() {
  if [ -n "$PID" ]; then
    kill -TERM "$PID" 2>/dev/null
    wait "$PID" 2>/dev/null
    PID=""
  fi
}
cleanup() {
  stop_server
  rm -rf "$TMP"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

fail() {
  echo "FAIL: $*" >&2
  if [ -f "$LOG" ]; then
    echo "--- last server log lines ---" >&2
    tail -n 20 "$LOG" >&2
  fi
  exit 1
}
ok() { echo "ok   $*"; }

# start_server starts the binary in the background and waits until /v1/docs answers.
# start_server 在后台启动二进制，等到 /v1/docs 能访问。
start_server() {
  "$BIN" >>"$LOG" 2>&1 &
  PID=$!
  i=0
  until curl -s -o /dev/null "$BASE/docs"; do
    kill -0 "$PID" 2>/dev/null || { PID=""; fail "server exited during startup"; }
    i=$((i + 1))
    [ "$i" -le 100 ] || fail "server did not answer within 10s"
    sleep 0.1
  done
}

# req METHOD PATH [curl args…] sets CODE (HTTP status) and BODY. req 设置 CODE（状态码）和 BODY。
req() {
  method=$1
  path=$2
  shift 2
  CODE=$(curl -s -o "$TMP/body" -w '%{http_code}' -X "$method" "$@" "$BASE$path") || CODE="curl-error"
  BODY=$(cat "$TMP/body" 2>/dev/null)
}
# post_json KEY PATH JSON [IDEMPOTENCY-KEY]. post_json 发 JSON 请求。
post_json() {
  if [ -n "${4:-}" ]; then
    req POST "$2" -H "X-API-Key: $1" -H 'Content-Type: application/json' -H "Idempotency-Key: $4" -d "$3"
  else
    req POST "$2" -H "X-API-Key: $1" -H 'Content-Type: application/json' -d "$3"
  fi
}
expect_code() { [ "$CODE" = "$1" ] || fail "$2: want HTTP $1, got $CODE: $BODY"; }
# expect_body TEXT WHAT: BODY must contain TEXT literally. expect_body：BODY 必须原样包含 TEXT。
expect_body() {
  case $BODY in
    *"$1"*) ;;
    *) fail "$2: body does not contain $1: $BODY" ;;
  esac
}
# field NAME prints the string value of "NAME":"…" in BODY. field 取出 BODY 里 "NAME":"…" 的值。
field() { printf '%s' "$BODY" | sed -n "s/.*\"$1\":\"\([^\"]*\)\".*/\1/p"; }

register() {
  req POST /auth/register -H 'Content-Type: application/json' -d "{\"email\":\"$1\"}"
  expect_code 201 "register $1"
  field api_key
}

echo "building exchange..."
(cd "$ROOT" && go build -o "$BIN" ./cmd/exchange) || fail "go build"
start_server
ok "server started on :$PORT (pid $PID)"

req GET /markets/BTC-USDT/book
expect_code 200 "book"
[ "$BODY" = '{"bids":[],"asks":[]}' ] ||
  fail "book is not empty at start ($BODY); reset the database: see the comment at the top of this script"

# ── 1. two users trade 两个用户成交 ──
STAMP="$(date +%s)-$$"
A=$(register "e2e-a-$STAMP@test.io") || exit 1
B=$(register "e2e-b-$STAMP@test.io") || exit 1
[ -n "$A" ] && [ -n "$B" ] || fail "register returned no api_key"
ok "registered A and B"

req GET /balances
expect_code 401 "balances without a key"

for K in "$A" "$B"; do
  req POST /faucet -H "X-API-Key: $K"
  expect_code 200 "faucet"
  expect_body '{"asset":"USDT","available":"10000.000000","held":"0.000000"}' "faucet"
done
ok "faucet credited both"

post_json "$B" /orders '{"side":"sell","price":"49000.00","qty":"0.1000"}' "e2e-sell-$STAMP"
expect_code 201 "B sells"
post_json "$A" /orders '{"side":"buy","price":"50000.00","qty":"0.1000"}' "e2e-buy-$STAMP"
expect_code 201 "A buys"
BUY_ID=$(field id)
ok "B sold 0.1 @ 49000, A bought 0.1 @ 50000"

# Same Idempotency-Key, different body → the original order, 200. 同一幂等键、不同请求体 → 原订单、200。
post_json "$A" /orders '{"side":"buy","price":"1.00","qty":"0.0001"}' "e2e-buy-$STAMP"
expect_code 200 "replay"
[ "$(field id)" = "$BUY_ID" ] || fail "replay returned another order: $BODY"
ok "replay returned the original order"

# ── 2. balances after settlement (settlement is async: poll) 结算后的余额（结算是异步的：轮询）──
i=0
while :; do
  req GET /balances -H "X-API-Key: $A"
  case $BODY in *'{"asset":"BTC","available":"1.10000000","held":"0.00000000"}'*) break ;; esac
  i=$((i + 1))
  [ "$i" -le 50 ] || fail "A never reached 1.1 BTC: $BODY"
  sleep 0.1
done
expect_body '{"asset":"USDT","available":"5100.000000","held":"0.000000"}' "A USDT (paid 4900, refund 100)"
ok "A has 1.1 BTC and 5100 USDT"

req GET /balances -H "X-API-Key: $B"
expect_body '{"asset":"USDT","available":"14895.100000","held":"0.000000"}' "B USDT (+4900 - fee 4.9)"
expect_body '{"asset":"BTC","available":"0.90000000","held":"0.00000000"}' "B BTC"
req GET /trades/mine -H "X-API-Key: $B"
expect_code 200 "trades/mine"
expect_body '"fee":"4.900000"' "B pays the fee"
ok "B has 0.9 BTC, 14895.1 USDT, fee 4.9"

req GET /admin/reconciliation -H "X-Admin-Key: $ADMIN_KEY"
expect_code 200 "recon"
[ "$BODY" = '{"ok":true,"mismatches":[]}' ] || fail "recon: $BODY"
ok "recon ok after trading"

# ── 3. restart recovery 重启恢复 ──
post_json "$A" /orders '{"side":"buy","price":"1000.00","qty":"0.0001"}' "e2e-rest-$STAMP"
expect_code 201 "A rests a buy"
REST_ID=$(field id)
req GET /markets/BTC-USDT/book
expect_body '"bids":[["1000.00","0.0001"]]' "book before restart"

stop_server
ok "server stopped (SIGTERM)"
start_server
ok "server started again (pid $PID)"

req GET /markets/BTC-USDT/book
expect_code 200 "book after restart"
expect_body '"bids":[["1000.00","0.0001"]]' "book after restart"
ok "resting order is back on the book after restart"

req DELETE "/orders/$REST_ID" -H "X-API-Key: $A"
expect_code 200 "cancel after restart"
expect_body '"status":"cancelled"' "cancel after restart"
req GET /markets/BTC-USDT/book
[ "$BODY" = '{"bids":[],"asks":[]}' ] || fail "book not empty after cancel: $BODY"
req GET /admin/reconciliation -H "X-Admin-Key: $ADMIN_KEY"
[ "$BODY" = '{"ok":true,"mismatches":[]}' ] || fail "recon after restart: $BODY"
ok "cancelled it, book empty, recon ok"

stop_server
echo "PASS: e2e"
