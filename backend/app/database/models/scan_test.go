package models

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

func TestDecimal(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		got, err := Decimal(sql.NullString{String: " 123.450000 ", Valid: true})
		if err != nil {
			t.Fatalf("Decimal: %v", err)
		}
		if want := decimal.RequireFromString("123.45"); !got.Equal(want) {
			t.Errorf("Decimal = %s, want %s", got, want)
		}
	})

	t.Run("null rejected", func(t *testing.T) {
		if _, err := Decimal(sql.NullString{}); err == nil {
			t.Fatal("Decimal(NULL) succeeded, want error")
		}
	})

	t.Run("malformed rejected", func(t *testing.T) {
		_, err := Decimal(sql.NullString{String: "12.3.4", Valid: true})
		if err == nil || !strings.Contains(err.Error(), "parse decimal") {
			t.Fatalf("Decimal(malformed) error = %v, want parse error", err)
		}
	})
}

func TestDecimalPtr(t *testing.T) {
	if got, err := DecimalPtr(sql.NullString{}); err != nil || got != nil {
		t.Errorf("DecimalPtr(NULL) = %v, %v; want nil, nil", got, err)
	}
	got, err := DecimalPtr(sql.NullString{String: "-0.000001", Valid: true})
	if err != nil {
		t.Fatalf("DecimalPtr: %v", err)
	}
	if want := decimal.RequireFromString("-0.000001"); got == nil || !got.Equal(want) {
		t.Errorf("DecimalPtr = %v, want %s", got, want)
	}
	if _, err := DecimalPtr(sql.NullString{String: "abc", Valid: true}); err == nil {
		t.Error("DecimalPtr(malformed) succeeded, want error")
	}
}

func TestStringPtr(t *testing.T) {
	if got := StringPtr(sql.NullString{}); got != nil {
		t.Errorf("StringPtr(NULL) = %q, want nil", *got)
	}
	got := StringPtr(sql.NullString{String: "hello", Valid: true})
	if got == nil || *got != "hello" {
		t.Errorf("StringPtr = %v, want hello", got)
	}
}

func TestTimePtr(t *testing.T) {
	if got := TimePtr(sql.NullTime{}); got != nil {
		t.Errorf("TimePtr(NULL) = %v, want nil", got)
	}
	loc := time.FixedZone("UTC+5", 5*3600)
	src := time.Date(2026, 12, 20, 10, 0, 0, 0, loc)
	got := TimePtr(sql.NullTime{Time: src, Valid: true})
	if got == nil {
		t.Fatal("TimePtr = nil")
	}
	if got.Location() != time.UTC {
		t.Errorf("location = %v, want UTC", got.Location())
	}
	if !got.Equal(src) {
		t.Errorf("TimePtr = %v, want instant %v", got, src)
	}
}

func TestTimeUTC(t *testing.T) {
	loc := time.FixedZone("UTC-4", -4*3600)
	src := time.Date(2026, 12, 20, 10, 0, 0, 0, loc)
	got := TimeUTC(src)
	if got.Location() != time.UTC || !got.Equal(src) {
		t.Errorf("TimeUTC = %v (%v), want UTC instant %v", got, got.Location(), src)
	}
}

func TestDate(t *testing.T) {
	utcMidnight := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		in   any
		want core.Date
	}{
		{"time.Time from parseTime", utcMidnight, "2026-01-15"},
		{"string", "2026-01-15", "2026-01-15"},
		{"bytes", []byte("2026-01-15"), "2026-01-15"},
		{"datetime string", "2026-01-15 00:00:00", "2026-01-15"},
		{"rfc3339 string", "2026-01-15T00:00:00Z", "2026-01-15"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Date(tc.in)
			if err != nil {
				t.Fatalf("Date(%v): %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("Date(%v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	t.Run("invalid values", func(t *testing.T) {
		for _, in := range []any{"2026-13-40", "not-a-date", int64(1), nil} {
			if _, err := Date(in); err == nil {
				t.Errorf("Date(%v) succeeded, want error", in)
			}
		}
	})
}

func TestDatePtr(t *testing.T) {
	for _, in := range []any{nil, "", []byte("")} {
		got, err := DatePtr(in)
		if err != nil || got != nil {
			t.Errorf("DatePtr(%#v) = %v, %v; want nil, nil", in, got, err)
		}
	}
	got, err := DatePtr(time.Date(2026, 2, 3, 0, 0, 0, 0, time.UTC))
	if err != nil || got == nil || *got != "2026-02-03" {
		t.Errorf("DatePtr(date) = %v, %v; want 2026-02-03", got, err)
	}
	if _, err := DatePtr("bad"); err == nil {
		t.Error("DatePtr(bad) succeeded, want error")
	}
}

func TestJSONStrings(t *testing.T) {
	for _, in := range [][]byte{nil, {}} {
		got, err := JSONStrings(in)
		if err != nil || got != nil {
			t.Errorf("JSONStrings(%v) = %v, %v; want nil, nil", in, got, err)
		}
	}
	got, err := JSONStrings([]byte(`["trend","earnings"]`))
	if err != nil || len(got) != 2 || got[0] != "trend" || got[1] != "earnings" {
		t.Errorf("JSONStrings = %v, %v; want [trend earnings]", got, err)
	}
	if got, err := JSONStrings([]byte("null")); err != nil || got != nil {
		t.Errorf("JSONStrings(null) = %v, %v; want nil, nil", got, err)
	}
	if _, err := JSONStrings([]byte(`{"not":"array"}`)); err == nil {
		t.Error("JSONStrings(object) succeeded, want error")
	}
}

func TestRawJSON(t *testing.T) {
	if got := RawJSON(nil); got != nil {
		t.Errorf("RawJSON(nil) = %v, want nil", got)
	}
	if got := RawJSON([]byte{}); got != nil {
		t.Errorf("RawJSON(empty) = %v, want nil", got)
	}
	src := []byte(`{"a":1}`)
	got := RawJSON(src)
	if string(got) != string(src) {
		t.Errorf("RawJSON = %s, want %s", got, src)
	}
	src[0] = '['
	if string(got) != `{"a":1}` {
		t.Errorf("RawJSON did not copy input: %s", got)
	}
	if !json.Valid(got) {
		t.Errorf("RawJSON = %s, not valid JSON", got)
	}
}
