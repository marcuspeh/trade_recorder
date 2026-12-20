package models

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// ScanRow is implemented by *sql.Row and *sql.Rows.
type ScanRow interface {
	Scan(dest ...any) error
}

// Decimal converts a non-NULL DECIMAL column scanned into sql.NullString
// using core.ParseDecimal. MySQL DECIMAL values are read as strings to avoid
// float drift; a NULL in a NOT NULL column is reported as an error.
func Decimal(ns sql.NullString) (decimal.Decimal, error) {
	if !ns.Valid {
		return decimal.Decimal{}, fmt.Errorf("models: unexpected NULL decimal")
	}
	return core.ParseDecimal(ns.String)
}

// DecimalPtr converts a nullable DECIMAL column; NULL becomes nil.
func DecimalPtr(ns sql.NullString) (*decimal.Decimal, error) {
	if !ns.Valid {
		return nil, nil
	}
	d, err := core.ParseDecimal(ns.String)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// StringPtr converts a nullable string column.
func StringPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	s := ns.String
	return &s
}

// TimeUTC normalizes a DATETIME value to UTC. The driver DSN sets loc=UTC,
// so this is a no-op for values read from MySQL and a safety net otherwise.
func TimeUTC(t time.Time) time.Time {
	return t.UTC()
}

// TimePtr converts a nullable DATETIME column to a UTC pointer.
func TimePtr(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	t := nt.Time.UTC()
	return &t
}

// Date converts a scanned MySQL DATE value to core.Date.
//
// With parseTime=true the MySQL driver yields a UTC midnight time.Time for
// DATE columns; []byte/string forms are also accepted (for example from
// aggregate expressions such as MAX(trade_date)). The time-of-day part is
// discarded: a DATE is a calendar date, not an instant.
func Date(v any) (core.Date, error) {
	switch x := v.(type) {
	case time.Time:
		return core.Date(x.Format(core.DateLayout)), nil
	case []byte:
		return parseDateString(string(x))
	case string:
		return parseDateString(x)
	default:
		return "", fmt.Errorf("models: cannot scan %T as date", v)
	}
}

// DatePtr is Date for a nullable DATE column; NULL becomes nil.
func DatePtr(v any) (*core.Date, error) {
	if v == nil {
		return nil, nil
	}
	if b, ok := v.([]byte); ok && len(strings.TrimSpace(string(b))) == 0 {
		return nil, nil
	}
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
		return nil, nil
	}
	d, err := Date(v)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func parseDateString(s string) (core.Date, error) {
	s = strings.TrimSpace(s)
	// Accept "YYYY-MM-DD", "YYYY-MM-DD HH:MM:SS" and RFC 3339 forms by keeping
	// the leading calendar date.
	if len(s) > len(core.DateLayout) && (s[len(core.DateLayout)] == ' ' || s[len(core.DateLayout)] == 'T') {
		s = s[:len(core.DateLayout)]
	}
	d := core.Date(s)
	if !d.Valid() {
		return "", fmt.Errorf("models: invalid date %q", s)
	}
	return d, nil
}

// JSONStrings decodes a JSON array of strings (entries.tags, tracker_daily.flags
// and similar). NULL or empty input becomes nil.
func JSONStrings(raw []byte) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("models: decode JSON string array: %w", err)
	}
	return out, nil
}

// RawJSON returns a copy of raw JSON bytes (meta, audit before/after,
// idempotency response_body). NULL or empty input becomes nil.
func RawJSON(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out
}
