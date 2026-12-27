// Package decimal 提供撮合用的精確定點數值。
package decimal

import (
	"cmp"
	"errors"
	"math/bits"
	"strings"
)

const (
	intDigits   = 18
	fracDigits  = 20
	totalDigits = intDigits + fracDigits
	halfDigits  = totalDigits / 2
	halfBase    = 10_000_000_000_000_000_000 // 10^halfDigits
)

var errInvalid = errors.New("decimal: invalid value")

// Decimal 是非負的定點數，以 128 位元整數表示，單位為 10^-20，
// 整數部分最多 18 位。零值代表 0，可直接用 == 比較。
type Decimal struct {
	hi, lo uint64
}

// Parse 解析十進位字串。只接受 ASCII 數字與至多一個小數點，
// 整數 1～18 位；有小數點時小數 1～20 位。不四捨五入也不截斷。
func Parse(s string) (Decimal, error) {
	integer, frac, hasPoint := strings.Cut(s, ".")
	if len(integer) < 1 || len(integer) > intDigits ||
		len(frac) > fracDigits || (hasPoint && frac == "") {
		return Decimal{}, errInvalid
	}

	// 左右補 0 成固定的 38 位。
	var digits [totalDigits]byte
	for i := range digits {
		digits[i] = '0'
	}
	copy(digits[intDigits-len(integer):], integer)
	copy(digits[intDigits:], frac)

	var high, low uint64
	for i := range halfDigits {
		h, l := digits[i]-'0', digits[halfDigits+i]-'0'
		if h > 9 || l > 9 {
			return Decimal{}, errInvalid
		}
		high = high*10 + uint64(h)
		low = low*10 + uint64(l)
	}

	hi, lo := bits.Mul64(high, halfBase)
	lo, carry := bits.Add64(lo, low, 0)
	return Decimal{hi: hi + carry, lo: lo}, nil
}

// String 輸出不帶多餘前導 0 與尾端 0 的十進位字串。
func (d Decimal) String() string {
	// d < 10^38，所以 d.hi < halfBase，Div64 不會溢位。
	high, low := bits.Div64(d.hi, d.lo, halfBase)

	var digits [totalDigits]byte
	for i := halfDigits - 1; i >= 0; i-- {
		digits[i] = byte('0' + high%10)
		digits[halfDigits+i] = byte('0' + low%10)
		high /= 10
		low /= 10
	}

	integer := strings.TrimLeft(string(digits[:intDigits]), "0")
	if integer == "" {
		integer = "0"
	}
	frac := strings.TrimRight(string(digits[intDigits:]), "0")
	if frac == "" {
		return integer
	}
	return integer + "." + frac
}

// Cmp 依數值比較，回傳 -1、0 或 1。
func (d Decimal) Cmp(other Decimal) int {
	if c := cmp.Compare(d.hi, other.hi); c != 0 {
		return c
	}
	return cmp.Compare(d.lo, other.lo)
}

// Sub 回傳 d - other。other 不得大於 d，違反時 panic。
func (d Decimal) Sub(other Decimal) Decimal {
	lo, borrow := bits.Sub64(d.lo, other.lo, 0)
	hi, borrow := bits.Sub64(d.hi, other.hi, borrow)
	if borrow != 0 {
		panic("decimal: subtraction underflow")
	}
	return Decimal{hi: hi, lo: lo}
}

// IsZero 回報數值是否為 0。
func (d Decimal) IsZero() bool {
	return d == Decimal{}
}
