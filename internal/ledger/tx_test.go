package ledger

import (
	"errors"
	"fmt"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/require"
)

// TestRetryOnDeadlock: a deadlock (MySQL 1213) is hard to force in a test, so the retry helper is
// tested with a fake transaction. 1213 once → run again and succeed; 1213 twice → give up with the
// 1213 (only ONE retry); any other error or success → no retry. The 1213 is wrapped with %w like
// move and insertJournal do, to prove errors.As still finds it.
// 死锁（MySQL 1213）在测试里很难制造，所以用假事务测重试函数。1213 一次 → 再跑一次并成功；
// 1213 两次 → 放弃并返回 1213（只重试一次）；其他错误或成功 → 不重试。1213 用 %w 包装（和 move、insertJournal 一样），
// 证明 errors.As 仍然能认出它。
func TestRetryOnDeadlock(t *testing.T) {
	deadlock := fmt.Errorf("move account 7: %w", &mysql.MySQLError{Number: 1213, Message: "Deadlock found"})
	other := errors.New("boom")

	cases := []struct {
		name      string
		results   []error // what each call returns, in order 每次调用依次返回的值
		wantErr   error
		wantCalls int
	}{
		{"deadlock then ok", []error{deadlock, nil}, nil, 2},
		{"deadlock twice", []error{deadlock, deadlock}, deadlock, 2},
		{"other error", []error{other}, other, 1},
		{"ok", []error{nil}, nil, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			err := retryOnDeadlock(func() error {
				calls++
				return c.results[calls-1]
			})
			require.Equal(t, c.wantCalls, calls)
			if c.wantErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, c.wantErr)
			}
		})
	}
}
