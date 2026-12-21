# 02 · SQL and transactions, through the ledger
# 02 · 通过账本学 SQL 和事务

> **Where this fits 本章位置：** Lane A (ledger). Read before writing `ReleaseHold`. Builds on `go-for-nodejs-devs.md` (idempotency keys, row locks, double-entry), so those ideas are only recapped here, not re-taught.
> 账本线 A。写 `ReleaseHold` 之前读。建立在 `go-for-nodejs-devs.md` 的基础上（幂等键、行锁、复式记账），那些概念这里只回顾，不重讲。
>
> Sources 依据: TECH-SPEC §3 (ledger), §4 (schema changes), SPEC §6 (base schema). Snippets marked **illustrative** show the intended shape; the real code is in `internal/ledger/` and `migrations/001_init.sql`.
> 标了 **illustrative（示意）** 的代码只表示大致形状，真实代码在 `internal/ledger/` 和 `migrations/001_init.sql`。

---

## 1. Open the database by hand 先亲手打开数据库

You learn SQL fastest by typing it. After `make up && make migrate`, open a MySQL shell inside the container. Service name and root password come from `deploy/docker-compose.yml` (dev only). From your Mac you can also connect to host port **3307** (3306 is taken by a local mysqld).

学 SQL 最快的办法是自己敲。`make up && make migrate` 之后，进容器里打开 MySQL 命令行。服务名和 root 密码在 `deploy/docker-compose.yml` 里（仅开发环境）。也可以从 Mac 本机连宿主端口 **3307**（3306 被本机的 mysqld 占了）。

```bash
docker compose -f deploy/docker-compose.yml exec mysql mysql -uroot -p arena   # inside the container
mysql -h127.0.0.1 -P3307 -uroot -p arena                                      # from the host, if you have a client
```

```sql
SHOW TABLES;                   -- list tables in `arena`
DESCRIBE balances;             -- columns, types, NULL, keys, defaults
SHOW CREATE TABLE balances\G   -- the full DDL, incl. CHECK and indexes (\G = vertical output)
SELECT * FROM assets;          -- seed data: USDT(6), BTC(8)
```

Use `arena` for poking around and `arena_test` only via tests (tests truncate tables between runs).
平时在 `arena` 里随便看；`arena_test` 留给测试用（测试之间会清表）。

---

## 2. Tables, rows, columns and types 表、行、列和类型

A **table** is like an array of objects that all have the same shape; a **row** is one object; a **column** is one field with a fixed type. Unlike a JS object, MySQL checks the type and the constraints on every write and refuses bad data.

**表**像一个形状完全相同的对象数组；**行**是其中一个对象；**列**是一个固定类型的字段。和 JS 对象不同，MySQL 每次写入都检查类型和约束，不合格的数据直接拒绝。

| Type 类型 | Meaning 含义 | Used for 项目里用在 |
|---|---|---|
| `BIGINT` | 64-bit signed integer, same range as Go `int64` | ids, every amount (`available`, `held`, `amount`, `price`, `qty`) |
| `VARCHAR(n)` | text up to n characters, stored length varies | `email`, `asset`, `idempotency_key VARCHAR(128)` |
| `CHAR(n)` | text of exactly n characters | `key_hash CHAR(64)` (sha256 hex), `outbox.event_id CHAR(26)` |
| `ENUM('a','b')` | one value from a fixed list | `orders.side`, `orders.status`, `entries.bucket`, `accounts.kind` |
| `DATETIME(6)` | date + time with microseconds (6 digits) | every `created_at`; write with `NOW(6)` |
| `JSON` | validated JSON document | `outbox.payload` |
| `BOOL` | alias for `TINYINT(1)`: 0 = false, 1 = true | `balances.allow_negative` (new in TECH-SPEC §4) |

**Why BIGINT for money.** We store integers in the smallest unit (TECH-SPEC §2.1): `12.5 USDT` is `12500000`. `BIGINT` maps 1:1 to Go `int64`, so nothing is converted or rounded between Go and MySQL. `FLOAT`/`DOUBLE` can't hold 0.1 exactly. `DECIMAL(20,8)` would be exact too, but Go has no built-in decimal type, so we'd need a library and string conversions on every read; one integer convention for both layers is simpler.

**为什么金额用 BIGINT。** 我们用最小单位的整数存金额（TECH-SPEC §2.1）：`12.5 USDT` 存成 `12500000`。`BIGINT` 和 Go 的 `int64` 一一对应，Go 和 MySQL 之间不做任何转换或取整。`FLOAT`/`DOUBLE` 连 0.1 都存不准。`DECIMAL(20,8)` 也是精确的，但 Go 没有内置的十进制类型，每次读都要靠库和字符串转换；两层都用同一种整数约定更简单。

---

## 3. Keys and constraints 键和约束

**PRIMARY KEY** = the row's unique id, never NULL; InnoDB physically stores the table sorted by it. **AUTO_INCREMENT** lets MySQL pick the next number (`users`, `accounts`, `journals`, `entries`); Go reads it back with `res.LastInsertId()`. `orders.id` and `trades.id` have no AUTO_INCREMENT: the app generates time-ordered (snowflake-style) ids so the engine can use id = time (TECH-SPEC §5.1).

**PRIMARY KEY（主键）** 是每行唯一的编号，不能为 NULL；InnoDB 按主键顺序物理存储整张表。**AUTO_INCREMENT（自增）** 让 MySQL 自动给下一个号（`users`、`accounts`、`journals`、`entries`），Go 用 `res.LastInsertId()` 取回。`orders.id` 和 `trades.id` 不自增：由程序生成按时间递增的 id（类似 snowflake），引擎才能用「id 即时间」（TECH-SPEC §5.1）。

**UNIQUE** = no two rows may share this value. `journals.idempotency_key` is UNIQUE; that one line is the whole idempotency mechanism (a repeat insert fails with error 1062). A **composite** unique key covers several columns together: `UNIQUE KEY uq_owner_asset_kind (owner_type, owner_id, asset, kind)` means "one main USDT account per user", but the same user may have a BTC one.

**UNIQUE（唯一）** 表示任意两行不能有相同的值。`journals.idempotency_key` 是唯一的，整个幂等机制就靠这一行（重复插入报 1062）。**复合唯一键**把几列合起来算：`uq_owner_asset_kind (owner_type, owner_id, asset, kind)` 的意思是「每个用户只有一个 USDT main 账户」，但同一个用户可以再有一个 BTC 的。

> **Gotcha 坑：** a UNIQUE index allows **many NULLs**, because NULL ≠ NULL in SQL. If system accounts had `owner_id NULL` (as in SPEC §6), this key would *not* stop two `('system', NULL, 'USDT', 'fee')` rows. That's why our schema uses `owner_id NOT NULL DEFAULT 0` for system accounts (TECH-SPEC §4): 0 is a real value, so the key does stop duplicates.
> 唯一索引允许**多个 NULL**，因为 SQL 里 NULL 不等于 NULL。如果系统账户的 `owner_id` 是 NULL（SPEC §6 原来就是这样），这个键就挡不住两条相同的系统账户。所以我们的表结构让系统账户用 `owner_id NOT NULL DEFAULT 0`（TECH-SPEC §4）：0 是真实的值，唯一键就能挡住重复。

**CHECK** = a rule every row must satisfy, enforced by MySQL 8.0.16+ (violation = error 3819). TECH-SPEC §4 replaces SPEC's `CHECK (available >= 0 AND held >= 0)` with:

**CHECK（检查约束）** 是每一行都必须满足的规则，MySQL 8.0.16 起真正执行（违反报 3819）。TECH-SPEC §4 把 SPEC 里的 `CHECK (available >= 0 AND held >= 0)` 换成：

```sql
-- illustrative: balances per TECH-SPEC §4
CREATE TABLE balances (
  account_id     BIGINT  PRIMARY KEY,
  available      BIGINT  NOT NULL DEFAULT 0,
  held           BIGINT  NOT NULL DEFAULT 0,
  version        BIGINT  NOT NULL DEFAULT 0,
  allow_negative BOOL    NOT NULL DEFAULT FALSE,
  CHECK (held >= 0 AND (available >= 0 OR allow_negative))  -- only genesis may go below zero
);
```

Read it as JS: `held >= 0 && (available >= 0 || allowNegative)`. Only the genesis rows have `allow_negative = TRUE`. This is a last line of defence: the conditional UPDATE (§8.5) is what normally refuses an overspend with a clean `INSUFFICIENT_FUNDS`; the CHECK catches a bug that skips it.

按 JS 读就是 `held >= 0 && (available >= 0 || allowNegative)`。只有创世账户那几行 `allow_negative = TRUE`。这是最后一道防线：平时是条件更新（§8.5）干净地返回 `INSUFFICIENT_FUNDS`；CHECK 负责兜住绕过条件更新的 bug。

`NOT NULL` and `DEFAULT` work as you'd guess. Note SPEC §6 declares **no FOREIGN KEYs**: `entries.account_id` → `accounts.id` is a convention the code keeps, and reconciliation verifies the numbers.
`NOT NULL` 和 `DEFAULT` 就是字面意思。注意 SPEC §6 **没有外键**：`entries.account_id` 指向 `accounts.id` 靠代码遵守，数字对不对由对账来查。

---

## 4. Indexes 索引

An **index** is a sorted copy of some columns that points back to the rows, like a phone book sorted by surname. Without one, `WHERE account_id = 7` reads every row of `entries` (a "full table scan"); with one, MySQL jumps straight to account 7. PRIMARY KEY and UNIQUE create indexes automatically.

**索引**是某几列排好序的副本，指回原来的行，就像按姓氏排序的电话簿。没有索引时，`WHERE account_id = 7` 要扫 `entries` 的每一行（全表扫描）；有了索引，MySQL 直接跳到账户 7。主键和唯一键会自动建索引。

`KEY idx_account (account_id, id)` is sorted by `account_id` first, then by `id` inside each account. So "the last 50 entries of account 7" is one jump plus reading 50 entries in order, with no sorting step. A composite index helps queries that use its **leftmost** columns: `WHERE account_id = ?` yes, `WHERE id = ?` alone no (the primary key serves that). Reconciliation's `GROUP BY account_id` also walks this index in order.

`idx_account (account_id, id)` 先按 `account_id` 排，同一账户里再按 `id` 排。所以「账户 7 最近 50 条分录」只要跳一次、顺序读 50 条，不需要再排序。复合索引只对用到**最左边**列的查询有用：`WHERE account_id = ?` 能用，单独 `WHERE id = ?` 不能（那个由主键负责）。对账的 `GROUP BY account_id` 也是顺着这个索引走。

```sql
EXPLAIN SELECT * FROM entries WHERE account_id = 7 ORDER BY id DESC LIMIT 50;
-- key = idx_account, type = ref, Extra = "Backward index scan"   → good
EXPLAIN SELECT * FROM entries WHERE asset = 'USDT';
-- key = NULL, type = ALL                                         → full scan
```

Read `EXPLAIN` columns: `key` (index used), `type` (`const`/`ref` good, `ALL` = full scan), `rows` (estimate), `Extra` ("Using filesort" = an extra sort). Indexes aren't free: every INSERT updates them too, so we add only what queries need.

`EXPLAIN` 看这几列：`key`（用了哪个索引）、`type`（`const`/`ref` 好，`ALL` 是全表扫描）、`rows`（估计行数）、`Extra`（"Using filesort" 表示多了一次排序）。索引有代价：每次 INSERT 都要同时更新索引，所以只加查询真正需要的。

---

## 5. Writing queries by hand 手写查询

### 5.1 SELECT, WHERE, ORDER BY, LIMIT

```sql
-- My open orders, newest first (GET /v1/orders?status=open)
SELECT id, side, price, qty, filled_qty, status
  FROM orders
 WHERE user_id = 2 AND status IN ('new', 'partially_filled')
 ORDER BY id DESC
 LIMIT 50;
```

Reading order is not running order: MySQL does `FROM` → `WHERE` → `SELECT` → `ORDER BY` → `LIMIT`. Like `orders.filter(...).map(...).sort(...).slice(0, 50)`, except the database does it next to the data. `IN (...)` is `['new','partially_filled'].includes(status)`.

书写顺序不是执行顺序：MySQL 按 `FROM` → `WHERE` → `SELECT` → `ORDER BY` → `LIMIT` 执行。相当于 `orders.filter(...).map(...).sort(...).slice(0, 50)`，只是在数据库里、挨着数据做。`IN (...)` 就是 `includes`。

### 5.2 INSERT (multi-row) 批量插入

```sql
-- The two entries of a hold (TECH-SPEC §3.3b), one statement, two rows
INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES
  (42, 7, 'USDT', -25000000000, 'available'),
  (42, 7, 'USDT',  25000000000, 'held');
```

One multi-row INSERT is one round trip and one statement: both rows are written or neither. Columns you omit get their `DEFAULT` (here `id` gets AUTO_INCREMENT).
一条多行 INSERT 只有一次往返、一条语句：两行要么都写进去，要么都不写。没列出的列取 `DEFAULT`（这里 `id` 自增）。

### 5.3 UPDATE with arithmetic 带算术的更新

```sql
UPDATE balances
   SET available = available - 25000000000,
       held      = held      + 25000000000,
       version   = version + 1
 WHERE account_id = 7 AND available >= 25000000000;
```

`available = available - ?` makes the database compute from the **current** value under a row lock. Never read the balance into Go, subtract, and write the result back: that's the read-check-write race from the notes. And an UPDATE **without WHERE** changes every row; always write the WHERE first.

`available = available - ?` 让数据库在行锁下基于**当前值**计算。绝不要把余额读到 Go 里减完再写回去，那就是笔记里讲过的「读-判断-写」竞争。另外，**没有 WHERE 的 UPDATE** 会改掉所有行，永远先写 WHERE。

### 5.4 DELETE

```sql
DELETE FROM orders WHERE id = 1002;   -- one row
TRUNCATE TABLE entries;               -- empty a table fast (tests only: resets AUTO_INCREMENT, can't roll back)
```

The ledger never deletes or edits `journals`/`entries`: it's append-only, and a mistake is corrected by a new reversing journal. DELETE/TRUNCATE are for test setup.
账本从不删改 `journals`/`entries`，只追加；记错了就再记一笔反向分录来更正。DELETE/TRUNCATE 只用在测试准备里。

### 5.5 JOIN 连表

A JOIN glues rows from two tables where a condition matches, like building a `Map` by id and looking each row up in it.
JOIN 把两张表里满足条件的行拼在一起，类似先按 id 建一个 `Map`，再逐行去查。

```sql
-- GET /v1/balances for user 2: accounts tells us which rows are "user 2's", balances has the numbers
SELECT a.asset, b.available, b.held
  FROM accounts a
  JOIN balances b ON b.account_id = a.id
 WHERE a.owner_type = 'user' AND a.owner_id = 2 AND a.kind = 'main';

-- Ledger history of user 2's USDT account: accounts ↔ entries ↔ journals
SELECT j.id, j.type, j.ref_id, e.bucket, e.amount, j.created_at
  FROM accounts a
  JOIN entries  e ON e.account_id = a.id
  JOIN journals j ON j.id = e.journal_id
 WHERE a.owner_id = 2 AND a.asset = 'USDT'
 ORDER BY e.id DESC
 LIMIT 20;
```

`JOIN` (= `INNER JOIN`) keeps only rows that match on both sides. `LEFT JOIN` keeps every row from the left table and fills the right side with NULL when nothing matches; we need that in reconciliation so an account with **zero** entries still shows up.
`JOIN`（即 `INNER JOIN`）只保留两边都匹配的行。`LEFT JOIN` 保留左表每一行，右边没匹配就填 NULL；对账要用它，这样一条分录都没有的账户也会出现。

### 5.6 GROUP BY, SUM, HAVING 分组、求和、过滤分组

`GROUP BY asset` collapses rows into one row per asset, and `SUM(amount)` adds each group up: SQL's `reduce` into a map keyed by asset. `WHERE` filters rows **before** grouping; `HAVING` filters groups **after**.
`GROUP BY asset` 把行按资产合并成每种资产一行，`SUM(amount)` 把每组加起来，相当于按资产做 `reduce`。`WHERE` 在分组**前**过滤行，`HAVING` 在分组**后**过滤组。

```sql
SELECT asset, SUM(amount) AS total, COUNT(*) AS n
  FROM entries
 GROUP BY asset;
```

Two helpers you'll need next: `CASE WHEN x THEN a ELSE b END` is SQL's ternary `x ? a : b`, and `COALESCE(x, 0)` is `x ?? 0`.
接下来会用到两个工具：`CASE WHEN x THEN a ELSE b END` 是 SQL 版三元运算 `x ? a : b`；`COALESCE(x, 0)` 就是 `x ?? 0`。

---

## 6. Building the three reconciliation queries 一步步写出三条对账查询

TECH-SPEC §3.7 lists three checks. Each query below returns **only the broken rows**, so an empty result = clean. `ledger.Reconcile()` runs them and turns any rows into `mismatches`.
TECH-SPEC §3.7 有三项检查。下面每条查询都**只返回有问题的行**，结果为空就是平的。`ledger.Reconcile()` 跑这三条，把返回的行变成 `mismatches`。

**Check 2 first (easiest): every asset sums to 0.** Group all entries by asset and keep groups whose sum isn't zero.
**先做第 2 条（最简单）：每种资产合计为零。** 按资产分组，留下合计不为零的组。

```sql
SELECT asset, SUM(amount) AS total
  FROM entries
 GROUP BY asset
HAVING SUM(amount) <> 0;
```

**Check 1: each balance equals the sum of its entries, per bucket.** Step 1, per account, sum the two buckets separately with `CASE`. Step 2, wrap that as a derived table and `LEFT JOIN` it to `balances`. Step 3, keep rows where either bucket differs.
**第 1 条：每个余额等于它的分录合计，两个桶分开算。** 第一步，按账户用 `CASE` 分别加两个桶；第二步，把它当成子表，和 `balances` 做 `LEFT JOIN`；第三步，留下任一个桶对不上的行。

```sql
SELECT b.account_id, b.available, b.held,
       COALESCE(e.avail_sum, 0) AS avail_from_entries,
       COALESCE(e.held_sum,  0) AS held_from_entries
  FROM balances b
  LEFT JOIN (
        SELECT account_id,
               SUM(CASE WHEN bucket = 'available' THEN amount ELSE 0 END) AS avail_sum,
               SUM(CASE WHEN bucket = 'held'      THEN amount ELSE 0 END) AS held_sum
          FROM entries
         GROUP BY account_id                     -- walks idx_account in order
       ) e ON e.account_id = b.account_id
 WHERE b.available <> COALESCE(e.avail_sum, 0)
    OR b.held      <> COALESCE(e.held_sum,  0);
```

**Check 3: each user's `held` equals what their open orders still hold.** TECH-SPEC §4 adds `orders.held_remaining` for exactly this. A buy holds USDT and a sell holds BTC, so the join to the user's account must also match the asset by side. The side condition goes in the `ON` of the `LEFT JOIN`, not in `WHERE`: in `WHERE` it would drop accounts with no open orders, and those must still be checked (their `held` must be 0).
**第 3 条：每个用户的 `held` 等于他所有挂单还冻结着的合计。** TECH-SPEC §4 专门为此加了 `orders.held_remaining`。买单冻结 USDT、卖单冻结 BTC，所以连到用户账户时还要按方向对上资产。方向条件要写在 `LEFT JOIN` 的 `ON` 里，不能写在 `WHERE`：写在 `WHERE` 会把没有挂单的账户过滤掉，而这些账户也得检查（它们的 `held` 必须是 0）。

```sql
SELECT a.id AS account_id, b.held,
       COALESCE(SUM(o.held_remaining), 0) AS expected_held
  FROM accounts a
  JOIN balances b ON b.account_id = a.id
  LEFT JOIN orders o
         ON o.user_id = a.owner_id
        AND o.status IN ('new', 'partially_filled')
        AND a.asset = CASE o.side WHEN 'buy' THEN 'USDT' ELSE 'BTC' END   -- one pair: BTC-USDT
 WHERE a.owner_type = 'user' AND a.kind = 'main'
 GROUP BY a.id, b.held
HAVING b.held <> expected_held;
```

(System accounts never hold, so check 1 already covers them.) In Go, `SUM()` of a BIGINT comes back as a DECIMAL; `database/sql` scans whole-number decimals into `int64` without trouble.
（系统账户从不冻结，第 1 条已经覆盖它们。）在 Go 里，BIGINT 的 `SUM()` 返回 DECIMAL 类型；整数值的 DECIMAL 用 `database/sql` 扫进 `int64` 没问题。

---

## 7. Placeholders, not string concatenation 用占位符，不要拼字符串

Never build SQL by gluing user input into the string. If `email` is `x' OR '1'='1`, the query below returns every user. This is **SQL injection**.
绝不要把用户输入拼进 SQL 字符串。如果 `email` 是 `x' OR '1'='1`，下面这条就会返回所有用户。这就是 **SQL 注入**。

```go
// WRONG: input becomes part of the SQL text
db.QueryContext(ctx, "SELECT id FROM users WHERE email = '"+email+"'")
// RIGHT: SQL text and values travel separately; the value can never become SQL
db.QueryContext(ctx, "SELECT id FROM users WHERE email = ?", email)
```

`?` is a placeholder; the driver sends the value separately (or escapes it correctly). It's the same as Knex's `?` bindings or a tagged template in Prisma's `$queryRaw`, and never a JS template string you build yourself. Placeholders work for **values only**, not table names, column names or `ASC/DESC`; pick those from a fixed whitelist in code.

`?` 是占位符，驱动会把值单独发送（或正确转义）。和 Knex 的 `?` 绑定、Prisma `$queryRaw` 的标签模板一样，绝不是你自己拼的 JS 模板字符串。占位符只能用于**值**，不能用于表名、列名或 `ASC/DESC`；这些在代码里从固定白名单里选。

---

## 8. Transactions 事务

### 8.1 BEGIN, COMMIT, ROLLBACK

A **transaction** groups statements so they take effect together or not at all. Try it in the shell:
**事务**把几条语句打包，要么一起生效，要么都不生效。在命令行试一下：

```sql
BEGIN;
UPDATE balances SET available = available + 1 WHERE account_id = 7;
SELECT available FROM balances WHERE account_id = 7;   -- you see +1 ...
ROLLBACK;                                              -- ... and now it's gone
```

In Go: `tx, _ := db.BeginTx(ctx, nil)`, run everything on `tx`, `defer tx.Rollback()` (a no-op after commit), `return tx.Commit()`. Every money operation in TECH-SPEC §3.4 is exactly one such transaction.
Go 里：`tx, _ := db.BeginTx(ctx, nil)`，所有语句都在 `tx` 上执行，`defer tx.Rollback()`（提交后调用无影响），最后 `return tx.Commit()`。TECH-SPEC §3.4 的每个资金操作就是一个这样的事务。

### 8.2 ACID in plain words ACID 白话版

| Letter | Plain words | In the ledger |
|---|---|---|
| **A**tomic 原子性 | all or nothing 全做或全不做 | journal + entries + balances + order + outbox commit together |
| **C**onsistent 一致性 | constraints hold after every commit 每次提交后约束都成立 | UNIQUE key, CHECK on balances |
| **I**solated 隔离性 | concurrent transactions don't see each other's half-done work 并发事务看不到彼此做了一半的状态 | another request never sees a journal without its entries |
| **D**urable 持久性 | after COMMIT returns, a crash won't lose it 提交返回后崩溃也不丢 | why the DB is the recovery source (TECH-SPEC §5.4) |

### 8.3 Isolation levels, briefly 隔离级别（简述）

MySQL has four levels (READ UNCOMMITTED, READ COMMITTED, REPEATABLE READ, SERIALIZABLE); InnoDB's default is **REPEATABLE READ**, and TECH-SPEC §3.6 keeps it. What matters in practice is that there are two kinds of reads:
- **Consistent read 一致性读**: a plain `SELECT` reads a snapshot taken at your transaction's first read. It takes no lock, and changes others commit later stay invisible to it.
- **Locking read 加锁读**: `SELECT … FOR UPDATE`, and every `UPDATE`/`DELETE`, read the **latest committed** row and lock it until your COMMIT/ROLLBACK.

MySQL 有四个级别（读未提交、读已提交、可重复读、串行化），InnoDB 默认**可重复读**，TECH-SPEC §3.6 就用它。实际要记住的是有两种读：
- **一致性读**：普通 `SELECT` 读的是事务第一次读时拍下的快照，不加锁，别人之后提交的修改它看不到。
- **加锁读**：`SELECT … FOR UPDATE` 以及所有 `UPDATE`/`DELETE`，读的是**最新已提交**的行，并且锁住它直到你提交或回滚。

That's why "plain SELECT the balance, then decide" is unsafe even inside a transaction (you may be deciding on a stale snapshot), and why we "lock what we change": the decision happens inside a locking read or the conditional UPDATE itself.
所以即使在事务里，「普通 SELECT 余额再做判断」也不安全（你可能在看旧快照）；这也是我们「改什么就锁什么」的原因：判断发生在加锁读或条件更新语句本身里。

### 8.4 `SELECT … FOR UPDATE` and lock ordering 加锁读和加锁顺序

`SettleTrade` changes up to 5 balance rows. It locks them all up front, in **ascending account_id**, so two settlements can never each hold a row the other wants (TECH-SPEC §3.6).
`SettleTrade` 最多改 5 行余额。它先把这些行全部锁上，并且按 **account_id 从小到大**，这样两个结算永远不会各自握着对方要的行（TECH-SPEC §3.6）。

```go
// illustrative: inside SettleTrade, after the journal INSERT succeeded
ids := []int64{feeUSDT, aliceUSDT, aliceBTC, bobUSDT, bobBTC}
sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
for _, id := range ids { // one row at a time, smallest id first
    var locked int64
    if err := tx.QueryRowContext(ctx,
        `SELECT account_id FROM balances WHERE account_id = ? FOR UPDATE`, id).Scan(&locked); err != nil {
        return err // sql.ErrNoRows here means the account has no balances row: a bug
    }
}
// now every UPDATE below runs on rows this tx already owns
```

### 8.5 Conditional UPDATE and RowsAffected 条件更新和受影响行数

Recap from the notes: `UPDATE … WHERE account_id = ? AND available >= ?` locks, checks and writes in one statement; `RowsAffected() == 0` means "not enough funds" → `INSUFFICIENT_FUNDS`, rollback. One MySQL detail: by default RowsAffected counts rows actually **changed**, not rows matched. An UPDATE by amount 0 changes nothing and reports 0, which would look like insufficient funds. That's one more reason TECH-SPEC says to skip zero-amount rows. (The DSN flag `clientFoundRows=true` switches to "matched"; we don't use it.)

回顾笔记：`UPDATE … WHERE account_id = ? AND available >= ?` 一条语句完成加锁、检查、写入；`RowsAffected() == 0` 表示余额不足 → `INSUFFICIENT_FUNDS`，回滚。MySQL 有个细节：默认 RowsAffected 数的是真正**被改动**的行，不是匹配到的行。金额为 0 的 UPDATE 什么都没改，返回 0，看起来就像余额不足。这也是 TECH-SPEC 要求跳过零金额分录的原因之一。（DSN 参数 `clientFoundRows=true` 会改成数匹配行；我们不用。）

### 8.6 The error numbers you will meet 会遇到的错误号

| Error | Name | Meaning in this project | What the code does |
|---|---|---|---|
| **1062** | duplicate entry | idempotency key already used | return the original result (§3.5) |
| **1213** | deadlock | MySQL killed this tx to break a lock cycle; whole tx rolled back | retry the **whole** tx; shouldn't happen with lock ordering |
| **1205** | lock wait timeout | waited too long for a row lock (default 50 s) | treat as error; a sign a tx is held open too long |
| **3819** | check constraint violated | a balance would go negative | it's a bug: the conditional UPDATE should have caught it |

1062 is checked with `errors.As(err, &me) && me.Number == 1062` (GUIDE Step 5); 1213 works the same way. A 1062 only fails that one statement, so the transaction is still usable; a 1213 has already rolled back the whole transaction.
1062 用 `errors.As(err, &me) && me.Number == 1062` 判断（GUIDE 第 5 步），1213 同理。1062 只让那一条语句失败，事务还能继续用；1213 时整个事务已经被回滚了。

---

## 9. The worked settlement, as real SQL 把结算例子写成真正的 SQL

TECH-SPEC §3.3c: Bob's resting sell 0.5 BTC @ 49,000 (order 1001, maker), Alice's buy @ 50,000 (order 1002, taker), trade 9001. Pretend account ids: fee-USDT = 5, Alice-USDT = 7, Alice-BTC = 8, Bob-USDT = 9, Bob-BTC = 10. Convert to smallest units first (USDT × 10^6, BTC × 10^8):

TECH-SPEC §3.3c：Bob 挂卖 0.5 BTC @ 49,000（订单 1001，maker），Alice 以 50,000 买入（订单 1002，taker），成交号 9001。假设账户 id：手续费 USDT = 5，Alice USDT = 7，Alice BTC = 8，Bob USDT = 9，Bob BTC = 10。先换成最小单位（USDT × 10^6，BTC × 10^8）：

| Row | Human | Smallest unit 最小单位 |
|---|---|---|
| Alice USDT held | −25,000 | −25000000000 |
| Alice USDT available (refund) | +500 | 500000000 |
| Bob USDT available | +24,475.5 | 24475500000 |
| fee USDT available | +24.5 | 24500000 |
| Bob BTC held | −0.5 | −50000000 |
| Alice BTC available | +0.5 | 50000000 |

```sql
-- illustrative: what ledger.SettleTrade sends, as one transaction (try it, then ROLLBACK)
BEGIN;
INSERT INTO journals (type, ref_type, ref_id, idempotency_key, created_at)
VALUES ('trade', 'trade', '9001', 'trade:9001', NOW(6));   -- 1062 here = already settled
SET @j = LAST_INSERT_ID();                                  -- the journal id, like res.LastInsertId()

SELECT account_id FROM balances WHERE account_id IN (5, 7, 8, 9, 10)
 ORDER BY account_id FOR UPDATE;                            -- shell shortcut; Go locks one by one (§8.4)

-- step 2: balances (TECH-SPEC §3.4 order: journal → balances → entries → business rows → outbox)
UPDATE balances SET held = held - 25000000000, available = available + 500000000 WHERE account_id = 7;
UPDATE balances SET available = available + 24475500000 WHERE account_id = 9;
UPDATE balances SET available = available + 24500000    WHERE account_id = 5;
UPDATE balances SET held = held - 50000000              WHERE account_id = 10;
UPDATE balances SET available = available + 50000000    WHERE account_id = 8;

-- step 3: entries, summing to 0 per asset
INSERT INTO entries (journal_id, account_id, asset, amount, bucket) VALUES
  (@j,  7, 'USDT', -25000000000, 'held'),
  (@j,  7, 'USDT',    500000000, 'available'),
  (@j,  9, 'USDT',  24475500000, 'available'),
  (@j,  5, 'USDT',     24500000, 'available'),
  (@j, 10, 'BTC',     -50000000, 'held'),
  (@j,  8, 'BTC',      50000000, 'available');

-- Proof: every asset in this journal sums to zero
SELECT asset, SUM(amount) AS total FROM entries WHERE journal_id = @j GROUP BY asset;
-- +-------+-------+
-- | asset | total |
-- | BTC   |     0 |
-- | USDT  |     0 |
ROLLBACK;
```

The real transaction also writes the business rows (TECH-SPEC §3.4 step 4: INSERT `trades` with `buyer_user_id`, `seller_user_id`, `fee`; UPDATE both orders) and an `outbox` row. The order update has one MySQL trap: in a single-table UPDATE, assignments run **left to right**, and later ones see the new values. So set `status` first, while `filled_qty` still holds the old value:

真实事务还要写业务数据（TECH-SPEC §3.4 第 4 步：INSERT `trades`，带 `buyer_user_id`、`seller_user_id`、`fee`；UPDATE 两个订单）和一条 `outbox`。订单更新有个 MySQL 陷阱：单表 UPDATE 的赋值**从左到右**执行，后面的赋值看到的是新值。所以要先算 `status`，那时 `filled_qty` 还是旧值：

```sql
-- illustrative: Alice's order 1002 after this fill (fill 50000000 sat, held_used 25000000000)
UPDATE orders
   SET status = CASE WHEN status = 'cancelled' THEN 'cancelled'      -- a late fill never un-cancels
                     WHEN filled_qty + 50000000 = qty THEN 'filled'
                     ELSE 'partially_filled' END,
       filled_qty     = filled_qty + 50000000,
       held_remaining = held_remaining - 25000000000
 WHERE id = 1002;
```

---

## 10. ORM vs raw SQL ORM 和手写 SQL 对比

The same conditional hold in three styles:
同一个条件冻结的三种写法：

```ts
// Prisma: updateMany returns { count }, the same signal as RowsAffected
const { count } = await prisma.balance.updateMany({
  where: { accountId: 7n, available: { gte: amt } },
  data:  { available: { decrement: amt }, held: { increment: amt } },
});
if (count === 0) throw new Error("INSUFFICIENT_FUNDS");

// Knex: closer to SQL; knex.raw keeps the arithmetic inside the database
const n = await knex("balances")
  .where({ account_id: 7 }).andWhere("available", ">=", amt)
  .update({ available: knex.raw("available - ?", [amt]), held: knex.raw("held + ?", [amt]) });
```

```go
// Go database/sql (what this project uses): the SQL you read is the SQL that runs
r, err := tx.ExecContext(ctx,
    `UPDATE balances SET available = available - ?, held = held + ? WHERE account_id = ? AND available >= ?`,
    amt, amt, accountID, amt)
```

ORMs are great for CRUD and migrations. On the money path we want to **see** every statement, every lock and every row count, and to answer "what SQL runs here?" in an interview by pointing at the code. TECH-SPEC §1 therefore says "raw SQL" for `internal/ledger`. Watch out in Prisma: `BIGINT` comes back as JS `bigint`, so `JSON.stringify` throws on it; that's the same string-vs-number issue as TECH-SPEC §2.4.

ORM 做增删改查和迁移很好用。但在资金路径上，我们要**看见**每一条语句、每一把锁、每一个受影响行数，面试时被问「这里跑的是什么 SQL」能直接指着代码回答。所以 TECH-SPEC §1 规定 `internal/ledger` 用手写 SQL。Prisma 里要注意：`BIGINT` 读出来是 JS 的 `bigint`，`JSON.stringify` 会直接报错，和 TECH-SPEC §2.4 讲的字符串还是数字是同一个问题。

---

## Exercises 练习

**1. Read a query plan 看执行计划.** In the `arena` shell, run `EXPLAIN` on the "last 20 entries of account 7" query from §5.5 (just the `entries` part), then on `SELECT * FROM entries WHERE asset = 'BTC'`. Which index does each use, and what is `type`?
在 `arena` 里对 §5.5「账户 7 最近 20 条分录」（只查 `entries`）和 `SELECT * FROM entries WHERE asset = 'BTC'` 分别跑 `EXPLAIN`。各用了哪个索引？`type` 是什么？

<details><summary>Answer 答案</summary>

The first uses `key = idx_account`, `type = ref`, and `Extra` shows "Backward index scan" (no filesort) because the index is already sorted by `(account_id, id)`. The second has `key = NULL`, `type = ALL`: a full table scan, since no index starts with `asset`. That's fine because nothing in the app runs that query; don't add indexes "just in case".
第一条：`key = idx_account`，`type = ref`，`Extra` 是 "Backward index scan"（没有 filesort），因为索引本身按 `(account_id, id)` 排好了。第二条：`key = NULL`，`type = ALL`，全表扫描，因为没有以 `asset` 开头的索引。没关系，应用里不跑这条查询；不要「以防万一」乱加索引。
</details>

**2. Write the "total supply" query 写「总供应量」查询.** Per asset, show the genesis balance and the sum of everyone else's `available + held`. What should the two numbers add up to?
按资产列出创世账户余额，以及其他所有账户 `available + held` 的合计。这两个数加起来应该是多少？

<details><summary>Answer 答案</summary>

```sql
SELECT a.asset,
       SUM(CASE WHEN a.kind =  'genesis' THEN b.available + b.held ELSE 0 END) AS genesis,
       SUM(CASE WHEN a.kind <> 'genesis' THEN b.available + b.held ELSE 0 END) AS everyone_else
  FROM accounts a
  JOIN balances b ON b.account_id = a.id
 GROUP BY a.asset;
```
They add up to **0**: genesis is −1,000,000,000 USDT (−1000000000000000 micro) and everyone else together holds exactly that much. After trades the split between users and the fee account changes, but the total never does. That's PRD F9's "Σ supply unchanged".
两者相加为 **0**：创世账户是 −10 亿 USDT，其他所有账户加起来正好 10 亿。成交后钱在用户和手续费账户之间流动，但总量不变，这就是 PRD F9 的「总量不变」。
</details>

**3. Feel a row lock, then cause a deadlock 体验行锁，再制造一次死锁.** Open two shells (A and B). In A: `BEGIN; SELECT * FROM balances WHERE account_id = 7 FOR UPDATE;`. In B: `UPDATE balances SET version = version + 1 WHERE account_id = 7;`. What happens? Then `ROLLBACK` both and make a deadlock with accounts 7 and 9.
开两个命令行 A、B。A 里执行 `BEGIN; SELECT * FROM balances WHERE account_id = 7 FOR UPDATE;`，B 里执行 `UPDATE balances SET version = version + 1 WHERE account_id = 7;`。会怎样？然后两边都 `ROLLBACK`，用账户 7 和 9 制造一次死锁。

<details><summary>Answer 答案</summary>

B **hangs**: it waits for A's row lock. `ROLLBACK` (or `COMMIT`) in A and B finishes instantly. Leave A holding it for 50 s and B gets error 1205 (lock wait timeout) instead. Deadlock: A `BEGIN; SELECT … WHERE account_id = 7 FOR UPDATE;` → B `BEGIN; SELECT … WHERE account_id = 9 FOR UPDATE;` → A `SELECT … WHERE account_id = 9 FOR UPDATE;` (waits) → B `SELECT … WHERE account_id = 7 FOR UPDATE;`. One of them gets **ERROR 1213 Deadlock found**, and its transaction is rolled back, so the other proceeds. If both had locked 7 before 9 (ascending order), B would simply have waited and no deadlock is possible. That's TECH-SPEC §3.6.
B 会**卡住**，在等 A 的行锁。A 一 `ROLLBACK`（或 `COMMIT`），B 立刻完成。如果 A 一直不放超过 50 秒，B 会收到 1205（锁等待超时）。死锁：A 锁 7 → B 锁 9 → A 去锁 9（等待）→ B 去锁 7，其中一个立刻收到 **ERROR 1213**，它的事务被回滚，另一个继续。如果两边都先锁 7 再锁 9（从小到大），B 只会排队等，不可能死锁，这就是 TECH-SPEC §3.6。
</details>

---

## Cheat sheet 速查表

| I want to… 我想… | SQL / command |
|---|---|
| open a shell 打开命令行 | `docker compose -f deploy/docker-compose.yml exec mysql mysql -uroot -p arena` |
| see tables / columns / DDL 看表、列、建表语句 | `SHOW TABLES;` · `DESCRIBE t;` · `SHOW CREATE TABLE t\G` |
| check index use 看是否用索引 | `EXPLAIN SELECT …;` → look at `key`, `type` |
| read rows 查询 | `SELECT cols FROM t WHERE … ORDER BY … LIMIT n;` |
| insert many 批量插入 | `INSERT INTO t (a,b) VALUES (?,?), (?,?);` |
| change by arithmetic 按算术更新 | `UPDATE t SET x = x - ? WHERE id = ? AND x >= ?;` → check RowsAffected |
| combine tables 连表 | `JOIN … ON …` (both sides) · `LEFT JOIN` (keep left rows) |
| totals per group 分组合计 | `SELECT k, SUM(v) FROM t GROUP BY k HAVING SUM(v) <> 0;` |
| ternary / null default 三元 / 空值默认 | `CASE WHEN c THEN a ELSE b END` · `COALESCE(x, 0)` |
| all-or-nothing 全做或全不做 | `BEGIN; … COMMIT;` / `ROLLBACK;` |
| lock rows I'll change 锁住要改的行 | `SELECT … FOR UPDATE` in ascending id order |
| pass user input 传用户输入 | `?` placeholders, never string concatenation |
| error 1062 / 1213 / 1205 / 3819 | duplicate key / deadlock (retry tx) / lock wait timeout / CHECK failed |

---

## How our code does it 我们的代码怎么做

Every idea in this chapter, mapped to the real file. Read them in this order before writing `ReleaseHold`.
本章每个概念对应的真实代码。写 `ReleaseHold` 之前按这个顺序读。

- **The 5 steps as helpers 五步变成四个函数** — [`internal/ledger/tx.go`](../../internal/ledger/tx.go): `insertJournal` (step 1, 1062 → `dup=true`), `lockAccounts` (`SELECT … FOR UPDATE`, ascending id, §8.4), `move` (steps 2–3 for one row), `writeOutbox` (step 5). Every operation is these four plus its business rows. 每个操作就是这四个函数加上自己的业务数据。
- **Conditional UPDATE + RowsAffected 条件更新** — `move` in `tx.go`: `UPDATE balances … WHERE account_id = ? AND available >= ?`; 0 rows → `ErrInsufficientFunds`. It returns early when `delta == 0`, so an UPDATE by 0 never looks like "not enough funds" (§8.5). 金额为 0 直接跳过。
- **Transaction + rollback 事务和回滚** — every public method does `tx, _ := l.db.BeginTx(…)` then `defer tx.Rollback()`; any `return err` undoes the journal too (`TestPlaceOrderRollsBackOnInsufficient`). 任何错误返回都会连 journal 一起撤销。
- **Idempotency keys 幂等键** — [`faucet.go`](../../internal/ledger/faucet.go) `faucet:<uid>:<UTC date>`, [`orders.go`](../../internal/ledger/orders.go) `order:<uid>:<key>` (replay reads the original order through `journals.ref_id`), [`settle.go`](../../internal/ledger/settle.go) `trade:<id>`.
- **Lock ordering 加锁顺序** — `SettleTrade` collects up to 5 account ids and calls `lockAccounts`, which sorts and de-duplicates; `TestReconCleanAfterBurst` runs 8 goroutines at once with no deadlock. 8 个 goroutine 并发也没有死锁。
- **Left-to-right SET trap 从左到右赋值** — `fillOrder` in `settle.go`: `status = CASE …` is first, before `filled_qty = filled_qty + ?` (§9). `TestSettlePartial` fails if you swap them. 调换顺序这个测试就会失败。
- **The five recon queries 五条对账查询** — [`recon.go`](../../internal/ledger/recon.go): the three from §6 (`LEFT JOIN` + `SUM(CASE …)` + `HAVING`; check 1 also joins `e.asset = a.asset`, so only entries of the account's own asset count) plus two more: check 4 finds entries whose account is missing or whose `asset` differs from the account's (`LEFT JOIN accounts … WHERE a.id IS NULL OR a.asset <> e.asset`), check 5 finds journals that don't sum to 0 per asset (`GROUP BY journal_id, asset HAVING SUM(amount) <> 0`). All five run inside one read-only REPEATABLE READ transaction so they see one snapshot (§8.3). CLI: `make recon` → [`cmd/recon/main.go`](../../cmd/recon/main.go). §6 的三条之外再加两条：第 4 条找账户不存在或资产标签不对的分录，第 5 条找按资产不平的 journal。五条查询在同一个快照里执行。
- **Proof under concurrency 并发证明** — [`orders_test.go`](../../internal/ledger/orders_test.go) `TestConcurrentHolds`: 100 goroutines, money for 50 → exactly 50 succeed. 100 个并发，只够 50 张 → 恰好 50 张成功。
- **Your turn 轮到你** — [`release.go`](../../internal/ledger/release.go): the hint block lists the steps; make the 7 `TestRelease*` tests in [`release_test.go`](../../internal/ledger/release_test.go) pass. 按提示写，让 7 个 `TestRelease*` 测试通过。
