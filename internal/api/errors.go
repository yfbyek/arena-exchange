package api

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/yfbyek/arena-exchange/internal/auth"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/pkg/money"
)

// Keys for per-request values stored with c.Set (like Express res.locals).
// 用 c.Set 存放的请求级数据的键（类似 Express 的 res.locals）。
const (
	ctxRequestID = "request_id"
	ctxUserID    = "user_id"
)

// errBusy and errTimeout are the API's own failure modes when talking to the engine (TECH-SPEC §8).
// errBusy 和 errTimeout 是接口和引擎通信时自己的失败情况（技术方案 §8）。
var (
	errBusy    = errors.New("engine busy, retry later")
	errTimeout = errors.New("engine did not answer in time")
)

// errorBody is the one error shape of TECH-SPEC §7: {"error":{"code","message","request_id"}}.
// The json tags give the JSON names; Go never renames fields by itself.
// errorBody 是技术方案 §7 唯一的错误格式。json 标签决定 JSON 里的名字，Go 不会自动改名。
type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

// writeError sends an error in the §7 format and aborts the handler chain. Callers must still `return`
// right after: Abort stops the NEXT handlers, not the current function.
// writeError 按 §7 格式返回错误并中止处理链。调用后还要立刻 return：Abort 只停后面的处理函数，不会退出当前函数。
func writeError(c *app.RequestContext, httpStatus int, code, msg string) {
	c.AbortWithStatusJSON(httpStatus, errorBody{Error: errorDetail{
		Code: code, Message: msg, RequestID: c.GetString(ctxRequestID),
	}})
}

// errorMap lists every domain error the API knows, with its HTTP status and §7 code. One table instead
// of scattered if-statements, so reviewing "which error gives which code" is one glance.
// errorMap 列出接口认识的所有业务错误及其状态码和 §7 错误码。集中成一张表，一眼就能核对。
var errorMap = []struct {
	err    error
	status int
	code   string
}{
	{money.ErrInvalidNumber, http.StatusBadRequest, "INVALID_REQUEST"},
	{money.ErrTooManyDecimals, http.StatusBadRequest, "INVALID_REQUEST"},
	{money.ErrInvalidTick, http.StatusBadRequest, "INVALID_TICK"},
	{money.ErrInvalidLot, http.StatusBadRequest, "INVALID_LOT"},
	{money.ErrOutOfBounds, http.StatusBadRequest, "OUT_OF_BOUNDS"},
	{auth.ErrInvalidKey, http.StatusUnauthorized, "UNAUTHORIZED"},
	{ledger.ErrOrderNotFound, http.StatusNotFound, "ORDER_NOT_FOUND"},
	{auth.ErrEmailTaken, http.StatusConflict, "EMAIL_TAKEN"},
	{ledger.ErrFaucetClaimed, http.StatusConflict, "FAUCET_ALREADY_CLAIMED"},
	{ledger.ErrOrderNotOpen, http.StatusConflict, "ORDER_NOT_OPEN"},
	{ledger.ErrInvalidOrder, http.StatusBadRequest, "INVALID_REQUEST"}, // ledger's own re-check 账本自己的二次校验
	{ledger.ErrClientOrderIDTaken, http.StatusConflict, "CLIENT_ORDER_ID_TAKEN"},
	{ledger.ErrInsufficientFunds, http.StatusUnprocessableEntity, "INSUFFICIENT_FUNDS"},
	{errBusy, http.StatusServiceUnavailable, "BUSY"},
	{errTimeout, http.StatusGatewayTimeout, "TIMEOUT"},
}

// messages are the human texts for errors whose Error() is just the code. messages 是错误文字就是错误码时用的说明。
var messages = map[string]string{
	"ORDER_NOT_FOUND":        "order not found",
	"EMAIL_TAKEN":            "email already registered",
	"FAUCET_ALREADY_CLAIMED": "faucet already claimed today (UTC)",
	"ORDER_NOT_OPEN":         "order is not open",
	"CLIENT_ORDER_ID_TAKEN":  "client_order_id already used by another of your orders",
	"INSUFFICIENT_FUNDS":     "not enough available balance",
	"UNAUTHORIZED":           "invalid API key",
}

// writeErr maps err with errors.Is (which also sees through fmt.Errorf("%w") wrapping) and writes it.
// Unknown errors become 500 INTERNAL: the real error is logged with the request_id, the client only
// gets a generic message, so SQL details never leak.
// writeErr 用 errors.Is（能看穿 %w 包装）映射错误并返回。不认识的错误一律 500 INTERNAL：真实错误带 request_id 写日志，
// 客户端只拿到通用消息，SQL 细节不会外泄。
func writeErr(c *app.RequestContext, err error) {
	for _, m := range errorMap {
		if errors.Is(err, m.err) {
			msg := messages[m.code]
			if msg == "" {
				msg = m.err.Error()
			}
			writeError(c, m.status, m.code, msg)
			return
		}
	}
	slog.Error("internal error", "request_id", c.GetString(ctxRequestID), "path", string(c.Path()), "err", err)
	writeError(c, http.StatusInternalServerError, "INTERNAL", "internal error")
}
