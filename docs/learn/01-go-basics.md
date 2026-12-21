# 01 · Go for Node developers, through `pkg/money` · 写给 Node 开发者的 Go（以 `pkg/money` 为例）

> **Who this is for 写给谁：** you write JS/TS every day and are new to Go. Every Go idea below starts from the JS/TS thing it replaces.
> 你天天写 JS/TS，刚开始学 Go。下面每个 Go 概念都先说它替代的是 JS/TS 里的什么。
>
> **Already covered 已学过：** goroutines, channels, Hertz, redact, idempotency keys, row locks and double-entry are in your notes `go-for-nodejs-devs.md`. This chapter only links to them.
> goroutine、channel、Hertz、脱敏、幂等键、行锁、复式记账都在你的笔记 `go-for-nodejs-devs.md` 里，本章只引用不重讲。
>
> **Running example 贯穿例子：** `money.Parse("12.5", 6) → 12_500_000`, `money.Format(12_500_000, 6) → "12.500000"`, and the tick/lot math from TECH-SPEC §2.2. All snippets marked *verified* were compiled and run with Go 1.26.
> 贯穿全章的例子是金额解析和格式化，以及 TECH-SPEC §2.2 的档位和手数计算。标了 *verified* 的代码都用 Go 1.26 编译运行过。

---

## 1. Compiled, statically typed 编译型、静态类型

**EN.** Node runs your `.js` through a JIT at runtime; TypeScript types are erased after `tsc`, so at runtime a `number` can still be `"5"`. Go compiles to one native binary, and types are real at runtime: there is no `any` sneaking through unless you write it. `go run ./cmd/exchange` = compile + run (like `tsx src/index.ts`); `go build` makes a binary you can copy to a server with no `node_modules`. `go vet` and `gofmt` are built in (≈ ESLint + Prettier, no config to argue about).

**中文。** Node 在运行时用 JIT 执行 `.js`；TS 的类型在 `tsc` 之后就被擦掉了，运行时 `number` 仍可能是 `"5"`。Go 编译成一个原生二进制文件，类型在运行时也是真的，除非你自己写 `any`，否则不会有类型偷偷混进来。`go run ./cmd/exchange` 等于编译加运行（像 `tsx src/index.ts`）；`go build` 产出一个二进制，拷到服务器就能跑，不需要 `node_modules`。`go vet` 和 `gofmt` 是自带的，相当于 ESLint + Prettier，而且没有配置可吵。

## 2. Packages, imports, exported = Capitalized 包、导入、大写即导出

**EN.** A Go *package* is a folder; every `.go` file in it starts with the same `package money` line and they all see each other's names (no per-file `import` between them). There is no `export` keyword: a name starting with a **capital letter** is exported (`money.Parse`), a lowercase one is private to the package (`isDuplicate`). Imports use the module path from `go.mod`, not a relative path.

**中文。** Go 的「包」就是一个文件夹；里面每个 `.go` 文件第一行都是同一个 `package money`，文件之间互相能直接用对方的名字，不需要互相 import。Go 没有 `export` 关键字：**首字母大写**就是导出（`money.Parse`），小写就是包内私有（`isDuplicate`）。import 写的是 `go.mod` 里的模块路径，不写相对路径。

```ts
// TS
export function parse(s: string, scale: number): bigint { ... }
import { parse } from "../pkg/money";
```
```go
// Go (illustrative path)
package money
func Parse(s string, scale int) (Amount, error) { ... } // capital P → exported

// another package
import "github.com/<you>/arena-exchange/pkg/money"
amt, err := money.Parse("12.5", 6)
```

## 3. Variables and basic types 变量和基本类型

**EN.** `x := 5` declares *and* infers (like `let x = 5`), only inside functions. `var x int64` declares with a type and gives it the zero value (§11). `const` is compile-time only (numbers, strings, bools). Main types here: `int64` (money, IDs), `int` (lengths, indexes), `string` (immutable bytes, UTF-8), `bool`, `byte` (= `uint8`, one byte of a string). Unlike JS there is **no implicit number conversion**: `int64 + int` and `int64 * float64` do not compile. You convert explicitly: `int64(scale)`. Integer division truncates toward zero: `7/2 == 3`, `-7/2 == -3`.

**中文。** `x := 5` 是声明加类型推断（像 `let x = 5`），只能在函数里用。`var x int64` 带类型声明，值是零值（见第 11 节）。`const` 只能是编译期常量（数字、字符串、布尔）。本项目常用类型：`int64`（金额、ID）、`int`（长度、下标）、`string`（不可变的 UTF-8 字节）、`bool`、`byte`（就是 `uint8`，字符串里的一个字节）。和 JS 不同，Go **没有隐式数字转换**：`int64 + int`、`int64 * float64` 都编译不过，必须显式转换，比如 `int64(scale)`。整数除法向零截断：`7/2 == 3`，`-7/2 == -3`。

```go
// verified: the compiler rejects mixing types
var a Amount = 5
var n int64 = 5
_ = a + n  // invalid operation: a + n (mismatched types Amount and int64)
_ = a + Amount(n) // OK: explicit conversion
```

## 4. Functions, multiple returns, errors 函数、多返回值、错误

**EN.** A Go function can return several values. The convention for anything that can fail is `(value, error)`, and the caller checks `if err != nil` right away. There is no `throw`/`try`/`catch` for normal failures: an error is just a value you return. (`panic` exists but means "programmer bug, crash"; never use it for "insufficient funds".) This looks verbose, but every failure path is visible in the code, which is exactly what you want in a money system.

**中文。** Go 函数可以返回多个值。会失败的函数约定返回 `(值, error)`，调用方立刻 `if err != nil` 检查。普通失败没有 `throw/try/catch`，错误就是一个普通返回值。（`panic` 存在，但表示「程序员写错了，崩溃」，绝不要用它表示「余额不足」。）看起来啰嗦，但每条失败路径都写在代码里看得见，钱的系统正需要这样。

```ts
// TS
try { const amt = parse("12.5", 6); hold(amt); }
catch (e) { if (e instanceof InsufficientFunds) res.status(422) }
```
```go
// Go
amt, err := money.Parse("12.5", 6)
if err != nil {
	return fmt.Errorf("parse price: %w", err) // add context, pass it up
}
```

**EN — the error toolbox.**
- `errors.New("INSUFFICIENT_FUNDS")` makes a **sentinel error**: a package-level variable callers compare against, like `ledger.ErrInsufficientFunds`.
- `fmt.Errorf("hold %d: %w", amt, err)` **wraps** an error, adding context but keeping the original inside (`%w`, not `%v`).
- `errors.Is(err, ErrInsufficientFunds)` looks through all wrap layers for that exact sentinel (≈ checking `e.code === 'X'`).
- `errors.As(err, &target)` looks for an error of a given **type** and fills `target` (≈ `e instanceof MySQLError`). Go 1.26 also has `errors.AsType[*T](err)`.

**中文 —— 错误工具箱。**
- `errors.New("INSUFFICIENT_FUNDS")` 创建一个**哨兵错误**：包级变量，调用方拿它比较，比如 `ledger.ErrInsufficientFunds`。
- `fmt.Errorf("hold %d: %w", amt, err)` **包装**错误：加上下文，同时把原错误保留在里面（要用 `%w`，不是 `%v`）。
- `errors.Is(err, ErrInsufficientFunds)` 穿过所有包装层，找这个具体的哨兵（相当于判断 `e.code === 'X'`）。
- `errors.As(err, &target)` 按**类型**找错误并填进 `target`（相当于 `e instanceof MySQLError`）。Go 1.26 还有 `errors.AsType[*T](err)`。

```go
// verified
var ErrInsufficientFunds = errors.New("INSUFFICIENT_FUNDS")

func placeHold(available, amount money.Amount) error {
	if available < amount {
		return fmt.Errorf("hold %d on account 7: %w", amount, ErrInsufficientFunds)
	}
	return nil
}

err := placeHold(5, 10)
fmt.Println(err)                                   // hold 10 on account 7: INSUFFICIENT_FUNDS
fmt.Println(errors.Is(err, ErrInsufficientFunds))  // true — the API maps this to 422
```

**EN.** Why this matters for Arena: the ledger returns `ErrInsufficientFunds`, the API wraps nothing and maps it with `errors.Is` to `422 INSUFFICIENT_FUNDS` (TECH-SPEC §7). Never compare `err.Error()` strings; the message may gain context.

**中文。** 对本项目的意义：账本返回 `ErrInsufficientFunds`，接口层用 `errors.Is` 把它映射成 `422 INSUFFICIENT_FUNDS`（TECH-SPEC §7）。不要比较 `err.Error()` 字符串，消息可能被加了上下文。

## 5. Named types: `type Amount int64` 命名类型

**EN.** `type Amount int64` creates a **new type** whose storage is an int64. It is not an alias: you cannot add an `Amount` to a bare `int64` (or an order ID) without converting, so "price + userID" is a compile error, not a 3 a.m. bug. In TS, `type Amount = number` is only an alias and accepts any number; you'd need a "branded type" trick to get this safety. A named type can also have methods (§6). It is still an integer, so it can never be `0.30000000000000004` (TECH-SPEC §2.1).

**中文。** `type Amount int64` 创建一个**新类型**，底层存的是 int64。它不是别名：不转换就不能和普通 `int64`（比如订单 ID）相加，所以「价格 + 用户 ID」会编译报错，而不是凌晨三点的线上 bug。TS 里 `type Amount = number` 只是别名，任何数字都能塞进去，要用 branded type 技巧才有同样的安全性。命名类型还能挂方法（第 6 节）。它仍然是整数，永远不会出现 `0.30000000000000004`（TECH-SPEC §2.1）。

## 6. Structs and methods vs classes 结构体和方法 vs 类

**EN.** Go has no classes, no `new`, no inheritance, no constructor. A `struct` is just fields (like a TS `interface` describing an object, but it is the real memory layout). Behaviour is attached with a **method**: a function with a *receiver* written before the name. The receiver plays the role of `this`, but it has an explicit name (by convention a short letter like `o` or `b`). "Constructors" are plain functions named `NewX`.

**中文。** Go 没有 class、没有 `new` 关键字、没有继承、没有构造函数。`struct` 就是一组字段（像描述对象的 TS `interface`，但它是真实的内存布局）。行为用**方法**挂上去：方法是名字前面带一个「接收者」的函数。接收者就相当于 `this`，但要显式起名（习惯用短字母如 `o`、`b`）。「构造函数」只是普通函数，按惯例叫 `NewX`。

```ts
class Order { constructor(public id: bigint, public remaining: bigint) {}
  fill(q: bigint) { this.remaining -= q } }
```
```go
type Order struct {
	ID        int64
	Remaining money.Amount
}

func (o *Order) Fill(qty money.Amount) { o.Remaining -= qty } // o is "this"

o := &Order{ID: 1, Remaining: 50_000_000} // struct literal; no `new` keyword needed
o.Fill(10_000_000)
```

## 7. ⚠ POINTERS — the one truly new idea 指针：唯一真正的新概念

**EN.** This is the concept JavaScript hides from you. In JS, objects are always passed by reference and numbers by value, and you never choose. In Go **everything is passed by value (copied)**, including structs, unless you pass a **pointer**. A pointer is the memory address of a value:
- `*Order` is the type "pointer to an Order".
- `&o` takes the address of `o` (gives you a `*Order`).
- `p.Remaining` works directly on a pointer (Go auto-dereferences; `(*p).Remaining` is the long form).
- `nil` is the zero value of a pointer. Reading through a nil pointer panics: `invalid memory address or nil pointer dereference` (Go's `Cannot read properties of undefined`).

**中文。** 这是 JS 替你藏起来的概念。JS 里对象永远按引用传、数字按值传，你没得选。Go 里**所有东西都按值传（复制一份）**，结构体也一样，除非你传的是**指针**。指针就是一个值的内存地址：
- `*Order` 是类型「指向 Order 的指针」。
- `&o` 取 `o` 的地址，得到一个 `*Order`。
- 在指针上可以直接写 `p.Remaining`（Go 自动解引用，完整写法是 `(*p).Remaining`）。
- 指针的零值是 `nil`。通过 nil 指针读字段会 panic：`invalid memory address or nil pointer dereference`，就是 Go 版的 `Cannot read properties of undefined`。

**EN — value vs pointer receivers.** A method with a value receiver `(o Order)` gets a **copy**; changes vanish when it returns. A pointer receiver `(o *Order)` changes the caller's struct.

**中文 —— 值接收者和指针接收者。** 值接收者 `(o Order)` 拿到的是**副本**，方法返回后改动就没了；指针接收者 `(o *Order)` 改的是调用方的那个结构体。

```go
// verified
func (o Order) FillCopy(qty money.Amount) { o.Remaining -= qty } // BUG: edits a copy
func (o *Order) Fill(qty money.Amount)    { o.Remaining -= qty } // edits the original

o := Order{ID: 1, Remaining: 50_000_000}
o.FillCopy(10_000_000); fmt.Println(o.Remaining) // 50000000  (unchanged!)
o.Fill(10_000_000);     fmt.Println(o.Remaining) // 40000000  (Go passed &o for you)
```

**EN — when to use which.** Use a pointer (`*T`) when: the method or function must change the value; the struct is shared by several owners (the order book holds `*Order` so the level slice and the `byID` map point to the **same** order — TECH-SPEC §5.1); or the struct is large. Use a plain value for small immutable things: `Amount`, `time.Time`, a `TradeEvent` sent on a channel (a copy is safer between goroutines). Pick one receiver kind per type and stick to it; for `Order`, `Book`, `Engine`, `Ledger` that is the pointer.

**中文 —— 什么时候用哪个。** 用指针（`*T`）的情况：方法或函数要修改这个值；这个结构体被多处共享（订单簿存的是 `*Order`，价格档的切片和 `byID` map 指向**同一个**订单，见 TECH-SPEC §5.1）；或者结构体很大。小而不变的东西用值：`Amount`、`time.Time`、通过 channel 发送的 `TradeEvent`（goroutine 之间传副本更安全）。一个类型只选一种接收者并保持一致；`Order`、`Book`、`Engine`、`Ledger` 都用指针。

## 8. Interfaces are implicit 接口是隐式实现的

**EN.** A Go interface is a set of method signatures. A type satisfies it **automatically** by having those methods; there is no `implements` keyword. TS is structurally typed too, so this will feel familiar, but in Go it is checked at compile time *and* works at runtime (you can ask "does this value have that interface?"). The most important interface in Go is `error`: `type error interface { Error() string }`. Any type with an `Error() string` method is an error, which is how we build an API error type and get it back with `errors.As`.

**中文。** Go 的接口是一组方法签名。一个类型只要有这些方法就**自动**满足这个接口，没有 `implements` 关键字。TS 也是结构化类型，所以你会觉得眼熟；不同的是 Go 在编译期检查，运行时也能问「这个值有没有实现某接口」。Go 里最重要的接口是 `error`：`type error interface { Error() string }`。任何有 `Error() string` 方法的类型都是 error，我们就靠这一点定义接口错误类型，再用 `errors.As` 取出来。

```go
// verified (illustrative names)
type APIError struct {
	Code   string
	Status int
}

func (e *APIError) Error() string { return fmt.Sprintf("%s (%d)", e.Code, e.Status) } // now *APIError is an error

err := fmt.Errorf("place order: %w", &APIError{Code: "INVALID_REQUEST", Status: 400})
var apiErr *APIError
if errors.As(err, &apiErr) {
	fmt.Println(apiErr.Code, apiErr.Status) // INVALID_REQUEST 400
}
```

**EN.** Go advice: define small interfaces where they are *used*, not "for later". The design record lists "interfaces with one implementation for later" as an anti-goal, so `Ledger` is a concrete struct.

**中文。** Go 的惯例：在**使用**接口的地方定义小接口，不要「为以后」预先定义。设计记录把「只有一个实现、为以后准备的接口」列为反目标，所以 `Ledger` 就是一个具体的结构体。

## 9. Slices and maps 切片和 map

**EN.** A **slice** `[]T` is Go's array (`T[]` in TS): a view onto a backing array, with a length and a capacity. `append` returns a new slice header, so you must write `s = append(s, x)`. A **map** `map[K]V` is like a JS `Map` (not a plain object): keys are typed, missing keys return the zero value, and `v, ok := m[k]` tells you whether the key existed. `for i, v := range s` loops over a slice (like `s.forEach((v, i) => …)`); `for k, v := range m` loops a map in **random order**; `for i := range 3` counts 0,1,2.

**中文。** **切片** `[]T` 就是 Go 的数组（TS 的 `T[]`）：它是底层数组上的一个视图，有长度和容量。`append` 返回新的切片头，所以必须写 `s = append(s, x)`。**map** `map[K]V` 像 JS 的 `Map`（不是普通对象）：键有类型，不存在的键返回零值，`v, ok := m[k]` 能告诉你键在不在。`for i, v := range s` 遍历切片（像 `forEach`）；`for k, v := range m` 遍历 map 时**顺序随机**；`for i := range 3` 依次得到 0、1、2。

**EN — the append gotcha.** Two slices can share one backing array. Appending to the shorter one can silently overwrite the other's element. This matters for the order book, where levels are slices of `*Order`.

**中文 —— append 的坑。** 两个切片可能共享同一个底层数组，往短的那个 append，可能悄悄覆盖另一个的元素。订单簿的价格档就是 `*Order` 切片，所以这点很重要。

```go
// verified
levels := make([]int64, 3, 10) // len 3, cap 10
a := levels[:2]
b := append(a, 99)             // fits in cap → writes levels[2]!
fmt.Println(levels, b)         // [0 0 99] [0 0 99]

// range gives COPIES of struct elements
orders := []Order{{1, 5}, {2, 7}}
for _, o := range orders { o.Remaining = 0 } // no effect
for i := range orders { orders[i].Remaining = 0 } // works
```

## 10. `defer` vs `finally` defer 和 finally

**EN.** `defer f()` schedules `f` to run when the **surrounding function returns**, whatever path it takes (normal return, early `return err`, or panic). It replaces `try { … } finally { … }`. Multiple defers run last-in, first-out. The classic use in this project: `defer tx.Rollback()` right after `BeginTx`. If we reach `tx.Commit()`, the later Rollback is a harmless no-op (it returns `sql.ErrTxDone`); on every early `return err`, the transaction is rolled back automatically. Chapter 04 walks through it.

**中文。** `defer f()` 安排 `f` 在**所在函数返回时**执行，不管从哪条路径返回（正常返回、提前 `return err`、panic）。它替代 `try { … } finally { … }`。多个 defer 按后进先出执行。本项目的经典用法：`BeginTx` 之后马上 `defer tx.Rollback()`。如果走到了 `tx.Commit()`，之后的 Rollback 什么也不做（返回 `sql.ErrTxDone`）；任何提前 `return err` 都会自动回滚。第 04 章会细讲。

```go
// verified
defer fmt.Println("deferred 1 (runs last)")
defer fmt.Println("deferred 2 (runs first)")
fmt.Println("body")
// body / deferred 2 (runs first) / deferred 1 (runs last)
```

## 11. Zero values vs `undefined` 零值和 undefined

**EN.** Go has no `undefined` and no uninitialised memory. Every type has a **zero value**: `0` for numbers, `""` for strings, `false`, `nil` for pointers/slices/maps/channels/interfaces/errors, and a struct whose fields are all zero. So `var o Order` is a valid order with ID 0. Use this on purpose: `balances["USDT"] += 5` works on a missing key (0 + 5). But a zero value can also hide a bug: `Amount(0)` might mean "not parsed". That's why `Parse` returns an `error` instead of 0 on failure, and why a nil map *read* is fine but a nil map *write* panics (create maps with `make` or `map[K]V{}`).

**中文。** Go 没有 `undefined`，也没有未初始化的内存。每个类型都有**零值**：数字是 `0`，字符串是 `""`，布尔是 `false`，指针、切片、map、channel、接口、error 是 `nil`，结构体就是所有字段都为零值。所以 `var o Order` 是一个合法的、ID 为 0 的订单。可以有意利用：`balances["USDT"] += 5` 对不存在的键也成立（0 + 5）。但零值也会藏 bug：`Amount(0)` 可能代表「没解析成功」。所以 `Parse` 失败时返回 `error` 而不是 0；读 nil map 没事，写 nil map 会 panic（用 `make` 或 `map[K]V{}` 创建）。

```go
// verified
byID := map[int64]*Order{1: &o}
got, ok := byID[2]
fmt.Println(got, ok) // <nil> false  — the "comma ok" idiom
```

## 12. strings + strconv: writing `money.Parse` and `Format` 用 strings 和 strconv 写解析和格式化

**EN.** JS would do `Number("12.5") * 1e6` and get float errors. We do it with strings only: split on `.`, check the fraction length against the scale, right-pad the fraction with zeros, check every byte is a digit, then `strconv.ParseInt` (≈ `parseInt` but strict: it errors instead of returning `NaN`, and reports overflow as `strconv.ErrRange`). `strings.Cut(s, ".")` returns `before, after, found` — three return values at once.

**中文。** JS 会写 `Number("12.5") * 1e6`，然后碰到浮点误差。我们只用字符串处理：按 `.` 切开，检查小数位数不超过精度，小数部分右边补零，检查每个字节都是数字，最后 `strconv.ParseInt`（像 `parseInt`，但很严格：出错返回 error 而不是 `NaN`，溢出时报 `strconv.ErrRange`）。`strings.Cut(s, ".")` 一次返回三个值：前半、后半、是否找到。

```go
// verified — pkg/money/money.go
package money

// Amount is a value in the asset's smallest unit (1 USDT = 1_000_000 at scale 6).
type Amount int64

// Sentinel errors: callers compare with errors.Is.
var (
	ErrSyntax          = errors.New("money: invalid decimal string")
	ErrTooManyDecimals = errors.New("money: too many decimal places")
)

// Parse turns "12.5" at scale 6 into 12_500_000.
func Parse(s string, scale int) (Amount, error) {
	whole, frac, hasDot := strings.Cut(s, ".") // "12.5" → "12", "5", true
	if whole == "" || (hasDot && frac == "") {
		return 0, fmt.Errorf("%w: %q", ErrSyntax, s) // rejects "", ".5", "1."
	}
	if len(frac) > scale {
		return 0, fmt.Errorf("%w: %q has %d, max %d", ErrTooManyDecimals, s, len(frac), scale)
	}
	digits := whole + frac + strings.Repeat("0", scale-len(frac)) // "12"+"5"+"00000"
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' { // also rejects "-" and "+"
			return 0, fmt.Errorf("%w: %q", ErrSyntax, s)
		}
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("money: parse %q: %w", s, err) // wraps *strconv.NumError
	}
	return Amount(n), nil
}

// Format turns 12_500_000 at scale 6 into "12.500000".
func Format(a Amount, scale int) string {
	s := strconv.FormatInt(int64(a), 10)
	neg := strings.HasPrefix(s, "-") // genesis balances are negative (TECH-SPEC §3.1)
	s = strings.TrimPrefix(s, "-")
	if len(s) <= scale { // 5 at scale 6 → "0000005"
		s = strings.Repeat("0", scale-len(s)+1) + s
	}
	out := s[:len(s)-scale]
	if scale > 0 {
		out += "." + s[len(s)-scale:]
	}
	if neg {
		out = "-" + out
	}
	return out
}
```

**EN.** Notes: `digits[i]` is a `byte`, and `'0'` is a rune constant, so the comparison is byte vs byte. `s[a:b]` slices a string by **bytes** (fine here, all ASCII). We loop over bytes ourselves because `strconv.ParseInt` would accept a leading `+` or `-`. And `%q` prints the string with quotes, handy in error messages.

**中文。** 说明：`digits[i]` 是一个 `byte`，`'0'` 是字符常量，所以是字节和字节比较。`s[a:b]` 按**字节**切字符串（这里全是 ASCII，没问题）。我们自己逐字节检查，是因为 `strconv.ParseInt` 会接受开头的 `+` 或 `-`。`%q` 会给字符串加上引号输出，写错误信息很方便。

## 13. Tick and lot math (TECH-SPEC §2.2) 档位和手数计算

**EN.** Typed constants make the units readable (`10_000` uses `_` as a digit separator, like JS `10_000`). `%` is integer remainder: a price is on the tick iff `p % TickSize == 0`. The quote is computed as ticks × lots, never `price*qty` (which overflows int64 at 50,000 USDT × 2 BTC). The fee uses integer division, so it rounds **down** for free.

**中文。** 带类型的常量让单位一目了然（`10_000` 里的 `_` 是数字分隔符，JS 里也能这么写）。`%` 是整数取余：价格是档位整数倍当且仅当 `p % TickSize == 0`。成交金额按「档数 × 手数」算，绝不写 `price*qty`（50,000 USDT × 2 BTC 就会溢出 int64）。手续费用整数除法，天然向下取整。

```go
// verified (illustrative: which package owns validation is the lane's call)
const (
	TickSize Amount = 10_000                // 0.01 USDT in micro-USDT
	LotSize  Amount = 10_000                // 0.0001 BTC in sat
	MaxPrice Amount = 1_000_000 * 1_000_000 // 1,000,000 USDT
	MaxQty   Amount = 100 * 100_000_000     // 100 BTC
)

var (
	ErrInvalidTick = errors.New("INVALID_TICK")
	ErrOutOfBounds = errors.New("OUT_OF_BOUNDS")
)

func ValidatePrice(p Amount) error {
	if p <= 0 || p > MaxPrice {
		return ErrOutOfBounds
	}
	if p%TickSize != 0 {
		return ErrInvalidTick
	}
	return nil
}

// Quote = ticks × lots, in micro-USDT. Exact; max 1e8 × 1e6 = 1e14, no overflow.
func Quote(price, qty Amount) Amount { return (price / TickSize) * (qty / LotSize) }

// Fee is 10 bps of the quote, rounded down by integer division.
func Fee(quote Amount) Amount { return quote * 10 / 10_000 }

// Quote(Parse("49000",6), Parse("0.5",8)) == 24_500_000_000 (24,500 USDT)
// Fee(24_500_000_000) == 24_500_000 (24.5 USDT) — matches TECH-SPEC §3.3c
```

## 14. Testing: `_test.go`, table-driven tests, testify 测试

**EN.** No Jest install: testing is built in. Tests live next to the code in files ending `_test.go`, in the same package (so they can see lowercase names). A test is `func TestXxx(t *testing.T)`. `go test ./...` runs them all; `-run TestParse` filters; `-race` turns on the race detector (chapter 03); `-count=1` disables caching. `t.Fatalf` = fail and stop this test; `t.Errorf` = fail but continue. The Go idiom is the **table-driven test**: a slice of cases plus a loop, each case run as a named subtest with `t.Run` — the same idea as Jest's `it.each`.

**中文。** 不用装 Jest，测试是内置的。测试文件和代码放在一起，文件名以 `_test.go` 结尾，同一个包（所以能访问小写名字）。测试函数写成 `func TestXxx(t *testing.T)`。`go test ./...` 跑全部；`-run TestParse` 过滤；`-race` 打开竞态检测（第 03 章）；`-count=1` 关掉缓存。`t.Fatalf` 是失败并停止这个测试；`t.Errorf` 是失败但继续。Go 的惯用写法是**表驱动测试**：一个用例切片加一个循环，每个用例用 `t.Run` 作为命名子测试运行，和 Jest 的 `it.each` 是同一个思路。

```ts
// Jest
it.each([["12.5", 6, 12_500_000n], ["1.000001", 6, 1_000_001n]])(
  "parse %s", (s, scale, want) => expect(parse(s, scale)).toBe(want));
```
```go
// pkg/money/money_test.go — the same cases were verified with plain `testing`;
// testify names checked against testify v1.12.1
package money

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	tests := []struct { // anonymous struct: one row per case
		name    string
		in      string
		scale   int
		want    Amount
		wantErr error
	}{
		{"whole", "12", 6, 12_000_000, nil},
		{"fraction", "12.5", 6, 12_500_000, nil},
		{"max decimals", "1.000001", 6, 1_000_001, nil},
		{"too many decimals", "1.0000001", 6, 0, ErrTooManyDecimals},
		{"btc", "0.01", 8, 1_000_000, nil},
		{"leading dot", ".5", 6, 0, ErrSyntax},
		{"negative", "-1", 6, 0, ErrSyntax},
		{"overflow", "99999999999999", 6, 0, strconv.ErrRange},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.in, tc.scale)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr) // uses errors.Is through the %w wrap
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
```

**EN.** testify's `require.X` stops the test on failure (like `t.Fatalf`); its sibling `assert.X` keeps going. Use `require` for money: after the first wrong number, the rest of the test is noise. Note `require.Equal(t, int64(50), ok.Load())` in GUIDE Step 6: the types must match exactly, so `50` alone (an `int`) would fail against an `int64`.

**中文。** testify 的 `require.X` 失败就停止测试（像 `t.Fatalf`），同类的 `assert.X` 会继续执行。钱相关的测试用 `require`：第一个数字错了，后面的检查都是噪音。注意 GUIDE Step 6 里的 `require.Equal(t, int64(50), ok.Load())`：类型必须完全一致，只写 `50`（是 `int`）和 `int64` 比较会失败。

---

## Exercises 练习

**1. `FormatDP`.** TECH-SPEC §2.4 shows prices with 2 decimals and quantities with 4, but `Format` prints the full scale. Write `FormatDP(a Amount, scale, dp int) (string, error)` that returns `"50000.00"` for `(50_000_000_000, 6, 2)` and `"0.5000"` for `(50_000_000, 8, 4)`, and returns an error instead of silently dropping non-zero digits. 写一个只保留 dp 位小数的格式化函数，丢掉的位不是 0 时要报错，不能悄悄截断。

<details><summary>Answer 答案</summary>

```go
// verified
func FormatDP(a Amount, scale, dp int) (string, error) {
	s := Format(a, scale)     // "50000.000000"
	cut := scale - dp         // digits to drop: 4
	dropped := s[len(s)-cut:] // "0000"
	if strings.Trim(dropped, "0") != "" {
		return "", fmt.Errorf("money: %s has more than %d decimals", s, dp)
	}
	s = s[:len(s)-cut]                     // "50000.00"
	return strings.TrimSuffix(s, "."), nil // dp == 0 → no trailing dot
}
```
EN: prices are validated to the tick, so the dropped digits are always zero in practice; the error is a guard against a bug elsewhere. 中文：价格已经校验过档位，正常情况下丢掉的位都是 0；这个 error 是防别处的 bug。
</details>

**2. `ValidateQty` + table test.** Write `ValidateQty(q Amount) error` returning `ErrInvalidLot` / `ErrOutOfBounds`, and a table test with at least: `0.5 BTC` ok, `0.0001 BTC` ok, `0.00005 BTC` → lot error, `0` and negative → bounds, exactly `100 BTC` ok, `100.0001 BTC` → bounds. 写数量校验和表驱动测试，覆盖上面这些边界。

<details><summary>Answer 答案</summary>

```go
// verified (same cases run with plain testing; shown here with testify)
var ErrInvalidLot = errors.New("INVALID_LOT")

func ValidateQty(q Amount) error {
	if q <= 0 || q > MaxQty {
		return ErrOutOfBounds
	}
	if q%LotSize != 0 {
		return ErrInvalidLot
	}
	return nil
}

func TestValidateQty(t *testing.T) {
	for _, tc := range []struct {
		q    Amount
		want error
	}{
		{50_000_000, nil}, {10_000, nil}, {5_000, ErrInvalidLot},
		{0, ErrOutOfBounds}, {-10_000, ErrOutOfBounds},
		{MaxQty, nil}, {MaxQty + LotSize, ErrOutOfBounds},
	} {
		require.ErrorIs(t, ValidateQty(tc.q), tc.want) // ErrorIs(nil, nil) passes
	}
}
```
EN: check bounds before the lot, so `-5_000` reports `OUT_OF_BOUNDS`, which is the more useful message. 中文：先查范围再查手数，`-5_000` 会报 `OUT_OF_BOUNDS`，提示更有用。
</details>

**3. Pointer quiz 指针小测.** Predict the three printed lines, then run it. 先猜三行输出，再运行验证。

```go
orders := []Order{{1, 5}, {2, 7}}
for _, o := range orders { o.Remaining = 0 }
fmt.Println(orders)
for i := range orders { orders[i].Remaining = 0 }
fmt.Println(orders)
ptrs := []*Order{{ID: 3, Remaining: 9}}
for _, o := range ptrs { o.Remaining = 0 }
fmt.Println(*ptrs[0])
```

<details><summary>Answer 答案</summary>

`[{1 5} {2 7}]` → `[{1 0} {2 0}]` → `{3 0}` (verified).
EN: the first loop edits copies of the structs; the second writes the slice elements; the third copies the *pointer*, which still points at the same Order. This is why the book stores `[]*Order`. 中文：第一个循环改的是结构体副本；第二个直接写切片元素；第三个复制的是**指针**，仍指向同一个 Order。这就是订单簿存 `[]*Order` 的原因。
</details>

---

## Cheat sheet 速查表 (JS/Node → Go)

| JS / TS / Node | Go | Note 备注 |
|---|---|---|
| `export function f` | `func F` (capital) | lowercase = private 小写即私有 |
| `import { f } from "./x"` | `import "module/path/x"` then `x.F` | module path from `go.mod` |
| `let x = 5` / `const` | `x := 5` / `var x int64` / `const` | no implicit conversion 无隐式转换 |
| `number` | `int64`, `int`, `float64` (never for money) | `int64(x)` to convert |
| `type Amount = number` | `type Amount int64` | a new type, not an alias 新类型 |
| `class` + `this` | `struct` + method receiver | `NewX()` instead of constructor |
| object reference | `*T`, `&v`, `nil` | everything else is copied 其余都是复制 |
| `implements I` | nothing — just have the methods | implicit 隐式满足 |
| `throw` / `try…catch` | `return err` / `if err != nil` | `panic` = bug only |
| `e.code === 'X'` | `errors.Is(err, ErrX)` | wrap with `fmt.Errorf("%w")` |
| `e instanceof T` | `errors.As(err, &t)` / `errors.AsType[*T]` | |
| `finally` | `defer` | LIFO, runs on any return |
| `undefined` | zero value (`0`, `""`, `nil`) | `v, ok := m[k]` |
| `T[]`, `push` | `[]T`, `s = append(s, x)` | shared backing array 共享底层数组 |
| `Map<K,V>` | `map[K]V` | random iteration order 遍历无序 |
| `forEach((v,i)=>…)` | `for i, v := range s` | `v` is a copy |
| `parseInt` / `Number()` | `strconv.ParseInt(s, 10, 64)` | returns an error, not `NaN` |
| Jest `it.each` | table test + `t.Run` | `go test ./... -race -count=1` |
| `expect(x).toBe(y)` | `require.Equal(t, y, x)` | expected first 期望值在前 |
| ESLint + Prettier | `go vet` + `gofmt` | built in 内置 |
