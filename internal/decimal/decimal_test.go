package decimal

import (
	"strings"
	"testing"
)

const (
	maxValue = "999999999999999999.99999999999999999999"
	tiny     = "0.00000000000000000001"
)

func mustParse(t *testing.T, s string) Decimal {
	t.Helper()
	d, err := Parse(s)
	if err != nil {
		t.Fatalf("Parse(%q): %v", s, err)
	}
	return d
}

func TestDecimal(t *testing.T) {
	t.Run("parse and format", func(t *testing.T) {
		cases := []struct{ in, want string }{
			{"0", "0"},
			{"0.0", "0"},
			{"1", "1"},
			{"100", "100"},
			{"100.00", "100"},
			{"007.50", "7.5"},
			{"0.1", "0.1"},
			{tiny, tiny},
			{"0.10000000000000000002", "0.10000000000000000002"},
			{"65000.00000000000000000001", "65000.00000000000000000001"},
			{"0.1844674407370955", "0.1844674407370955"},
			{"10000000000000000000", ""}, // 20 位整數
			{"100000000000000000", "100000000000000000"},
			{"999999999999999999", "999999999999999999"},
			{"0.99999999999999999999", "0.99999999999999999999"},
			{maxValue, maxValue},
		}
		for _, c := range cases {
			if c.want == "" {
				if d, err := Parse(c.in); err == nil {
					t.Errorf("Parse(%q) = %s, want error", c.in, d)
				}
				continue
			}
			if got := mustParse(t, c.in).String(); got != c.want {
				t.Errorf("Parse(%q).String() = %q, want %q", c.in, got, c.want)
			}
		}
	})

	t.Run("reject invalid input", func(t *testing.T) {
		inputs := []string{
			"", ".", "1.", ".5", "1..0", "1.0.0",
			"-1", "-0", "+1", "1e5", "1E5", "0x1", "abc", "12a", "1.a",
			" 1", "1 ", "1 000", "1,000", "1_000", "１", "NaN", "Inf",
			"1000000000000000000",     // 19 位整數
			"0000000000000000001",     // 19 位整數（含前導 0）
			"0.000000000000000000001", // 21 位小數
			"1.000000000000000000000", // 21 位小數（全為 0）
			strings.Repeat("9", 100),
		}
		for _, in := range inputs {
			if d, err := Parse(in); err == nil {
				t.Errorf("Parse(%q) = %s, want error", in, d)
			}
		}
	})

	t.Run("zero value", func(t *testing.T) {
		var zero Decimal
		if !zero.IsZero() {
			t.Error("zero value: IsZero() = false")
		}
		if got := zero.String(); got != "0" {
			t.Errorf("zero value: String() = %q, want %q", got, "0")
		}
		if mustParse(t, "0.00") != zero {
			t.Error(`Parse("0.00") != zero value`)
		}
		if mustParse(t, tiny).IsZero() {
			t.Errorf("%s: IsZero() = true", tiny)
		}
		if mustParse(t, "1").IsZero() {
			t.Error("1: IsZero() = true")
		}
	})

	t.Run("compare", func(t *testing.T) {
		cases := []struct {
			a, b string
			want int
		}{
			{"100.00", "100", 0},
			{"100.0", "100", 0},
			{"1", "2", -1},
			{"2", "1", 1},
			{"0", tiny, -1},
			{"0.10000000000000000001", "0.10000000000000000002", -1},
			{"65000.00000000000000000002", "65000.00000000000000000001", 1},
			// 2^64 * 10^-20 附近：高位 word 不同、低位 word 較小
			{"0.18446744073709551616", "0.18446744073709551615", 1},
			{maxValue, "999999999999999999.99999999999999999998", 1},
		}
		for _, c := range cases {
			a, b := mustParse(t, c.a), mustParse(t, c.b)
			if got := a.Cmp(b); got != c.want {
				t.Errorf("Cmp(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
			}
			if got := a == b; got != (c.want == 0) {
				t.Errorf("(%s == %s) = %v, want %v", c.a, c.b, got, c.want == 0)
			}
		}
	})

	t.Run("subtract", func(t *testing.T) {
		cases := []struct{ a, b, want string }{
			{"5", "3", "2"},
			{"5", "5", "0"},
			{"1", tiny, "0.99999999999999999999"},
			{"1", "0.99999999999999999999", tiny},
			// 跨 64 位元借位
			{"0.18446744073709551616", tiny, "0.18446744073709551615"},
			{maxValue, "0.99999999999999999999", "999999999999999999"},
			{maxValue, maxValue, "0"},
		}
		for _, c := range cases {
			got := mustParse(t, c.a).Sub(mustParse(t, c.b))
			if got != mustParse(t, c.want) || got.String() != c.want {
				t.Errorf("%s - %s = %s, want %s", c.a, c.b, got, c.want)
			}
		}
	})

	t.Run("repeated subtraction reaches zero", func(t *testing.T) {
		rest := mustParse(t, "0.3")
		step := mustParse(t, "0.1")
		for _, want := range []string{"0.2", "0.1", "0"} {
			rest = rest.Sub(step)
			if got := rest.String(); got != want {
				t.Fatalf("remaining = %s, want %s", got, want)
			}
		}
		if !rest.IsZero() {
			t.Error("remaining is not zero")
		}
	})

	t.Run("subtract underflow panics", func(t *testing.T) {
		small, big := mustParse(t, "1"), mustParse(t, "1.00000000000000000001")
		defer func() {
			if recover() == nil {
				t.Error("Sub with larger subtrahend did not panic")
			}
		}()
		small.Sub(big)
	})
}
