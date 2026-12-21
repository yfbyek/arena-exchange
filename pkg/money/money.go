// Package money holds amounts as int64 in each asset's smallest unit, plus the exchange's unit rules.
// We never use float64 for money: 0.1 + 0.2 != 0.3 in floating point. See TECH-SPEC §2.
//
// Package money 用 int64 表示资产最小单位的金额，并定义交易所的单位规则。
// 金额绝不用 float64：浮点数里 0.1 + 0.2 不等于 0.3。详见技术方案第 2 节。
package money

import (
	"errors"
	"strconv"
	"strings"
)

// Asset scales and trading units. Price is micro-USDT per 1 BTC; qty is sat.
// 资产精度和交易单位。价格单位是「每 1 BTC 多少微 USDT」，数量单位是聪（sat）。
const (
	USDTScale = 6 // 1 USDT = 1,000,000 micro-USDT
	BTCScale  = 8 // 1 BTC  = 100,000,000 sat

	Tick int64 = 10_000 // 0.01 USDT: prices must be a multiple 价格最小变动
	Lot  int64 = 10_000 // 0.0001 BTC: quantities must be a multiple 数量最小单位

	MaxPrice int64 = 1_000_000_000_000 // 1,000,000 USDT
	MaxQty   int64 = 10_000_000_000    // 100 BTC

	FeeBps int64 = 10 // 0.1% fee, paid by the seller 卖方付 0.1% 手续费
)

// Errors returned by parsing and validation. Callers match them with errors.Is.
// 解析和校验返回的错误，调用方用 errors.Is 判断。
var (
	ErrInvalidNumber   = errors.New("invalid number")
	ErrTooManyDecimals = errors.New("too many decimal places")
	ErrInvalidTick     = errors.New("price is not a multiple of the tick (0.01)")
	ErrInvalidLot      = errors.New("quantity is not a multiple of the lot (0.0001)")
	ErrOutOfBounds     = errors.New("value out of bounds")
)

// Parse converts a decimal string like "12.5" into smallest units at the given scale (12_500_000 at scale 6).
// Only plain ASCII digits with an optional ".digits" fraction are accepted — no sign, spaces, exponent or commas —
// so malformed input is an error, never a silent 0.
//
// Parse 把 "12.5" 这样的十进制字符串按精度转成最小单位整数（精度 6 时得 12_500_000）。
// 只接受「ASCII 数字 + 可选的 .数字」，不接受正负号、空格、科学计数法或逗号，所以格式错误一定报错，不会悄悄变成 0。
func Parse(s string, scale int) (int64, error) {
	whole, frac, hasDot := strings.Cut(s, ".")
	if !allDigits(whole) || (hasDot && !allDigits(frac)) {
		return 0, ErrInvalidNumber
	}
	if len(frac) > scale {
		return 0, ErrTooManyDecimals
	}
	// Pad the fraction to exactly `scale` digits, then parse "whole+frac" as one integer:
	// "12.5" at scale 6 → "12" + "500000" → 12500000. ParseInt reports overflow for us.
	// 把小数部分补零到 scale 位，再把整数和小数拼起来一次解析；溢出由 ParseInt 报出。
	digits := whole + frac + strings.Repeat("0", scale-len(frac))
	v, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, ErrInvalidNumber
	}
	return v, nil
}

// allDigits reports whether s is non-empty and made only of ASCII '0'–'9'.
// allDigits 判断 s 非空且只由 ASCII 数字组成。
func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Format renders smallest units as a decimal string with exactly `scale` decimals: Format(12_500_000, 6) == "12.500000".
// Format 把最小单位整数格式化成恰好 scale 位小数的字符串。
func Format(v int64, scale int) string {
	sign := ""
	u := uint64(v)
	if v < 0 {
		sign = "-"
		u = uint64(-v) // safe for every value we store; MinInt64 never appears as a balance 我们存的值不会是 MinInt64
	}
	s := strconv.FormatUint(u, 10)
	if scale == 0 {
		return sign + s
	}
	if len(s) <= scale {
		s = strings.Repeat("0", scale-len(s)+1) + s
	}
	return sign + s[:len(s)-scale] + "." + s[len(s)-scale:]
}

// FormatPrice shows a price to the tick (2 decimals): 50_000_000_000 → "50000.00".
// FormatPrice 按价格档位显示 2 位小数。
func FormatPrice(p int64) string {
	return Format(p/Tick, USDTScale-4) // tick = 10^4 micro, so drop 4 digits
}

// FormatQty shows a quantity to the lot (4 decimals): 50_000_000 → "0.5000".
// FormatQty 按手数显示 4 位小数。
func FormatQty(q int64) string {
	return Format(q/Lot, BTCScale-4) // lot = 10^4 sat, so drop 4 digits
}

// ValidatePrice checks 0 < p ≤ MaxPrice and that p is a whole number of ticks.
// ValidatePrice 检查价格在范围内且是档位的整数倍。
func ValidatePrice(p int64) error {
	if p <= 0 || p > MaxPrice {
		return ErrOutOfBounds
	}
	if p%Tick != 0 {
		return ErrInvalidTick
	}
	return nil
}

// ValidateQty checks 0 < q ≤ MaxQty and that q is a whole number of lots.
// ValidateQty 检查数量在范围内且是手数的整数倍。
func ValidateQty(q int64) error {
	if q <= 0 || q > MaxQty {
		return ErrOutOfBounds
	}
	if q%Lot != 0 {
		return ErrInvalidLot
	}
	return nil
}

// Quote is the USDT cost (micro-USDT) of qty sat at price: (price/Tick) × (qty/Lot).
// Because price*qty/1e8 = (ticks·1e4)(lots·1e4)/1e8 = ticks·lots, this is exact, and with the
// bounds above it is at most 1e8 × 1e6 = 1e14, far below int64's 9.2e18. Plain price*qty would overflow.
//
// Quote 计算按 price 买 qty 聪需要多少微 USDT：档数 × 手数。
// 因为 price*qty/1e8 正好等于 ticks*lots，所以结果精确；在上面的范围内最大 1e14，不会溢出。直接 price*qty 会溢出。
func Quote(price, qty int64) int64 {
	return (price / Tick) * (qty / Lot)
}

// Fee is the seller's fee on a quote: FeeBps basis points, rounded down (the exchange never over-charges).
// Fee 计算卖方手续费：按 FeeBps 个基点，向下取整（交易所永远不多收）。
func Fee(quote int64) int64 {
	return quote * FeeBps / 10_000
}
