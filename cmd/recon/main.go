// Command recon prints the ledger reconciliation report (TECH-SPEC §3.7) as JSON and exits 1 if
// the books don't balance, so it can gate a script: `make recon && echo clean`.
// It reads DB_DSN (default: the docker-compose `arena` database on :3307).
//
// recon 命令以 JSON 打印账本对账结果（技术方案 §3.7），账对不上就以 1 退出，方便在脚本里当门禁用。
// 读取 DB_DSN（默认是 docker-compose 起的 arena 库，端口 3307）。
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"time"

	_ "github.com/go-sql-driver/mysql" // registers the "mysql" driver 注册 mysql 驱动
	"github.com/yfbyek/arena-exchange/internal/ledger"
)

// defaultDSN matches .env.example. defaultDSN 和 .env.example 一致。
const defaultDSN = "root:root@tcp(127.0.0.1:3307)/arena?parseTime=true"

func main() {
	os.Exit(run())
}

// run does the work and returns the exit code: 0 clean, 1 mismatches or error.
// Split from main so deferred cleanup runs before os.Exit.
// run 做实际工作并返回退出码：0 干净，1 有不一致或出错。和 main 分开是为了让 defer 在 os.Exit 之前执行。
func run() int {
	dsn := os.Getenv("DB_DSN")
	if dsn == "" {
		dsn = defaultDSN
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		fmt.Fprintln(os.Stderr, "recon: open db:", err) // the DSN itself is never printed: it has the password 不打印 DSN，里面有密码
		return 1
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	rep, err := ledger.New(db).Reconcile(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "recon:", err)
		return 1
	}

	// Same shape as GET /v1/admin/reconciliation: {"ok":true,"mismatches":[]}.
	// 和接口 GET /v1/admin/reconciliation 的格式相同。
	out := struct {
		OK         bool     `json:"ok"`
		Mismatches []string `json:"mismatches"`
	}{rep.OK, rep.Mismatches}
	if out.Mismatches == nil {
		out.Mismatches = []string{} // print [] rather than null 打印 [] 而不是 null
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		fmt.Fprintln(os.Stderr, "recon:", err)
		return 1
	}
	if !rep.OK {
		return 1
	}
	return 0
}
