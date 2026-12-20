package repositories

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// SQL argument helpers. DECIMAL values are bound as strings (the exact
// decimal text), nullable Go pointers become SQL NULL, and timestamps are
// normalized to UTC.

func decArg(d decimal.Decimal) string {
	return d.String()
}

func decPtrArg(d *decimal.Decimal) any {
	if d == nil {
		return nil
	}
	return d.String()
}

func strPtrArg(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func timeArg(t time.Time) time.Time {
	return t.UTC()
}

func timePtrArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC()
}

// timeOrNilArg returns nil for the zero time so a COALESCE(?, CURRENT_TIMESTAMP(3))
// expression can fall back to the column default.
func timeOrNilArg(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC()
}

func dateArg(d core.Date) string {
	return string(d)
}

func datePtrArg(d *core.Date) any {
	if d == nil {
		return nil
	}
	return string(*d)
}

func jsonStringsArg(s []string) (any, error) {
	if len(s) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func rawJSONArg(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

func validateDate(d core.Date) error {
	if !d.Valid() {
		return fmt.Errorf("repositories: invalid date %q", d)
	}
	return nil
}

func validateDatePtr(d *core.Date) error {
	if d == nil {
		return nil
	}
	return validateDate(*d)
}

// placeholders returns "(?, ?, ...)" with n question marks.
func placeholders(n int) string {
	if n <= 0 {
		return "()"
	}
	b := make([]byte, 0, n*3)
	b = append(b, '(')
	for i := 0; i < n; i++ {
		if i > 0 {
			b = append(b, ',', ' ')
		}
		b = append(b, '?')
	}
	b = append(b, ')')
	return string(b)
}
