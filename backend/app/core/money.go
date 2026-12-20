package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/shopspring/decimal"
)

// Decimal precision rules (design §3):
//
//   - money, prices and quantities are DECIMAL(20,6): round half-up to 6 dp
//     when persisting to money columns;
//   - returns are DECIMAL(20,12): round half-up to 12 dp when persisting to
//     return columns (tracker_daily.daily_return, exits.realized_r);
//   - arithmetic stays at full decimal.Decimal precision; rounding happens
//     only at persistence and wire-serialization boundaries.
//
// "Half-up" means the standard financial HALF_UP rule: an exact tie is rounded
// away from zero (1.2345675 → 1.234568 and −1.2345675 → −1.234568). This is
// exactly what shopspring/decimal's Round implements, so it is used directly.
const (
	// MoneyPlaces is the decimal scale of money, price and quantity values.
	MoneyPlaces int32 = 6
	// ReturnPlaces is the decimal scale of return values.
	ReturnPlaces int32 = 12
)

// RoundMoney rounds d half-up (away from zero on ties) to 6 decimal places.
func RoundMoney(d decimal.Decimal) decimal.Decimal {
	return d.Round(MoneyPlaces)
}

// RoundReturn rounds d half-up (away from zero on ties) to 12 decimal places.
func RoundReturn(d decimal.Decimal) decimal.Decimal {
	return d.Round(ReturnPlaces)
}

// MoneyJSON returns d rounded to money precision as a JSON number value.
//
// The result marshals as an unquoted JSON number with exact decimal digits
// (for example 1234.5, never 1234.500000) and avoids any float64 conversion,
// so even values beyond float64's exact integer range serialize faithfully.
func MoneyJSON(d decimal.Decimal) json.Number {
	return json.Number(RoundMoney(d).String())
}

// ReturnJSON returns d rounded to return precision as a JSON number value.
func ReturnJSON(d decimal.Decimal) json.Number {
	return json.Number(RoundReturn(d).String())
}

// ParseDecimal parses a decimal string, as scanned from a MySQL DECIMAL column
// (those are read as strings to avoid float drift) or supplied on the wire.
// Surrounding whitespace is ignored; empty and malformed values are rejected.
//
// NULL columns are handled by the caller (scan into sql.NullString and skip
// when not Valid) rather than passed here as an empty string.
func ParseDecimal(s string) (decimal.Decimal, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return decimal.Decimal{}, errors.New("core: parse decimal: empty string")
	}
	d, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Decimal{}, fmt.Errorf("core: parse decimal %q: %w", s, err)
	}
	return d, nil
}
