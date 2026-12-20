package core

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
)

func mustDec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := ParseDecimal(s)
	if err != nil {
		t.Fatalf("ParseDecimal(%q): %v", s, err)
	}
	return d
}

func TestRoundMoney(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		// Below, at, and above the 6th-decimal tie.
		{"below half", "1.2345674", "1.234567"},
		{"exact half rounds up", "1.2345675", "1.234568"},
		{"above half", "1.2345676", "1.234568"},
		{"tie on previous digit", "1.2345665", "1.234567"},
		{"negative below half", "-1.2345674", "-1.234567"},
		{"negative exact half away from zero", "-1.2345675", "-1.234568"},
		{"negative above half", "-1.2345676", "-1.234568"},
		// Sub-cent boundary cases.
		{"positive tiny below half", "0.0000004", "0"},
		{"positive tiny exact half", "0.0000005", "0.000001"},
		{"negative tiny below half", "-0.0000004", "0"},
		{"negative tiny exact half", "-0.0000005", "-0.000001"},
		// Values already at or within money precision are unchanged.
		{"integer", "100", "100"},
		{"one dp", "-2.5", "-2.5"},
		{"exactly six dp", "1.234567", "1.234567"},
		{"trailing zeros trimmed", "1.230000", "1.23"},
		// Large DECIMAL(20,6) money values stay exact (no float64 path).
		{"large value tie", "12345678901234.1234565", "12345678901234.123457"},
		{"large value below tie", "12345678901234.1234564", "12345678901234.123456"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := mustDec(t, tc.in)
			got := RoundMoney(in)
			if got.String() != tc.want {
				t.Errorf("RoundMoney(%s) = %s, want %s", tc.in, got, tc.want)
			}
			if !got.Equal(mustDec(t, tc.want)) {
				t.Errorf("RoundMoney(%s) = %s, not numerically equal to %s", tc.in, got, tc.want)
			}
			// The input must not be mutated.
			if in.String() != mustDec(t, tc.in).String() {
				t.Errorf("RoundMoney mutated its input: %s", in)
			}
		})
	}
}

func TestRoundReturn(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"below half", "0.1234567890124", "0.123456789012"},
		{"exact half rounds up", "0.1234567890125", "0.123456789013"},
		{"above half", "0.1234567890126", "0.123456789013"},
		{"tie on previous digit", "0.1234567890115", "0.123456789012"},
		{"negative below half", "-0.1234567890124", "-0.123456789012"},
		{"negative exact half away from zero", "-0.1234567890125", "-0.123456789013"},
		{"negative above half", "-0.1234567890126", "-0.123456789013"},
		{"positive tiny below half", "0.0000000000004", "0"},
		{"positive tiny exact half", "0.0000000000005", "0.000000000001"},
		{"negative tiny exact half", "-0.0000000000005", "-0.000000000001"},
		{"carry into integer part", "0.9999999999995", "1"},
		{"already twelve dp", "0.123456789012", "0.123456789012"},
		{"one", "1", "1"},
		{"zero", "0", "0"},
		// Returns are not rounded to money precision.
		{"keeps more than six dp", "1.1234567890124", "1.123456789012"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RoundReturn(mustDec(t, tc.in))
			if got.String() != tc.want {
				t.Errorf("RoundReturn(%s) = %s, want %s", tc.in, got, tc.want)
			}
			if !got.Equal(mustDec(t, tc.want)) {
				t.Errorf("RoundReturn(%s) = %s, not numerically equal to %s", tc.in, got, tc.want)
			}
		})
	}
}

func TestRoundingIdempotent(t *testing.T) {
	money := mustDec(t, "1.2345675")
	if got := RoundMoney(RoundMoney(money)); !got.Equal(RoundMoney(money)) {
		t.Errorf("RoundMoney not idempotent: %s", got)
	}
	ret := mustDec(t, "0.1234567890125")
	if got := RoundReturn(RoundReturn(ret)); !got.Equal(RoundReturn(ret)) {
		t.Errorf("RoundReturn not idempotent: %s", got)
	}
}

func TestDecimalPrecisionRetention(t *testing.T) {
	t.Run("decimal addition has no binary float drift", func(t *testing.T) {
		sum := mustDec(t, "0.1").Add(mustDec(t, "0.2"))
		if !sum.Equal(mustDec(t, "0.3")) {
			t.Errorf("0.1 + 0.2 = %s, want 0.3", sum)
		}
		// The float64 path would fail this equality.
		if float64(0.1)+float64(0.2) == 0.3 {
			t.Fatal("unexpected: binary float arithmetic matched exactly")
		}
	})

	t.Run("small quantities accumulate exactly", func(t *testing.T) {
		step := mustDec(t, "0.000001")
		sum := decimal.Zero
		for i := 0; i < 1000; i++ {
			sum = sum.Add(step)
		}
		if sum.String() != "0.001" {
			t.Errorf("1000 * 0.000001 = %s, want 0.001", sum)
		}
	})

	t.Run("price difference times quantity is exact", func(t *testing.T) {
		entry := mustDec(t, "100.000001")
		exit := mustDec(t, "101.123457")
		qty := mustDec(t, "3")
		pnl := exit.Sub(entry).Mul(qty)
		if pnl.String() != "3.370368" {
			t.Errorf("(exit - entry) * qty = %s, want 3.370368", pnl)
		}
	})

	t.Run("rounding happens only at the boundary", func(t *testing.T) {
		// Three equal commission shares of 0.10: exact intermediate values
		// are 0.033333.... Rounding each share gives 0.033333; the last
		// allocation absorbs the remainder so the total is exact.
		total := mustDec(t, "0.10")
		share := total.Mul(mustDec(t, "1")).Div(mustDec(t, "3"))
		first := RoundMoney(share)
		second := RoundMoney(share)
		last := RoundMoney(total.Sub(first).Sub(second))
		if first.String() != "0.033333" || second.String() != "0.033333" || last.String() != "0.033334" {
			t.Fatalf("allocations = %s, %s, %s; want 0.033333, 0.033333, 0.033334", first, second, last)
		}
		if sum := first.Add(second).Add(last); !sum.Equal(total) {
			t.Errorf("allocations sum to %s, want %s", sum, total)
		}
	})

	t.Run("unrounded arithmetic keeps 12+ dp precision", func(t *testing.T) {
		// 1 / 3 keeps shopspring's default 16 dp division precision, enough
		// guard digits to round returns to 12 dp.
		third := decimal.NewFromInt(1).Div(decimal.NewFromInt(3))
		if got := RoundReturn(third); got.String() != "0.333333333333" {
			t.Errorf("RoundReturn(1/3) = %s, want 0.333333333333", got)
		}
	})
}

func TestParseDecimal(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"integer", "42", "42"},
		{"positive", "123.45", "123.45"},
		{"negative", "-0.000001", "-0.000001"},
		{"leading plus", "+1.5", "1.5"},
		{"surrounding whitespace", "  123.450000 \t", "123.45"},
		{"scientific notation", "1e-6", "0.000001"},
		{"full money precision", "12345678901234.123456", "12345678901234.123456"},
		{"zero", "0.000000", "0"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseDecimal(tc.in)
			if err != nil {
				t.Fatalf("ParseDecimal(%q) error: %v", tc.in, err)
			}
			if got.String() != tc.want {
				t.Errorf("ParseDecimal(%q) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}

	invalid := []string{
		"",
		"   ",
		"abc",
		"1.2.3",
		"1,000",
		"12.34abc",
		"NaN",
		"Inf",
		"-Infinity",
		"0x10",
	}
	for _, in := range invalid {
		t.Run("invalid_"+in, func(t *testing.T) {
			if got, err := ParseDecimal(in); err == nil {
				t.Errorf("ParseDecimal(%q) = %s, want error", in, got)
			}
		})
	}

	// Empty input gets a clear message rather than a confusing parse error.
	if _, err := ParseDecimal("  "); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("ParseDecimal(\"  \") error = %v, want empty-string error", err)
	}
}

func TestJSONNumberHelpers(t *testing.T) {
	tests := []struct {
		name string
		got  json.Number
		want string
	}{
		{"money tie rounds up", MoneyJSON(mustDec(t, "1.2345675")), "1.234568"},
		{"money negative tie away from zero", MoneyJSON(mustDec(t, "-1.2345675")), "-1.234568"},
		{"money trims trailing zeros", MoneyJSON(mustDec(t, "1234.500000")), "1234.5"},
		{"money zero", MoneyJSON(mustDec(t, "0.0000004")), "0"},
		{"money negative tiny tie", MoneyJSON(mustDec(t, "-0.0000005")), "-0.000001"},
		{"money large exact digits", MoneyJSON(mustDec(t, "12345678901234.1234565")), "12345678901234.123457"},
		{"return tie rounds up", ReturnJSON(mustDec(t, "0.1234567890125")), "0.123456789013"},
		{"return negative tie away from zero", ReturnJSON(mustDec(t, "-0.1234567890125")), "-0.123456789013"},
		{"return zero", ReturnJSON(mustDec(t, "0.0000000000004")), "0"},
		{"return carry", ReturnJSON(mustDec(t, "0.9999999999995")), "1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.got)
			if err != nil {
				t.Fatalf("json.Marshal(%s): %v", tc.got, err)
			}
			if string(raw) != tc.want {
				t.Errorf("json.Marshal(%s) = %s, want %s", tc.got, raw, tc.want)
			}
			if !json.Valid(raw) {
				t.Errorf("json.Marshal(%s) produced invalid JSON: %s", tc.got, raw)
			}
		})
	}

	// Embedded in a response struct the values must serialize as unquoted numbers.
	type payload struct {
		PnL    json.Number `json:"realized_pnl"`
		Return json.Number `json:"daily_return"`
	}
	raw, err := json.Marshal(payload{
		PnL:    MoneyJSON(mustDec(t, "1234.5678905")),
		Return: ReturnJSON(mustDec(t, "0.1234567890125")),
	})
	if err != nil {
		t.Fatalf("json.Marshal payload: %v", err)
	}
	want := `{"realized_pnl":1234.567891,"daily_return":0.123456789013}`
	if string(raw) != want {
		t.Errorf("payload JSON = %s, want %s", raw, want)
	}
}
