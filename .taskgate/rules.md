# Project rules: Go (example)

Copy this file to `.taskgate/rules.md` and edit it. The implement agent follows these rules and the review
agent checks the change against them, so write only rules you want enforced. Delete what does not apply to
your project and add your framework's conventions at the end.

把这份文件复制到 `.taskgate/rules.md` 再改。implement 照这些规则写，review 照这些规则审，所以只写你真的要执行的规则。
不适用的删掉，框架自己的约定加在最后。

## Errors / 错误

- Check every returned error. Do not assign an error to `_` without a comment saying why it is safe.
  每个返回的 error 都要检查。把 error 赋给 `_` 时要有注释说明为什么安全。
- Wrap an error with context when passing it up: `fmt.Errorf("load config %s: %w", path, err)`.
  向上传 error 时带上上下文：`fmt.Errorf("load config %s: %w", path, err)`。
- Compare errors with `errors.Is` and `errors.As`, not by matching the message text.
  用 `errors.Is`、`errors.As` 比较 error，不比较消息文本。
- Library code returns errors. Only `main` may exit the process; do not `panic` on bad input.
  库代码返回 error。只有 `main` 可以退出进程；输入不对时不要 `panic`。

## Concurrency / 并发

- `context.Context` is the first parameter of any function that does I/O or can block. Do not store it in
  a struct.
  做 I/O 或可能阻塞的函数，第一个参数是 `context.Context`。不把它存进结构体。
- Every goroutine has a known way to stop. State in a comment who stops it, or pass it a context.
  每个 goroutine 都要有明确的结束方式：注释里写清谁来停它，或者传 context 给它。
- Shared state is guarded by a mutex or owned by one goroutine. Tests run with `-race`.
  共享状态用互斥锁保护，或者只归一个 goroutine。测试带 `-race` 跑。

## Design / 设计

- Define an interface where it is used, not where it is implemented, and keep it small.
  接口定义在使用方，不定义在实现方，而且要小。
- No package-level mutable state. Pass dependencies in through constructors.
  不用包级的可变状态。依赖通过构造函数传入。
- Exported identifiers have a doc comment that starts with their name.
  导出的标识符要有以其名字开头的文档注释。
- Money and other exact quantities are integers in the smallest unit, never floating point.
  金额和其他要精确的数量用最小单位的整数，不用浮点数。

## Tests / 测试

- Table-driven tests for functions with several input cases; name each case.
  输入情况多的函数用表驱动测试，每个用例起名字。
- A test for a fix must fail without the fix.
  修复对应的测试，在没有修复时必须失败。
- Tests do not depend on each other, on the wall clock, or on the network.
  测试之间互不依赖，也不依赖系统时钟和网络。

## Dependencies / 依赖

- Do not add a dependency without asking. Prefer the standard library.
  加依赖前先问。优先用标准库。

## Your framework / 你的框架

Add the conventions of your web framework, ORM, logging and configuration here.
在这里写你的 Web 框架、ORM、日志和配置的约定。
