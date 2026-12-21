package money

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestParse checks that decimal strings become exact integers in the smallest unit.
// TestParse 检查十进制字符串能精确转换成最小单位的整数。
func TestParse(t *testing.T) {
	cases := []struct {
		in    string
		scale int
		want  int64
	}{
		{"1.000001", 6, 1_000_001},
		{"12.5", 6, 12_500_000},
		{"0.0001", 8, 10_000},
		{"50000", 6, 50_000_000_000},
		{"0", 6, 0},
		{"007.10", 6, 7_100_000},
	}
	for _, c := range cases {
		got, err := Parse(c.in, c.scale)
		require.NoError(t, err, c.in)
		require.Equal(t, c.want, got, c.in)
	}
}

// TestParseRejects: anything that isn't plain digits with an optional fraction is an error, never a silent 0.
// TestParseRejects：不是「数字 + 可选小数部分」的输入一律报错，绝不悄悄当成 0。
func TestParseRejects(t *testing.T) {
	_, err := Parse("1.0000001", 6)
	require.ErrorIs(t, err, ErrTooManyDecimals)

	for _, in := range []string{"-1", "+1", " 1", "1 ", "1e3", "1.", ".5", "1,000", "", "abc", "1.2.3", "０"} {
		_, err := Parse(in, 6)
		require.ErrorIs(t, err, ErrInvalidNumber, "input %q", in)
	}

	// 9,223,372,036,854.775807 is the largest int64 at scale 6; one more whole unit overflows.
	// 精度 6 时 int64 能表示的最大值约 9.2 万亿；再大就溢出。
	_, err = Parse("9223372036855", 6)
	require.ErrorIs(t, err, ErrInvalidNumber)
	_, err = Parse("99999999999999999999", 0)
	require.ErrorIs(t, err, ErrInvalidNumber)
}

func TestFormat(t *testing.T) {
	require.Equal(t, "12.500000", Format(12_500_000, 6))
	require.Equal(t, "0.00010000", Format(10_000, 8))
	require.Equal(t, "-1000000000.000000", Format(-1_000_000_000_000_000, 6))
	require.Equal(t, "50000.00", FormatPrice(50_000_000_000))
	require.Equal(t, "0.5000", FormatQty(50_000_000))

	for _, s := range []string{"1.000001", "0.000000", "123456.789000"} {
		v, err := Parse(s, 6)
		require.NoError(t, err)
		require.Equal(t, s, Format(v, 6), "round trip")
	}
}

// TestQuote uses TECH-SPEC §2.2: 50,000 USDT × 0.5 BTC = 25,000 USDT, and the maximum can't overflow.
// TestQuote 对应技术方案 §2.2：50,000 × 0.5 = 25,000 USDT；最大值也不会溢出。
func TestQuote(t *testing.T) {
	require.Equal(t, int64(25_000_000_000), Quote(50_000_000_000, 50_000_000))
	require.Equal(t, int64(1e14), Quote(MaxPrice, MaxQty))
}

func TestFee(t *testing.T) {
	require.Equal(t, int64(24_500_000), Fee(24_500_000_000)) // 24.5 USDT on 24,500 USDT
	require.Equal(t, int64(9), Fee(9_999))                   // rounds down 向下取整
	require.Equal(t, int64(0), Fee(999))
}

func TestValidate(t *testing.T) {
	require.NoError(t, ValidatePrice(50_000_000_000))
	require.ErrorIs(t, ValidatePrice(50_000_005_000), ErrInvalidTick)
	require.ErrorIs(t, ValidatePrice(0), ErrOutOfBounds)
	require.ErrorIs(t, ValidatePrice(MaxPrice+Tick), ErrOutOfBounds)
	require.NoError(t, ValidatePrice(MaxPrice))

	require.NoError(t, ValidateQty(50_000_000))
	require.ErrorIs(t, ValidateQty(1), ErrInvalidLot)
	require.ErrorIs(t, ValidateQty(-Lot), ErrOutOfBounds)
	require.ErrorIs(t, ValidateQty(MaxQty+Lot), ErrOutOfBounds)
}
