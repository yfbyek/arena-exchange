# 04 · HTTP with Hertz and SQL from Go · 用 Hertz 写接口、用 Go 写 SQL

> **Prereqs 前置：** chapter 01 (errors, pointers, `defer`), chapter 03 (`context.Context`), and your notes `go-for-nodejs-devs.md` (what Hertz and redact are; idempotency keys; row locks; double-entry). This chapter is the "how do I actually type it" layer, and ends with GUIDE Step 5 `PlaceHold` read line by line.
> 先读第 01 章（错误、指针、`defer`）、第 03 章（`context.Context`）和你的笔记（Hertz、脱敏、幂等键、行锁、复式记账）。本章讲「具体怎么写」，最后逐行读 GUIDE Step 5 的 `PlaceHold`。
>
> Versions on this machine: Go 1.26, Hertz v0.10.6, go-sql-driver/mysql v1.9.3, testify v1.12.1. Every Hertz and driver name below was checked against the module cache source. Hertz code is *illustrative* (the API lane writes the real one); stdlib-only parts marked *verified* were compiled and run.
> 本机版本如上。下面每个 Hertz 和驱动的 API 名字都对照过模块缓存里的源码。Hertz 代码是示意（真实代码由接口线写）；标 *verified* 的纯标准库部分编译运行过。

---

# Part A — Hertz 第一部分：Hertz

## 1. Express → Hertz in one screen 一屏看懂

**EN.** Same concepts, different spelling. `server.Default(...)` ≈ `express()` plus a panic-recovery middleware (Hertz adds `recovery.Recovery()` for you, so a panic in one handler becomes a 500 instead of killing the process). `h.Use` ≈ `app.use`. `h.Spin()` ≈ `app.listen`, but it also blocks until SIGINT/SIGTERM and then shuts down gracefully (chapter 03 §7 uses this).

**中文。** 概念一样，写法不同。`server.Default(...)` 约等于 `express()` 再加一个 panic 恢复中间件（Hertz 自动加 `recovery.Recovery()`，一个处理函数 panic 只会变成 500，不会让进程挂掉）。`h.Use` 对应 `app.use`。`h.Spin()` 对应 `app.listen`，但它会一直阻塞到收到 SIGINT/SIGTERM，然后优雅关闭（第 03 章第 7 节用到了）。

```js
// Express
const app = express();
app.use(requestId, accessLog);
app.get("/v1/balances", auth, (req, res) => res.status(200).json(rows));
app.listen(8080);
```
```go
// Hertz (illustrative)
import (
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/app/server"
)

h := server.Default(server.WithHostPorts(":8080"))
h.Use(requestID(), accessLog())
h.GET("/v1/balances", auth(users), func(ctx context.Context, c *app.RequestContext) {
	c.JSON(200, rows)
})
h.Spin()
```

## 2. The handler signature: two "contexts" 处理函数签名：两个 context

**EN.** Every Hertz handler and middleware has the type `app.HandlerFunc = func(ctx context.Context, c *app.RequestContext)`. Two different things:
- `ctx context.Context` — the Go cancellation context (chapter 03 §5). Pass it to every DB call and engine wait, so a client that disconnects stops its work.
- `c *app.RequestContext` — `req` and `res` merged into one object: read headers, params, body; write status and JSON; store per-request values (`c.Set` / `c.Get`, like `res.locals`).
Hertz reuses `RequestContext` objects from a pool, so never keep `c` after the handler returns or hand it to another goroutine (use `c.Copy()` if you really must).

**中文。** 每个 Hertz 处理函数和中间件的类型都是 `app.HandlerFunc = func(ctx context.Context, c *app.RequestContext)`。这是两样不同的东西：
- `ctx context.Context`：Go 的取消上下文（第 03 章第 5 节）。传给每次数据库调用和引擎等待，客户端断开时工作也会停。
- `c *app.RequestContext`：把 `req` 和 `res` 合成一个对象：读请求头、路径参数、请求体；写状态码和 JSON；存请求级的值（`c.Set` / `c.Get`，像 `res.locals`）。
Hertz 会从对象池复用 `RequestContext`，所以处理函数返回后不要再持有 `c`，也不要把它交给别的 goroutine（真要用就 `c.Copy()`）。

| Express | Hertz `c.` | Returns 返回 |
|---|---|---|
| `req.params.id` | `c.Param("id")` (route `/orders/:id`) | `string` |
| `req.query.limit` | `c.Query("limit")`, `c.DefaultQuery("limit", "50")` | `string` |
| `req.get("X-API-Key")` | `c.GetHeader("X-API-Key")` | **`[]byte`** → `string(...)` |
| `req.body` + validation | `c.BindAndValidate(&req)` | `error` |
| `res.status(201).json(x)` | `c.JSON(201, x)` | — |
| `res.set(k, v)` | `c.Header(k, v)` | — |
| `res.locals.userId = 7` | `c.Set("user_id", int64(7))` / `c.GetInt64("user_id")` | — |

## 3. Routes and groups 路由和分组

**EN.** `h.Group("/v1", mw...)` ≈ `express.Router()` mounted at `/v1`; middlewares passed to the group run only for routes registered on that group. TECH-SPEC §7 needs auth on everything except register, book and docs, so we use one public group and one authed group. Passing `a.register` (a method) as a handler works because Go **method values** bind the receiver automatically, like `this.register.bind(this)`.

**中文。** `h.Group("/v1", mw...)` 约等于挂在 `/v1` 上的 `express.Router()`；传给分组的中间件只作用于这个分组里注册的路由。TECH-SPEC §7 要求除注册、订单簿、文档外都要鉴权，所以用一个公开分组和一个鉴权分组。把方法 `a.register` 直接当处理函数传进去是可以的，因为 Go 的**方法值**会自动绑定接收者，相当于 `this.register.bind(this)`。

```go
// illustrative — internal/api/routes.go
func NewServer(addr string, a *API) *server.Hertz {
	h := server.Default(server.WithHostPorts(addr))
	h.Use(requestID(), accessLog()) // every route, in this order (TECH-SPEC §7)

	v1 := h.Group("/v1")
	v1.POST("/auth/register", a.register) // public
	v1.GET("/markets/:pair/book", a.book) // public
	v1.GET("/docs", a.docs)               // public
	v1.GET("/admin/reconciliation", adminAuth(a.adminKey), a.recon)

	authed := v1.Group("", auth(a.users)) // X-API-Key required below
	authed.POST("/faucet", a.faucet)
	authed.GET("/balances", a.balances)
	authed.POST("/orders", a.placeOrder)
	authed.DELETE("/orders/:id", a.cancelOrder)
	authed.GET("/orders", a.listOrders)
	authed.GET("/trades/mine", a.myTrades)
	return h
}
```

## 4. Middleware: `c.Next` and `c.Abort` 中间件

**EN.** A Hertz middleware is a normal `HandlerFunc`. Calling `c.Next(ctx)` runs the rest of the chain *right there* and comes back, so code after it runs after the handler (like Koa's `await next()`, which is how an access log measures latency and sees the final status). **The big difference from Express:** in Express, *not* calling `next()` stops the chain. In Hertz, if a middleware returns without calling `Next`, the router still runs the next handler. To stop the chain you must call `c.Abort()` (or `c.AbortWithStatusJSON(...)`), and then `return`, because `Abort` does not exit your function.

**中文。** Hertz 中间件就是普通的 `HandlerFunc`。调用 `c.Next(ctx)` 会**就地**执行后面的整条链再回来，所以写在它后面的代码在处理函数之后执行（像 Koa 的 `await next()`，访问日志就靠这个测耗时、拿最终状态码）。**和 Express 最大的不同：** Express 里不调用 `next()` 链条就停了；Hertz 里中间件不调用 `Next` 直接返回，路由器**照样**会执行下一个处理函数。要停住链条必须调用 `c.Abort()`（或 `c.AbortWithStatusJSON(...)`），然后 `return`，因为 `Abort` 不会让你的函数退出。

```go
// illustrative — the three middlewares of TECH-SPEC §7
func requestID() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		id := rand.Text() // crypto/rand, 26 chars
		c.Set("request_id", id)
		c.Header("X-Request-Id", id)
		c.Next(ctx)
	}
}

func accessLog() app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		start := time.Now()
		c.Next(ctx) // handler runs here
		attrs := []any{"method", string(c.Method()), "path", string(c.Path()),
			"status", c.Response.StatusCode(), "ms", time.Since(start).Milliseconds(),
			"request_id", c.GetString("request_id")}
		c.Request.Header.VisitAll(func(k, v []byte) {
			attrs = append(attrs, string(k), redact(string(k), string(v)))
		})
		slog.Info("http", attrs...) // never log bodies; /auth/* returns a plaintext key
	}
}

func auth(users *Users) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		key := string(c.GetHeader("X-API-Key"))
		if key == "" {
			fail(c, 401, "UNAUTHORIZED", "missing X-API-Key")
			return // Abort was called inside fail; return so nothing below runs
		}
		userID, err := users.ByKeyHash(ctx, hashKey(key)) // only the sha256 is stored (PRD F1)
		if err != nil {
			fail(c, 401, "UNAUTHORIZED", "invalid X-API-Key")
			return
		}
		c.Set("user_id", userID)
		c.Next(ctx)
	}
}
```

```go
// verified (stdlib)
func hashKey(apiKey string) string {
	sum := sha256.Sum256([]byte(apiKey)) // [32]byte array
	return hex.EncodeToString(sum[:])    // 64 hex chars → api_keys.key_hash CHAR(64)
}

func redact(key, value string) string {
	switch http.CanonicalHeaderKey(key) { // "x-api-key" → "X-Api-Key"
	case "X-Api-Key", "X-Admin-Key":
		return "[REDACTED]"
	}
	return value
}
```

## 5. One error format 统一错误格式

**EN.** TECH-SPEC §7: every error is `{"error":{"code","message","request_id"}}`. Struct **tags** (`json:"code"`) are Go's way to say "this field is called `code` in JSON"; there's no automatic camelCase. Domain packages return sentinel errors; a single function maps them to status and code with `errors.Is` (chapter 01 §4). Unknown errors become `500 INTERNAL`: log the real error with the request ID, but send a generic message so SQL details never leak to clients.

**中文。** TECH-SPEC §7 规定所有错误都是 `{"error":{"code","message","request_id"}}`。结构体**标签**（`json:"code"`）是 Go 里声明「这个字段在 JSON 里叫 `code`」的方式，不会自动转驼峰。业务包返回哨兵错误，由一个函数用 `errors.Is` 统一映射成状态码和错误码（第 01 章第 4 节）。不认识的错误一律 `500 INTERNAL`：真实错误带 request ID 写日志，返回给客户端的只是通用消息，SQL 细节绝不外泄。

```go
// verified (stdlib part)
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}
type ErrorDetail struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

func toHTTP(err error) (int, string) {
	switch {
	case errors.Is(err, ledger.ErrInsufficientFunds):
		return http.StatusUnprocessableEntity, "INSUFFICIENT_FUNDS" // 422
	case errors.Is(err, money.ErrInvalidTick):
		return http.StatusBadRequest, "INVALID_TICK"
	case errors.Is(err, ledger.ErrOrderNotFound):
		return http.StatusNotFound, "ORDER_NOT_FOUND"
	// … one case per row of the TECH-SPEC §7 table
	default:
		return http.StatusInternalServerError, "INTERNAL"
	}
}
```
```go
// illustrative (Hertz part)
func fail(c *app.RequestContext, status int, code, msg string) {
	c.AbortWithStatusJSON(status, ErrorBody{Error: ErrorDetail{
		Code: code, Message: msg, RequestID: c.GetString("request_id")}})
}

func failErr(c *app.RequestContext, err error) {
	status, code := toHTTP(err)
	msg := code
	if status == 500 {
		slog.Error("internal", "request_id", c.GetString("request_id"), "err", err)
		msg = "internal error"
	}
	fail(c, status, code, msg)
}
```

## 6. Binding, validation and headers: `POST /v1/orders` 绑定、校验和请求头

**EN.** `c.BindAndValidate(&req)` ≈ `express.json()` + a zod schema in one call: it decodes the JSON body into the struct (field names from `json` tags; `,required` makes a missing field an error) and then runs `vd` tag expressions (Hertz's default validator in v0.10.6). Amounts arrive as **strings** (TECH-SPEC §2.4), so the struct fields are `string` and we convert with `money.Parse`. Headers come back as `[]byte`, so convert with `string(...)`. The idempotency key is namespaced with the user ID before it reaches the ledger (TECH-SPEC §3.5; see your notes on why).

**中文。** `c.BindAndValidate(&req)` 约等于把 `express.json()` 和一个 zod schema 合成一步：先把 JSON 请求体解码进结构体（字段名看 `json` 标签；`,required` 表示缺字段就报错），再执行 `vd` 标签里的校验表达式（v0.10.6 的默认校验器）。金额以**字符串**传入（TECH-SPEC §2.4），所以字段类型是 `string`，再用 `money.Parse` 转换。请求头读出来是 `[]byte`，要用 `string(...)` 转。幂等键在交给账本之前先加上用户 ID 前缀（TECH-SPEC §3.5，原因见你的笔记）。

```go
// illustrative — internal/api/orders.go
type placeOrderReq struct {
	Side          string `json:"side,required" vd:"$=='buy'||$=='sell'"`
	Price         string `json:"price,required"` // "50000.00"
	Qty           string `json:"qty,required"`   // "0.5000"
	ClientOrderID string `json:"client_order_id"`
}

func (a *API) placeOrder(ctx context.Context, c *app.RequestContext) {
	idem := string(c.GetHeader("Idempotency-Key"))
	if idem == "" {
		fail(c, 400, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header is required")
		return
	}
	var req placeOrderReq
	if err := c.BindAndValidate(&req); err != nil {
		fail(c, 400, "INVALID_REQUEST", err.Error())
		return
	}
	price, err := money.Parse(req.Price, 6)
	if err != nil {
		fail(c, 400, "INVALID_REQUEST", "price: "+err.Error())
		return
	}
	if err := money.ValidatePrice(price); err != nil {
		failErr(c, err) // INVALID_TICK or OUT_OF_BOUNDS
		return
	}
	// … same for qty (scale 8, ValidateQty)
	userID := c.GetInt64("user_id") // set by auth middleware
	key := fmt.Sprintf("order:%d:%s", userID, idem)
	order, created, err := a.ledger.PlaceOrder(ctx /* userID, side, price, qty, key … */)
	if err != nil {
		failErr(c, err)
		return
	}
	if created { // a repeat with the same key returns the original order, 200, and sends nothing
		// send PlaceCmd to the engine; if BUSY → ReleaseHold(reason "rejected") and return 503 (TECH-SPEC §8)
		c.JSON(201, toOrderJSON(order))
		return
	}
	c.JSON(200, toOrderJSON(order))
}
```

---

# Part B — `database/sql` 第二部分：database/sql

## 7. mysql2 / Prisma → `database/sql` 对照

**EN.** `database/sql` is a standard-library interface; `go-sql-driver/mysql` plugs MySQL into it. Compared with Node: it is closest to `mysql2/promise` with a pool (you write SQL, you get rows), not Prisma (no schema file, no generated client, no query builder). Results are read into variables with `Scan`, in column order, instead of becoming plain objects. Everything takes a `ctx`.

**中文。** `database/sql` 是标准库定义的接口，`go-sql-driver/mysql` 把 MySQL 接进来。和 Node 对比：它最像带连接池的 `mysql2/promise`（你写 SQL，拿到行），而不是 Prisma（没有 schema 文件、没有生成的客户端、没有查询构建器）。结果用 `Scan` 按列的顺序读进变量，不会变成普通对象。所有方法都带 `ctx`。

| mysql2 / Prisma | database/sql |
|---|---|
| `mysql.createPool({...})` | `sql.Open("mysql", dsn)` → `*sql.DB` (a pool) |
| `const [rows] = await pool.query(sql, [a])` | `rows, err := db.QueryContext(ctx, sql, a)` |
| `rows[0]` | `db.QueryRowContext(ctx, sql, a).Scan(&x, &y)` |
| `const [res] = await pool.execute(sql, [a])` | `res, err := db.ExecContext(ctx, sql, a)` |
| `res.affectedRows` / `res.insertId` | `res.RowsAffected()` / `res.LastInsertId()` |
| `conn.beginTransaction()` / `prisma.$transaction` | `tx, err := db.BeginTx(ctx, nil)` |
| `err.code === 'ER_DUP_ENTRY'` / Prisma `P2002` | `errors.As(err, &me) && me.Number == 1062` |

## 8. Opening the pool: DSN, port 3307, `parseTime` 打开连接池

**EN.** The driver registers itself in its `init()` function when imported. If a file only needs the registration, import it for side effects with `_` (like `import "dotenv/config"`). `sql.Open` does **not** connect; it validates the DSN and creates the pool. The first real connection happens on `PingContext` or the first query, so ping at startup to fail fast. DSN format: `user:pass@tcp(host:port)/db?params`. Ours uses host port **3307** (3306 is taken on this machine). `parseTime=true` makes `DATETIME(6)` columns scan into `time.Time` instead of `[]byte`; `loc` defaults to UTC. A `*sql.DB` is safe for concurrent use by all Hertz goroutines: create one in `main` and pass it down.

**中文。** 驱动在被 import 时通过自己的 `init()` 函数完成注册。如果某个文件只需要注册，用 `_` 做副作用导入（像 `import "dotenv/config"`）。`sql.Open` **不会**真的连接，只校验 DSN、创建连接池。第一次真正连接发生在 `PingContext` 或第一条查询，所以启动时 ping 一下，有问题立刻失败。DSN 格式：`用户:密码@tcp(主机:端口)/库名?参数`。我们用宿主机端口 **3307**（本机 3306 被占了）。`parseTime=true` 让 `DATETIME(6)` 列扫描成 `time.Time` 而不是 `[]byte`；`loc` 默认是 UTC。`*sql.DB` 可以被所有 Hertz goroutine 并发使用：在 `main` 里建一个往下传。

```go
// verified (compiles against stdlib; the driver import is illustrative)
import (
	"database/sql"
	_ "github.com/go-sql-driver/mysql" // registers driver "mysql"
)

// DB_DSN=root:root@tcp(127.0.0.1:3307)/arena?parseTime=true   (dev only; tests use /arena_test)
func Open(dsn string) (*sql.DB, error) {
	db, err := sql.Open("mysql", dsn) // no connection yet
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(50) // like mysql2 connectionLimit
	db.SetMaxIdleConns(50)
	db.SetConnMaxLifetime(5 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil { // first real connection
		db.Close()
		return nil, fmt.Errorf("ping mysql: %w", err)
	}
	return db, nil
}
```

## 9. Querying: `QueryRowContext`, `QueryContext`, `Scan` 查询

**EN.** One row: `QueryRowContext(...).Scan(&a, &b)`. `Scan` takes **pointers** (chapter 01 §7) because it writes into your variables. No row is the error `sql.ErrNoRows`, which you usually translate into a domain error. Many rows: `QueryContext` returns `*sql.Rows`; always `defer rows.Close()` (otherwise the connection never returns to the pool, a classic leak), loop with `rows.Next()`, and check `rows.Err()` after the loop, because a network error mid-stream just ends the loop.

**中文。** 单行：`QueryRowContext(...).Scan(&a, &b)`。`Scan` 接收**指针**（第 01 章第 7 节），因为它要往你的变量里写。查不到行时返回错误 `sql.ErrNoRows`，通常要转换成业务错误。多行：`QueryContext` 返回 `*sql.Rows`；一定要 `defer rows.Close()`（否则连接永远回不到池里，经典泄漏），用 `rows.Next()` 循环，循环结束后检查 `rows.Err()`，因为读到一半网络出错只会让循环提前结束。

```go
// verified (compiles)
func (l *Ledger) Balances(ctx context.Context, userID int64) ([]Balance, error) {
	rows, err := l.db.QueryContext(ctx,
		`SELECT a.asset, b.available, b.held
		   FROM accounts a JOIN balances b ON b.account_id = a.id
		  WHERE a.owner_type = 'user' AND a.owner_id = ?
		  ORDER BY a.asset`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() // returns the connection to the pool
	var out []Balance
	for rows.Next() {
		var b Balance
		if err := rows.Scan(&b.Asset, &b.Available, &b.Held); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err() // the error that ended the loop early, if any
}
```

## 10. Placeholders, never string concatenation 只用占位符，绝不拼字符串

> SQL side in chapter 02 §7; this section is the Go side. SQL 层面见第 02 章第 7 节，本节讲 Go 这一侧。

**EN.** Every value goes in as a `?` placeholder plus an argument. The driver sends the SQL and the values **separately**, so a value can never change the shape of the query. With `fmt.Sprintf("… WHERE email = '%s'", email)`, an email of `x' OR '1'='1` returns every user: that's SQL injection. Same rule as `pool.execute(sql, [email])` in mysql2. Placeholders only work for **values**, not table/column names or `ASC`/`DESC`; for those, pick from a fixed allow-list in code.

**中文。** 每个值都用 `?` 占位符加参数传入。驱动把 SQL 和值**分开**发送，值永远改变不了查询的结构。如果写 `fmt.Sprintf("… WHERE email = '%s'", email)`，邮箱填 `x' OR '1'='1` 就能查出所有用户，这就是 SQL 注入。规则和 mysql2 的 `pool.execute(sql, [email])` 一样。占位符只能用于**值**，不能用于表名、列名或 `ASC`/`DESC`；这些要在代码里从固定白名单里选。

## 11. Transactions: `BeginTx`, `defer tx.Rollback()`, `Commit` 事务

> What a transaction is, in SQL: chapter 02 §8. 事务在 SQL 层面是什么：第 02 章第 8 节。

**EN.** `tx, err := db.BeginTx(ctx, nil)` takes one connection from the pool and starts a transaction on it. Then:
1. `defer tx.Rollback()` immediately. Every early `return err` now rolls back. After a successful `Commit`, the deferred Rollback just returns `sql.ErrTxDone` and does nothing (we ignore that return value on purpose).
2. Inside the transaction use **`tx.ExecContext` / `tx.QueryRowContext`, never `l.db.…`**. A `db` call takes a *different* connection, runs outside the transaction, and can even block on a row your own transaction has locked, until the lock-wait timeout.
3. `return tx.Commit()` last. If `ctx` is cancelled before that, `database/sql` rolls back for you.

**中文。** `tx, err := db.BeginTx(ctx, nil)` 从池里拿一个连接，并在上面开始事务。然后：
1. 立刻 `defer tx.Rollback()`。之后每个提前的 `return err` 都会回滚。`Commit` 成功之后，延迟执行的 Rollback 只会返回 `sql.ErrTxDone`，什么也不做（我们有意忽略这个返回值）。
2. 事务里只用 **`tx.ExecContext` / `tx.QueryRowContext`，绝不用 `l.db.…`**。`db` 的调用会拿**另一个**连接，跑在事务之外，甚至会卡在你自己事务锁住的那一行上，一直等到锁等待超时。
3. 最后 `return tx.Commit()`。如果在这之前 `ctx` 被取消，`database/sql` 会自动回滚。

## 12. `RowsAffected`, `LastInsertId`, and MySQL 1062 影响行数、自增 ID、1062

**EN.** `ExecContext` returns an `sql.Result`. `LastInsertId()` is the `AUTO_INCREMENT` id (`journals.id`). `RowsAffected()` is how the conditional UPDATE reports "not enough money": 0 rows means the `WHERE available >= ?` failed (your notes, row locks). One MySQL subtlety: by default the driver reports rows **changed**, not rows **matched** (`clientFoundRows=false`). An UPDATE that matches but changes nothing (e.g. amount 0) also returns 0. Our amounts are always > 0 after validation, and `version = version + 1` always changes the row, so 0 really means "condition failed".

**中文。** `ExecContext` 返回一个 `sql.Result`。`LastInsertId()` 是 `AUTO_INCREMENT` 生成的 id（`journals.id`）。`RowsAffected()` 是条件更新报告「钱不够」的方式：0 行说明 `WHERE available >= ?` 不成立（见你的笔记「行锁」）。MySQL 的一个细节：驱动默认返回**实际改变**的行数，而不是**匹配到**的行数（`clientFoundRows=false`）。匹配到了但没有任何改变的 UPDATE（比如金额为 0）也会返回 0。我们的金额校验后一定 > 0，而且 `version = version + 1` 一定会改动这一行，所以 0 就真的表示「条件不满足」。

**EN — duplicate key.** The driver returns `*mysql.MySQLError` with a `Number uint16` field. 1062 = duplicate entry for a UNIQUE key. Use `errors.As` (it also sees through `fmt.Errorf("%w")` wrapping). Only interpret 1062 on the **journals** insert as "already done": a 1062 from another unique key (e.g. `orders.uq_client` on `client_order_id`) means something different.

**中文 —— 唯一键冲突。** 驱动返回 `*mysql.MySQLError`，里面有 `Number uint16` 字段。1062 = 违反唯一键。用 `errors.As` 判断（它也能看穿 `fmt.Errorf("%w")` 的包装）。只有 **journals** 那条插入报 1062 才解释为「已经做过」：别的唯一键（比如 `orders.uq_client` 的 `client_order_id`）报 1062 意思完全不同。

```go
// verified with a stand-in type of the same shape (Number uint16)
func isDuplicate(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1062
}
// Go 1.26 alternative: me, ok := errors.AsType[*mysql.MySQLError](err)
```

## 13. Capstone: GUIDE Step 5 `PlaceHold`, line by line 综合：逐行读 PlaceHold

**EN.** Read GUIDE Step 5 side by side with this section. Three adjustments for the 2-day build: the package lives in `internal/ledger` (not `services/ledger`); the outbox `event_id` comes from `crypto/rand`'s `rand.Text()` (26 base32 chars, fits `CHAR(26)`) instead of the ulid dependency (TECH-SPEC §4); and the API-level operation is `PlaceOrder`, which also inserts the `orders` row and, on a repeat, returns the **original order** instead of `nil` (§3.5). The skeleton is the same 5 steps (§3.4).

**中文。** 对照 GUIDE Step 5 读本节。两天版有三处调整：包放在 `internal/ledger`（不是 `services/ledger`）；outbox 的 `event_id` 用 `crypto/rand` 的 `rand.Text()`（26 个 base32 字符，正好 `CHAR(26)`），不用 ulid 依赖（TECH-SPEC §4）；接口层实际调用的是 `PlaceOrder`，它还会插入 `orders` 行，重复请求时返回**原订单**而不是 `nil`（§3.5）。骨架一样是 5 步（§3.4）。

```go
func (l *Ledger) PlaceHold(ctx context.Context, accountID int64, asset string, amount int64,
	idemKey, refType, refID string) error {
```
**EN.** Pointer receiver: `Ledger` holds the shared `*sql.DB`. `ctx` first. `amount int64` is the smallest unit (in the real code, `money.Amount`). Returns only `error`: success is "nil". **中文。** 指针接收者：`Ledger` 里放的是共享的 `*sql.DB`。`ctx` 放第一个。`amount` 是最小单位（真实代码里是 `money.Amount`）。只返回 `error`，成功就是 nil。

```go
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after Commit
```
**EN.** One transaction for all five steps (§11). `nil` options = MySQL default REPEATABLE READ, which is enough because we lock what we change (TECH-SPEC §3.6). **中文。** 五步都在一个事务里（第 11 节）。`nil` 表示用 MySQL 默认的可重复读，够用，因为要改的行都会加锁（TECH-SPEC §3.6）。

```go
	res, err := tx.ExecContext(ctx,
		`INSERT INTO journals (type, ref_type, ref_id, idempotency_key, created_at)
		 VALUES ('hold', ?, ?, ?, NOW(6))`, refType, refID, idemKey)
	if isDuplicate(err) {
		return nil
	}
	if err != nil {
		return err
	}
	journalID, _ := res.LastInsertId()
```
**EN.** Step 1, idempotency. The UNIQUE index decides, not a SELECT. If two retries arrive at once, the second INSERT **waits** on the first's uncommitted key; if the first commits, the second gets 1062 and returns "already done"; if the first rolls back (e.g. insufficient funds), the second proceeds. A 1062 is a statement error, not a dead transaction: we return and the deferred Rollback cleans up. `LastInsertId` can't fail with this driver, hence `_`. **中文。** 第 1 步，幂等。由唯一索引决定，而不是先 SELECT。两个重试同时到达时，第二条 INSERT 会**等**第一条尚未提交的键；第一条提交了，第二条得到 1062，返回「已做过」；第一条回滚了（比如余额不足），第二条继续执行。1062 只是这条语句出错，事务没有坏：直接返回，由 defer 的 Rollback 收尾。这个驱动的 `LastInsertId` 不会出错，所以用 `_` 忽略。

```go
	r, err := tx.ExecContext(ctx,
		`UPDATE balances
		    SET available = available - ?, held = held + ?, version = version + 1
		  WHERE account_id = ? AND available >= ?`,
		amount, amount, accountID, amount)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return ErrInsufficientFunds // rollback also removes the journal row
	}
```
**EN.** Step 2, the money check. One statement locks the row, checks, and writes (your notes: row locks); the four `?` get four arguments in order. `n == 0` → sentinel error → the API's `toHTTP` makes it `422` (§5). Because the deferred Rollback also removes the journal row from step 1, the same idempotency key can succeed later once the user has funds. `if n, _ := …; n == 0` is Go's "if with a short statement": `n` exists only inside the `if`. **中文。** 第 2 步，查钱。一条语句同时加锁、检查、写入（见笔记「行锁」）；四个 `?` 按顺序对应四个参数。`n == 0` → 哨兵错误 → 接口层的 `toHTTP` 变成 `422`（第 5 节）。defer 的 Rollback 也会撤掉第 1 步的 journal 行，所以用户有钱之后同一个幂等键还能成功。`if n, _ := …; n == 0` 是 Go 的「带短语句的 if」：`n` 只在这个 `if` 里存在。

```go
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES
		 (?, ?, ?, ?, 'available'), (?, ?, ?, ?, 'held')`,
		journalID, accountID, asset, -amount,
		journalID, accountID, asset, amount); err != nil {
		return err
	}
```
**EN.** Step 3, double-entry: −amount available, +amount held, sum 0 (your notes). One multi-row INSERT, eight placeholders. **中文。** 第 3 步，复式记账：可用 −amount、冻结 +amount，合计为 0（见笔记）。一条多行 INSERT，八个占位符。

```go
	payload, _ := json.Marshal(map[string]any{
		"type": "HoldPlaced", "account_id": accountID, "asset": asset,
		"amount": amount, "ref_type": refType, "ref_id": refID,
	})
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO outbox (event_id, topic, key_, payload, created_at)
		 VALUES (?, 'ledger.events', ?, ?, NOW(6))`,
		rand.Text(), accountID, payload); err != nil { // GUIDE: ulid.Make().String()
		return err
	}
	return tx.Commit()
}
```
**EN.** Step 5 (step 4, business rows like `INSERT orders`, is what `PlaceOrder` adds here). `map[string]any` ≈ a JS object literal; `json.Marshal` ≈ `JSON.stringify` and returns `[]byte`. The outbox row commits or rolls back with the money, so an event can never describe a hold that didn't happen. `return tx.Commit()` returns Commit's error directly; if Commit fails, nothing was written. **中文。** 第 5 步（第 4 步是 `INSERT orders` 之类的业务数据，由 `PlaceOrder` 在这里加上）。`map[string]any` 约等于 JS 对象字面量；`json.Marshal` 约等于 `JSON.stringify`，返回 `[]byte`。outbox 行和资金变动一起提交或一起回滚，事件永远不会描述一笔没发生的冻结。`return tx.Commit()` 直接返回 Commit 的错误；Commit 失败就什么都没写进去。

**EN — now you can write `ReleaseHold`.** Same five steps, opposite direction, key `release:<order_id>`, amount from TECH-SPEC §3.3d. Think about: which balance condition protects you this time (held, not available)? what should a repeat return? which order status update belongs in step 4? **中文 —— 现在可以写 `ReleaseHold` 了。** 同样五步、方向相反、键是 `release:<order_id>`、金额见 TECH-SPEC §3.3d。想一想：这次保护你的是哪个余额条件（held 而不是 available）？重复调用应该返回什么？第 4 步要更新什么订单状态？

## 14. Why raw SQL, not an ORM, for money 钱的代码为什么用原生 SQL

**EN.** (Chapter 02 §10 shows the SQL side.) (1) **The SQL *is* the correctness argument.** "Conditional UPDATE + RowsAffected", "UNIQUE key + 1062", "SELECT … FOR UPDATE in ascending account_id" are exact statements; an ORM may turn `balance.available -= x; save()` into SELECT-then-UPDATE, which is the race your notes describe. (2) **You control the transaction**: one `tx`, every statement on it, no hidden auto-commits or extra queries. (3) **Interviewers can read it**: no need to know Prisma or GORM to verify there's no gap. (4) **No dependency to learn** in a 2-day build. The cost is more typing for simple CRUD; non-money reads like "my orders" could use a query builder later.

**中文。**（SQL 层面见第 02 章第 10 节。）(1) **SQL 本身就是正确性的论证。**「条件更新 + 影响行数」「唯一键 + 1062」「按 account_id 升序 SELECT … FOR UPDATE」都是确切的语句；ORM 可能把 `balance.available -= x; save()` 变成先查再改，正是你笔记里描述的竞争。(2) **事务由你掌控**：一个 `tx`，每条语句都在上面，没有隐藏的自动提交或多余查询。(3) **面试官看得懂**：不需要懂 Prisma 或 GORM 就能确认没有空隙。(4) 两天的工期里**少学一个依赖**。代价是简单增删改查要多写几行；「我的订单」这类不碰钱的查询，以后可以用查询构建器。

---

## Exercises 练习

**1. Spot the injection 找注入.** What does this return for `email = "x' OR '1'='1"`, and how do you fix it? 下面代码在这个邮箱下返回什么？怎么改？
```go
q := fmt.Sprintf("SELECT id FROM users WHERE email = '%s'", email)
row := db.QueryRowContext(ctx, q)
```
<details><summary>Answer 答案</summary>

EN: the SQL becomes `… WHERE email = 'x' OR '1'='1'`, true for every row, so it returns the first user's id — a login as someone else. Fix: `db.QueryRowContext(ctx, "SELECT id FROM users WHERE email = ?", email)`. 中文：SQL 变成 `… WHERE email = 'x' OR '1'='1'`，每一行都满足，返回第一个用户的 id，等于冒充别人。改法：用 `?` 占位符并把 `email` 作为参数传入。
</details>

**2. `GetOrder` with "not yours = not found".** Write `func (l *Ledger) GetOrder(ctx context.Context, userID, orderID int64) (OrderRow, error)` that returns `ErrOrderNotFound` both when the order doesn't exist and when it belongs to someone else (TECH-SPEC §7: 404 "not yours or doesn't exist"). Include `created_at` as `time.Time`. 写 `GetOrder`：订单不存在或不属于你都返回 `ErrOrderNotFound`，`created_at` 读成 `time.Time`。

<details><summary>Answer 答案</summary>

```go
// verified (compiles)
func (l *Ledger) GetOrder(ctx context.Context, userID, orderID int64) (OrderRow, error) {
	var o OrderRow
	err := l.db.QueryRowContext(ctx,
		`SELECT id, side, price, qty, filled_qty, status, created_at
		   FROM orders
		  WHERE id = ? AND user_id = ?`, orderID, userID).
		Scan(&o.ID, &o.Side, &o.Price, &o.Qty, &o.FilledQty, &o.Status, &o.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return OrderRow{}, ErrOrderNotFound // not yours or doesn't exist: same 404
	}
	if err != nil {
		return OrderRow{}, fmt.Errorf("get order %d: %w", orderID, err)
	}
	return o, nil
}
```
EN: filtering by `user_id` in SQL means other users' order IDs reveal nothing. `CreatedAt time.Time` only scans because the DSN has `parseTime=true`. 中文：在 SQL 里按 `user_id` 过滤，别人的订单号查不出任何信息。`CreatedAt time.Time` 能扫描成功，是因为 DSN 里有 `parseTime=true`。
</details>

**3. The cancel handler 撤单处理函数.** Sketch `DELETE /v1/orders/:id`: parse the path param as int64 (bad → `400 INVALID_REQUEST`), take `user_id` from the auth middleware, ask the engine, map errors with `failErr`, and reply `{"id": "...", "status": "cancelled"}` with the ID as a **string**. 写出撤单处理函数的骨架：解析路径参数、取 user_id、问引擎、映射错误、ID 用字符串返回。

<details><summary>Answer 答案</summary>

```go
// illustrative
func (a *API) cancelOrder(ctx context.Context, c *app.RequestContext) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		fail(c, 400, "INVALID_REQUEST", "id must be an integer")
		return
	}
	userID := c.GetInt64("user_id")
	if err := a.engine.Cancel(ctx, id, userID); err != nil { // NOT_FOUND / NOT_OPEN / BUSY / ctx timeout
		failErr(c, err)
		return
	}
	c.JSON(200, map[string]string{"id": strconv.FormatInt(id, 10), "status": "cancelled"})
}
```
EN: IDs go out as strings because JS loses precision above 2^53 (TECH-SPEC §7). `a.engine.Cancel` waits on the reply channel with `ctx` (chapter 03 §4), so a hung engine becomes a timeout, not a hung request. 中文：ID 用字符串返回，因为 JS 超过 2^53 会丢精度（TECH-SPEC §7）。`a.engine.Cancel` 带着 `ctx` 在回复通道上等（第 03 章第 4 节），引擎卡住时请求会超时而不是一直挂着。
</details>

---

## Cheat sheet 速查表 (JS/Node → Go)

| Express / mysql2 / Node | Hertz / database/sql | Note 备注 |
|---|---|---|
| `express()` | `server.Default(server.WithHostPorts(":8080"))` | includes panic recovery |
| `app.listen()` | `h.Spin()` | blocks; graceful shutdown on signal |
| `(req, res) => {}` | `func(ctx context.Context, c *app.RequestContext)` | don't keep `c` after return |
| `next()` | `c.Next(ctx)` | code after it runs after the handler |
| don't call `next()` | `c.Abort()` / `c.AbortWithStatusJSON()` + `return` | not calling Next does NOT stop the chain |
| `express.Router()` | `h.Group("/v1", mw...)` | |
| `req.params.id` / `req.query.x` | `c.Param("id")` / `c.Query("x")` | strings |
| `req.get(h)` | `string(c.GetHeader(h))` | `[]byte` |
| `express.json()` + zod | `c.BindAndValidate(&req)` + `json`/`vd` tags | `,required` |
| `res.status(s).json(x)` | `c.JSON(s, x)` | |
| `res.locals` | `c.Set` / `c.GetString` / `c.GetInt64` | |
| `createPool` | `sql.Open` + `PingContext` | one `*sql.DB` for the app |
| `query(sql, [a])` | `QueryContext` / `QueryRowContext(...).Scan(&a)` | `defer rows.Close()`, check `rows.Err()` |
| `execute(sql, [a])` | `ExecContext` → `RowsAffected()`, `LastInsertId()` | rows *changed* by default |
| `beginTransaction` / `commit` | `BeginTx` + `defer tx.Rollback()` + `Commit()` | use `tx.`, never `db.`, inside |
| `ER_DUP_ENTRY` | `errors.As(err, &me) && me.Number == 1062` | only on the journals insert |
| template-string SQL | `?` placeholders | values only, never identifiers |

---

## How our code does it 我们的代码怎么做

- [`internal/api/server.go`](../../internal/api/server.go) — `NewServer(addr, Deps)` is §3 for real: `server.Default` (panic recovery) → `h.Use(RequestID(), AccessLog())` → a public `/v1` group (register, `/markets/BTC-USDT/book`, `/docs`), `/admin/reconciliation` behind `RequireAdmin`, and an `authed` group behind `RequireUser(db)`. The book path is fixed (one pair), not `:pair`. Handlers are methods on `handlers{Deps}`, passed as method values. `NewServer` 就是第 3 节的真实版：公开分组、`RequireAdmin` 保护的对账接口、`RequireUser` 保护的分组。只有一个交易对，所以订单簿用固定路径而不是 `:pair`。处理函数是 `handlers{Deps}` 的方法，以方法值传入。
- [`internal/api/middleware.go`](../../internal/api/middleware.go) — the three middlewares of §4, nearly verbatim. Differences: `AccessLog` logs headers as `h.<Name>=` (and also redacts `Authorization`/`Cookie`); `RequireAdmin` compares with `crypto/subtle.ConstantTimeCompare`, and an empty `ADMIN_KEY` rejects everyone. 第 4 节的三个中间件，几乎原样。区别：请求头记成 `h.<名字>=`（`Authorization`、`Cookie` 也脱敏）；`RequireAdmin` 用恒定时间比较，`ADMIN_KEY` 为空时一律拒绝。
- [`internal/api/errors.go`](../../internal/api/errors.go) — §5's `fail`/`failErr`/`toHTTP` are `writeError(c, status, code, msg)` and `writeErr(c, err)`, driven by one `errorMap` table (one row per §7 code). Unknown errors → 500 `INTERNAL`, real error logged with `request_id`. §5 的 `fail`/`failErr`/`toHTTP` 对应 `writeError` 和 `writeErr`，由一张 `errorMap` 表驱动（§7 每个错误码一行）。不认识的错误 → 500，真实错误带 `request_id` 写日志。
- [`internal/api/handlers.go`](../../internal/api/handlers.go) — `placeOrder` is §6 with the TODO filled in: `money.Parse` + `ValidatePrice/Qty` → `Ledger.PlaceOrder` (the **ledger** namespaces the key as `order:<user>:<key>`, not the handler) → replay → 200 and nothing sent; else `Engine.TrySubmit(PlaceCmd)`, and on `false` `ReleaseHold(Reason: "rejected")` with `context.WithoutCancel` then 503 `BUSY`. `cancelOrder` is Exercise 3 for real: `OrderByID` first (404 for someone else's order), then the generic `ask[T]` helper sends `CancelCmd` and waits on the buffer-1 reply channel (5s → 504 `TIMEOUT`); `book` uses the same `ask` with `SnapshotCmd` (2s). Responses are structs, not maps, so JSON keeps the openapi field order. `placeOrder` 就是第 6 节补完 TODO 的版本：幂等键的命名空间由**账本**加，不是处理函数；重放 → 200 且不再发给引擎；`TrySubmit` 失败 → 用 `WithoutCancel` 的 context 以 rejected 解冻，再回 503。`cancelOrder` 是练习 3 的真实版：先查归属（别人的单 404），再用泛型 `ask[T]` 发命令、在缓冲为 1 的回复通道上等（5 秒超时 → 504）；`book` 同样用 `ask`（2 秒）。响应用结构体而不是 map，JSON 字段顺序和 openapi 一致。
- [`internal/auth/auth.go`](../../internal/auth/auth.go) — `Register` is §11 with three inserts in one `tx` (user, `api_keys` with `hashKey` = sha256 hex + 8-char prefix, `ledger.CreateUserAccounts(ctx, tx, …)`); 1062 on `users.email` → `ErrEmailTaken` (§12). Keys are `ak_` + 32 base32 chars from 20 `crypto/rand` bytes. `Lookup` hashes first, then `SELECT … WHERE key_hash = ?`. `Register` 是第 11 节：一个事务里三次插入；`users.email` 报 1062 → `ErrEmailTaken`（第 12 节）。密钥是 `ak_` 加 20 个随机字节编码成的 32 位 base32。`Lookup` 先哈希再按哈希查。
- [`cmd/exchange/main.go`](../../cmd/exchange/main.go) — §8's `Open` as `openDB`, but via `mysql.ParseDSN` + `NewConnector` so `parseTime=true` and UTC are forced even if `DB_DSN` forgets them. Startup: ping → `OpenOrders` → `engine.Load` → engine and settler goroutines → `h.Spin()`. A custom signal waiter turns a failed listen into exit code 1; after `Spin` returns (HTTP drained) it cancels the engine, gives the settler ≤10s to drain, then the deferred `db.Close()` runs. 第 8 节的 `Open` 在这里是 `openDB`，用 `ParseDSN` + `NewConnector` 强制 `parseTime` 和 UTC。启动顺序见文件头注释；自定义的信号等待函数让监听失败以退出码 1 结束；`Spin` 返回（HTTP 已停）后先停引擎，再给结算最多 10 秒收尾，最后 defer 关数据库。
- [`internal/api/api_test.go`](../../internal/api/api_test.go) — every test calls the real router in-process with `ut.PerformRequest(h.Engine, …)` (no port), on `arena_test`, with real engine + settler goroutines. Read `TestPlaceOrderRejectsBadNumbers`, `TestCancelOtherUsersOrder` and `TestPlaceOrderBusyReleasesHold` first. [`scripts/e2e.sh`](../../scripts/e2e.sh) does the same over real HTTP with curl, including a stop/start restart check. 所有测试都用 `ut.PerformRequest` 进程内调用真实路由（不开端口），连 `arena_test`，引擎和结算是真 goroutine。先读上面三个测试。e2e 脚本用 curl 走真实 HTTP，含重启检查。
