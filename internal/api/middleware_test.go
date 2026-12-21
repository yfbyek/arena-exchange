package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/auth"
	"github.com/yfbyek/arena-exchange/internal/ledger"
	"github.com/yfbyek/arena-exchange/internal/testdb"
)

// captureLog points slog.Default at a buffer for the rest of the test. captureLog 让 slog.Default 在本测试里写到缓冲区。
func captureLog(t *testing.T) func() string {
	t.Helper()
	var mu sync.Mutex
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// decodeError parses the TECH-SPEC §7 error body. decodeError 解析 §7 的错误格式。
func decodeError(t *testing.T, body []byte) errorDetail {
	t.Helper()
	var e errorBody
	require.NoError(t, json.Unmarshal(body, &e), string(body))
	return e.Error
}

// The access log has method, path, status and request_id, but never the API key, the admin key or the body.
// 访问日志有方法、路径、状态码和 request_id，但绝不出现 API key、admin key 或请求体。
func TestAccessLogRedactsKeys(t *testing.T) {
	logs := captureLog(t)
	h := server.New()
	h.Use(RequestID(), AccessLog())
	h.POST("/v1/auth/register", func(ctx context.Context, c *app.RequestContext) {
		c.JSON(201, map[string]string{"api_key": "ak_returned_secret"})
	})

	body := `{"email":"body-secret@x.io"}`
	w := ut.PerformRequest(h.Engine, "POST", "/v1/auth/register", &ut.Body{Body: strings.NewReader(body), Len: len(body)},
		ut.Header{Key: "Content-Type", Value: "application/json"},
		ut.Header{Key: "X-API-Key", Value: "ak_secret"},
		ut.Header{Key: "x-admin-key", Value: "admin_secret"})
	require.Equal(t, 201, w.Code)
	reqID := w.Header().Get("X-Request-Id")
	require.Len(t, reqID, 26)

	out := logs()
	require.Contains(t, out, "method=POST")
	require.Contains(t, out, "path=/v1/auth/register")
	require.Contains(t, out, "status=201")
	require.Contains(t, out, "request_id="+reqID)
	require.Contains(t, out, "[REDACTED]")
	for _, secret := range []string{"ak_secret", "admin_secret", "body-secret", "ak_returned_secret"} {
		require.NotContains(t, out, secret)
	}
}

// writeError always produces {"error":{"code","message","request_id"}} and stops the chain.
// writeError 总是输出 §7 的错误格式，并且停止后面的处理链。
func TestWriteErrorFormat(t *testing.T) {
	h := server.New()
	h.Use(RequestID())
	reached := false
	h.GET("/x", func(ctx context.Context, c *app.RequestContext) {
		writeError(c, 409, "EMAIL_TAKEN", "email already registered")
	}, func(ctx context.Context, c *app.RequestContext) { reached = true })

	w := ut.PerformRequest(h.Engine, "GET", "/x", nil)
	require.Equal(t, 409, w.Code)
	e := decodeError(t, w.Body.Bytes())
	require.Equal(t, "EMAIL_TAKEN", e.Code)
	require.Equal(t, "email already registered", e.Message)
	require.Equal(t, w.Header().Get("X-Request-Id"), e.RequestID)
	require.False(t, reached)
}

// RequireUser: missing or wrong key → 401 UNAUTHORIZED; good key → user_id set for the handler.
// RequireUser：缺密钥或密钥错 → 401；密钥对 → 处理函数能拿到 user_id。
func TestRequireUser(t *testing.T) {
	db := testdb.Open(t)
	uid, key, err := auth.Register(context.Background(), db, ledger.New(db), "mw@test.io")
	require.NoError(t, err)

	h := server.New()
	h.Use(RequestID())
	h.GET("/me", RequireUser(db), func(ctx context.Context, c *app.RequestContext) {
		c.JSON(200, map[string]int64{"user_id": c.GetInt64(ctxUserID)})
	})

	for _, hdr := range [][]ut.Header{nil, {{Key: "X-API-Key", Value: "ak_wrong"}}} {
		w := ut.PerformRequest(h.Engine, "GET", "/me", nil, hdr...)
		require.Equal(t, 401, w.Code)
		require.Equal(t, "UNAUTHORIZED", decodeError(t, w.Body.Bytes()).Code)
	}
	w := ut.PerformRequest(h.Engine, "GET", "/me", nil, ut.Header{Key: "X-API-Key", Value: key})
	require.Equal(t, 200, w.Code)
	var got map[string]int64
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Equal(t, uid, got["user_id"])
}

// RequireAdmin: wrong/missing key → 401; an empty configured key never matches (admin disabled).
// RequireAdmin：密钥错或缺失 → 401；配置的密钥为空时谁都进不去（相当于关闭管理接口）。
func TestRequireAdmin(t *testing.T) {
	ok := func(ctx context.Context, c *app.RequestContext) { c.JSON(200, map[string]bool{"ok": true}) }
	h := server.New()
	h.GET("/admin", RequireAdmin("s3cret"), ok)
	h.GET("/off", RequireAdmin(""), ok)

	require.Equal(t, 401, ut.PerformRequest(h.Engine, "GET", "/admin", nil).Code)
	require.Equal(t, 401, ut.PerformRequest(h.Engine, "GET", "/admin", nil, ut.Header{Key: "X-Admin-Key", Value: "nope"}).Code)
	require.Equal(t, 200, ut.PerformRequest(h.Engine, "GET", "/admin", nil, ut.Header{Key: "X-Admin-Key", Value: "s3cret"}).Code)
	require.Equal(t, 401, ut.PerformRequest(h.Engine, "GET", "/off", nil, ut.Header{Key: "X-Admin-Key", Value: ""}).Code)
}
