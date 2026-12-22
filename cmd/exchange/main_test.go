package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yfbyek/arena-exchange/internal/api"
)

// Unset or 0 keeps the default; a number per minute becomes tokens per second; anything else stops startup.
// 不设或 0 用默认值；每分钟的数字换算成每秒的令牌数；其他值让启动失败。
func TestRateFromEnv(t *testing.T) {
	t.Setenv("REGISTER_RATE_PER_MIN", "")
	t.Setenv("REGISTER_BURST", "0")
	got, err := rateFromEnv("REGISTER_RATE_PER_MIN", "REGISTER_BURST", api.DefaultRegisterLimit, time.Minute)
	require.NoError(t, err)
	require.Equal(t, api.DefaultRegisterLimit, got)

	t.Setenv("REGISTER_RATE_PER_MIN", "120")
	t.Setenv("REGISTER_BURST", "10")
	got, err = rateFromEnv("REGISTER_RATE_PER_MIN", "REGISTER_BURST", api.DefaultRegisterLimit, time.Minute)
	require.NoError(t, err)
	require.Equal(t, api.RateLimit{Rate: 2, Burst: 10}, got)

	for _, bad := range []string{"-1", "1.5", "lots"} {
		t.Setenv("ORDER_RATE_PER_SEC", bad)
		_, err = rateFromEnv("ORDER_RATE_PER_SEC", "ORDER_BURST", api.DefaultOrderLimit, time.Second)
		require.Error(t, err, bad)
	}
}
