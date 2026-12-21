package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/middleware"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// Request decoding conventions:
//
//   - Bodies must be a single JSON object; unknown fields are rejected
//     (equivalent to DisallowUnknownFields) with a 400 validation_error naming
//     the field. Malformed JSON, empty bodies and non-object bodies are 400.
//   - Decimal fields accept either a JSON number or a numeric string, parsed
//     exactly with shopspring/decimal (never through float64). Responses emit
//     JSON numbers rounded to 6 dp (money) or 12 dp (returns).
//   - Timestamps accept RFC3339 strings (any offset, normalized to UTC).
//   - PATCH fields distinguish omitted (unchanged) from explicit null (clear
//     nullable fields): an explicit null on a non-nullable field is a 400.

// maxRequestBodyBytes matches the Idempotency middleware's default body cap.
const maxRequestBodyBytes = middleware.DefaultMaxBodyBytes

type bodyMap map[string]json.RawMessage

func fieldError(field, format string, args ...any) *services.ValidationError {
	return &services.ValidationError{Field: field, Message: fmt.Sprintf(format, args...)}
}

func decodeBody(w http.ResponseWriter, r *http.Request, allowed ...string) (bodyMap, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, fieldError("body", "request body must be at most %d bytes", maxRequestBodyBytes)
		}
		return nil, fieldError("body", "failed to read request body")
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, fieldError("body", "request body is required")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, fieldError("body", "invalid JSON body: %v", err)
	}
	if m == nil {
		return nil, fieldError("body", "request body must be a JSON object")
	}
	allowedSet := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		allowedSet[name] = struct{}{}
	}
	if len(allowedSet) > 0 {
		var unknown []string
		for name := range m {
			if _, ok := allowedSet[name]; !ok {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return nil, fieldError(unknown[0], "unknown field %q", unknown[0])
		}
	}
	return bodyMap(m), nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func requireField(m bodyMap, field string) (json.RawMessage, error) {
	raw, ok := m[field]
	if !ok {
		return nil, fieldError(field, "%s is required", field)
	}
	return raw, nil
}

func decodeString(raw json.RawMessage, field string) (string, error) {
	if isJSONNull(raw) {
		return "", fieldError(field, "%s must not be null", field)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fieldError(field, "%s must be a string", field)
	}
	return s, nil
}

func decodeNullableString(raw json.RawMessage, field string) (*string, error) {
	if isJSONNull(raw) {
		return nil, nil
	}
	s, err := decodeString(raw, field)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func decodeDecimal(raw json.RawMessage, field string) (decimal.Decimal, error) {
	if isJSONNull(raw) {
		return decimal.Decimal{}, fieldError(field, "%s must not be null", field)
	}
	text := strings.TrimSpace(string(raw))
	if len(text) > 0 && text[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return decimal.Decimal{}, fieldError(field, "%s must be a number or numeric string", field)
		}
		text = strings.TrimSpace(s)
	}
	if text == "" {
		return decimal.Decimal{}, fieldError(field, "%s must be a number or numeric string", field)
	}
	d, err := decimal.NewFromString(text)
	if err != nil {
		return decimal.Decimal{}, fieldError(field, "%s must be a valid decimal", field)
	}
	return d, nil
}

func decodeNullableDecimal(raw json.RawMessage, field string) (*decimal.Decimal, error) {
	if isJSONNull(raw) {
		return nil, nil
	}
	d, err := decodeDecimal(raw, field)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func parseTimestamp(s, field string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fieldError(field, "%s must be an RFC3339 timestamp", field)
	}
	return t.UTC(), nil
}

func decodeTime(raw json.RawMessage, field string) (time.Time, error) {
	if isJSONNull(raw) {
		return time.Time{}, fieldError(field, "%s must not be null", field)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return time.Time{}, fieldError(field, "%s must be an RFC3339 timestamp", field)
	}
	return parseTimestamp(s, field)
}

func decodeNullableTime(raw json.RawMessage, field string) (*time.Time, error) {
	if isJSONNull(raw) {
		return nil, nil
	}
	t, err := decodeTime(raw, field)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func decodeBool(raw json.RawMessage, field string) (bool, error) {
	if isJSONNull(raw) {
		return false, fieldError(field, "%s must not be null", field)
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, fieldError(field, "%s must be true or false", field)
	}
	return b, nil
}

func decodeStringSlice(raw json.RawMessage, field string) ([]string, error) {
	if isJSONNull(raw) {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fieldError(field, "%s must be an array of strings", field)
	}
	return out, nil
}

// --- tracker requests ---

var trackerUpsertFields = []string{
	"mode", "name", "strategy_name", "run_id", "broker_account",
	"base_currency", "started_at", "ended_at", "meta",
}

func parseTrackerUpsert(m bodyMap) (services.TrackerInput, error) {
	var in services.TrackerInput
	if raw, err := requireField(m, "mode"); err != nil {
		return in, err
	} else if s, err := decodeString(raw, "mode"); err != nil {
		return in, err
	} else {
		in.Mode = core.Mode(s)
	}
	if raw, err := requireField(m, "name"); err != nil {
		return in, err
	} else if s, err := decodeString(raw, "name"); err != nil {
		return in, err
	} else {
		in.Name = s
	}
	if raw, ok := m["strategy_name"]; ok {
		v, err := decodeNullableString(raw, "strategy_name")
		if err != nil {
			return in, err
		}
		in.StrategyName = v
	}
	if raw, ok := m["run_id"]; ok {
		v, err := decodeNullableString(raw, "run_id")
		if err != nil {
			return in, err
		}
		in.RunID = v
	}
	if raw, ok := m["broker_account"]; ok {
		v, err := decodeNullableString(raw, "broker_account")
		if err != nil {
			return in, err
		}
		in.BrokerAccount = v
	}
	if raw, ok := m["base_currency"]; ok {
		v, err := decodeString(raw, "base_currency")
		if err != nil {
			return in, err
		}
		in.BaseCurrency = v
	}
	if raw, err := requireField(m, "started_at"); err != nil {
		return in, err
	} else if t, err := decodeTime(raw, "started_at"); err != nil {
		return in, err
	} else {
		in.StartedAt = t
	}
	if raw, ok := m["ended_at"]; ok {
		t, err := decodeNullableTime(raw, "ended_at")
		if err != nil {
			return in, err
		}
		in.EndedAt = t
	}
	if raw, ok := m["meta"]; ok && !isJSONNull(raw) {
		in.Meta = append(json.RawMessage(nil), raw...)
	}
	return in, nil
}

var trackerPatchFields = []string{"notes", "tags", "archived"}

func parseTrackerPatch(m bodyMap) (services.TrackerPatch, error) {
	var p services.TrackerPatch
	if raw, ok := m["notes"]; ok {
		v, err := decodeNullableString(raw, "notes")
		if err != nil {
			return p, err
		}
		p.Notes = services.Some(v)
	}
	if raw, ok := m["tags"]; ok {
		v, err := decodeStringSlice(raw, "tags")
		if err != nil {
			return p, err
		}
		p.Tags = services.Some(v)
	}
	if raw, ok := m["archived"]; ok {
		v, err := decodeBool(raw, "archived")
		if err != nil {
			return p, err
		}
		p.Archived = services.Some(v)
	}
	return p, nil
}

// --- entry requests ---

var entryCreateFields = []string{
	"symbol", "side", "quantity", "price", "executed_at", "commission",
	"stop_loss", "take_profit", "order_ref", "external_id", "source",
	"notes", "tags",
}

func parseEntryCreate(m bodyMap) (services.CreateEntryInput, error) {
	var in services.CreateEntryInput
	raw, err := requireField(m, "symbol")
	if err != nil {
		return in, err
	}
	if in.Symbol, err = decodeString(raw, "symbol"); err != nil {
		return in, err
	}
	raw, err = requireField(m, "side")
	if err != nil {
		return in, err
	}
	if s, err := decodeString(raw, "side"); err != nil {
		return in, err
	} else {
		in.Side = core.Side(s)
	}
	raw, err = requireField(m, "quantity")
	if err != nil {
		return in, err
	}
	if in.Quantity, err = decodeDecimal(raw, "quantity"); err != nil {
		return in, err
	}
	raw, err = requireField(m, "price")
	if err != nil {
		return in, err
	}
	if in.Price, err = decodeDecimal(raw, "price"); err != nil {
		return in, err
	}
	raw, err = requireField(m, "executed_at")
	if err != nil {
		return in, err
	}
	if in.ExecutedAt, err = decodeTime(raw, "executed_at"); err != nil {
		return in, err
	}
	if raw, ok := m["commission"]; ok {
		if in.Commission, err = decodeDecimal(raw, "commission"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["stop_loss"]; ok {
		if in.InitialSL, err = decodeNullableDecimal(raw, "stop_loss"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["take_profit"]; ok {
		if in.InitialTP, err = decodeNullableDecimal(raw, "take_profit"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["order_ref"]; ok {
		if in.OrderRef, err = decodeNullableString(raw, "order_ref"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["external_id"]; ok {
		if in.ExternalID, err = decodeNullableString(raw, "external_id"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["source"]; ok {
		s, err := decodeString(raw, "source")
		if err != nil {
			return in, err
		}
		in.Source = core.Source(s)
	}
	if raw, ok := m["notes"]; ok {
		if in.Notes, err = decodeNullableString(raw, "notes"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["tags"]; ok {
		if in.Tags, err = decodeStringSlice(raw, "tags"); err != nil {
			return in, err
		}
	}
	return in, nil
}

var entryPatchFields = []string{
	"price", "quantity", "commission", "executed_at", "symbol", "side",
	"notes", "tags", "stop_loss", "take_profit", "initial_sl", "initial_tp",
}

func parseEntryPatch(m bodyMap) (services.EntryPatch, error) {
	var p services.EntryPatch
	var err error
	if raw, ok := m["price"]; ok {
		v, err := decodeDecimal(raw, "price")
		if err != nil {
			return p, err
		}
		p.Price = services.Some(v)
	}
	if raw, ok := m["quantity"]; ok {
		v, err := decodeDecimal(raw, "quantity")
		if err != nil {
			return p, err
		}
		p.Quantity = services.Some(v)
	}
	if raw, ok := m["commission"]; ok {
		v, err := decodeDecimal(raw, "commission")
		if err != nil {
			return p, err
		}
		p.Commission = services.Some(v)
	}
	if raw, ok := m["executed_at"]; ok {
		v, err := decodeTime(raw, "executed_at")
		if err != nil {
			return p, err
		}
		p.ExecutedAt = services.Some(v)
	}
	if raw, ok := m["symbol"]; ok {
		v, err := decodeString(raw, "symbol")
		if err != nil {
			return p, err
		}
		p.Symbol = services.Some(v)
	}
	if raw, ok := m["side"]; ok {
		v, err := decodeString(raw, "side")
		if err != nil {
			return p, err
		}
		p.Side = services.Some(core.Side(v))
	}
	if raw, ok := m["notes"]; ok {
		v, err := decodeNullableString(raw, "notes")
		if err != nil {
			return p, err
		}
		p.Notes = services.Some(v)
	}
	if raw, ok := m["tags"]; ok {
		v, err := decodeStringSlice(raw, "tags")
		if err != nil {
			return p, err
		}
		p.Tags = services.Some(v)
	}
	if raw, ok := m["stop_loss"]; ok {
		v, err := decodeNullableDecimal(raw, "stop_loss")
		if err != nil {
			return p, err
		}
		p.StopLoss = services.Some(v)
	}
	if raw, ok := m["take_profit"]; ok {
		v, err := decodeNullableDecimal(raw, "take_profit")
		if err != nil {
			return p, err
		}
		p.TakeProfit = services.Some(v)
	}
	if raw, ok := m["initial_sl"]; ok {
		v, err := decodeNullableDecimal(raw, "initial_sl")
		if err != nil {
			return p, err
		}
		p.InitialSL = services.Some(v)
	}
	if raw, ok := m["initial_tp"]; ok {
		v, err := decodeNullableDecimal(raw, "initial_tp")
		if err != nil {
			return p, err
		}
		p.InitialTP = services.Some(v)
	}
	if err != nil {
		return p, err
	}
	return p, nil
}

// --- exit requests ---

var exitCreateFields = []string{
	"quantity", "price", "executed_at", "commission", "external_id",
	"entry_id", "order_ref", "symbol", "reason", "notes", "source",
}

func parseExitCreate(m bodyMap) (services.CreateExitInput, error) {
	var in services.CreateExitInput
	var err error
	raw, err := requireField(m, "quantity")
	if err != nil {
		return in, err
	}
	if in.Quantity, err = decodeDecimal(raw, "quantity"); err != nil {
		return in, err
	}
	raw, err = requireField(m, "price")
	if err != nil {
		return in, err
	}
	if in.Price, err = decodeDecimal(raw, "price"); err != nil {
		return in, err
	}
	raw, err = requireField(m, "executed_at")
	if err != nil {
		return in, err
	}
	if in.ExecutedAt, err = decodeTime(raw, "executed_at"); err != nil {
		return in, err
	}
	if raw, ok := m["commission"]; ok {
		if in.Commission, err = decodeDecimal(raw, "commission"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["external_id"]; ok {
		if in.ExternalID, err = decodeNullableString(raw, "external_id"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["entry_id"]; ok {
		v, err := decodeNullableString(raw, "entry_id")
		if err != nil {
			return in, err
		}
		if v != nil {
			in.EntryID = *v
		}
	}
	if raw, ok := m["order_ref"]; ok {
		v, err := decodeNullableString(raw, "order_ref")
		if err != nil {
			return in, err
		}
		if v != nil {
			in.OrderRef = *v
		}
	}
	if raw, ok := m["symbol"]; ok {
		v, err := decodeNullableString(raw, "symbol")
		if err != nil {
			return in, err
		}
		if v != nil {
			in.Symbol = *v
		}
	}
	if raw, ok := m["reason"]; ok {
		v, err := decodeNullableString(raw, "reason")
		if err != nil {
			return in, err
		}
		if v != nil {
			r := core.ExitReason(*v)
			in.Reason = &r
		}
	}
	if raw, ok := m["notes"]; ok {
		if in.Notes, err = decodeNullableString(raw, "notes"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["source"]; ok {
		s, err := decodeString(raw, "source")
		if err != nil {
			return in, err
		}
		in.Source = core.Source(s)
	}
	return in, nil
}

var exitPatchFields = []string{"price", "quantity", "commission", "executed_at", "reason", "notes"}

func parseExitPatch(m bodyMap) (services.ExitPatch, error) {
	var p services.ExitPatch
	if raw, ok := m["price"]; ok {
		v, err := decodeDecimal(raw, "price")
		if err != nil {
			return p, err
		}
		p.Price = services.Some(v)
	}
	if raw, ok := m["quantity"]; ok {
		v, err := decodeDecimal(raw, "quantity")
		if err != nil {
			return p, err
		}
		p.Quantity = services.Some(v)
	}
	if raw, ok := m["commission"]; ok {
		v, err := decodeDecimal(raw, "commission")
		if err != nil {
			return p, err
		}
		p.Commission = services.Some(v)
	}
	if raw, ok := m["executed_at"]; ok {
		v, err := decodeTime(raw, "executed_at")
		if err != nil {
			return p, err
		}
		p.ExecutedAt = services.Some(v)
	}
	if raw, ok := m["reason"]; ok {
		v, err := decodeString(raw, "reason")
		if err != nil {
			return p, err
		}
		p.Reason = services.Some(core.ExitReason(v))
	}
	if raw, ok := m["notes"]; ok {
		v, err := decodeNullableString(raw, "notes")
		if err != nil {
			return p, err
		}
		p.Notes = services.Some(v)
	}
	return p, nil
}

// --- analytics read-request parsing ---

// parseDateValue parses a date-range query value for the analytics endpoints.
// It accepts either a YYYY-MM-DD calendar date (used as-is) or an RFC3339
// timestamp, whose America/New_York calendar date is used. Empty input returns
// the zero Date.
func parseDateValue(raw, field string) (core.Date, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if d := core.Date(s); d.Valid() {
		return d, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return core.Date(t.In(services.NewYorkLocation()).Format(core.DateLayout)), nil
	}
	return "", fieldError(field, "%s must be a YYYY-MM-DD date or RFC3339 timestamp", field)
}

func parseDateQuery(r *http.Request, name string) (core.Date, error) {
	return parseDateValue(r.URL.Query().Get(name), name)
}

func parseDateRangeQuery(r *http.Request) (core.DateRange, error) {
	from, err := parseDateQuery(r, "from")
	if err != nil {
		return core.DateRange{}, err
	}
	to, err := parseDateQuery(r, "to")
	if err != nil {
		return core.DateRange{}, err
	}
	if from != "" && to != "" && from > to {
		return core.DateRange{}, fieldError("to", "to must be on or after from")
	}
	return core.DateRange{From: from, To: to}, nil
}

func parseTradeFilter(r *http.Request) (services.TradeFilter, error) {
	var filter services.TradeFilter
	q := r.URL.Query()
	if raw := strings.TrimSpace(q.Get("symbol")); raw != "" {
		filter.Symbol = strings.ToUpper(raw)
	}
	if raw := strings.TrimSpace(q.Get("side")); raw != "" {
		side := core.Side(strings.ToUpper(raw))
		if !side.Valid() {
			return filter, fieldError("side", "side must be LONG or SHORT")
		}
		filter.Side = side
	}
	if raw := strings.TrimSpace(q.Get("reason")); raw != "" {
		reason := core.ExitReason(strings.ToUpper(raw))
		if !reason.Valid() {
			return filter, fieldError("reason", "reason must be SL, TP, MANUAL or UNKNOWN")
		}
		filter.Reason = reason
	}
	if raw := strings.TrimSpace(q.Get("status")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			p := strings.ToUpper(strings.TrimSpace(part))
			if p == "" {
				continue
			}
			st := core.EntryStatus(p)
			if !st.Valid() {
				return filter, fieldError("status", "status must be CLOSED, OPEN or PARTIALLY_CLOSED")
			}
			filter.Statuses = append(filter.Statuses, st)
		}
	}
	rng, err := parseDateRangeQuery(r)
	if err != nil {
		return filter, err
	}
	filter.From = rng.From
	filter.To = rng.To
	return filter, nil
}

// --- cash flow requests ---

var cashFlowCreateFields = []string{"type", "amount", "occurred_at", "note", "symbol", "external_id"}

func parseCashFlowCreate(m bodyMap) (services.CreateCashFlowInput, error) {
	var in services.CreateCashFlowInput
	var err error
	raw, err := requireField(m, "type")
	if err != nil {
		return in, err
	}
	s, err := decodeString(raw, "type")
	if err != nil {
		return in, err
	}
	in.Type = core.CashFlowType(s)
	raw, err = requireField(m, "amount")
	if err != nil {
		return in, err
	}
	if in.Amount, err = decodeDecimal(raw, "amount"); err != nil {
		return in, err
	}
	raw, err = requireField(m, "occurred_at")
	if err != nil {
		return in, err
	}
	if in.OccurredAt, err = decodeTime(raw, "occurred_at"); err != nil {
		return in, err
	}
	if raw, ok := m["note"]; ok {
		if in.Note, err = decodeNullableString(raw, "note"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["symbol"]; ok {
		if in.Symbol, err = decodeNullableString(raw, "symbol"); err != nil {
			return in, err
		}
	}
	if raw, ok := m["external_id"]; ok {
		if in.ExternalID, err = decodeNullableString(raw, "external_id"); err != nil {
			return in, err
		}
	}
	return in, nil
}

var cashFlowPatchFields = []string{"type", "amount", "occurred_at", "symbol", "note"}

func parseCashFlowPatch(m bodyMap) (services.CashFlowPatch, error) {
	var p services.CashFlowPatch
	if raw, ok := m["type"]; ok {
		s, err := decodeString(raw, "type")
		if err != nil {
			return p, err
		}
		p.Type = services.Some(core.CashFlowType(s))
	}
	if raw, ok := m["amount"]; ok {
		v, err := decodeDecimal(raw, "amount")
		if err != nil {
			return p, err
		}
		p.Amount = services.Some(v)
	}
	if raw, ok := m["occurred_at"]; ok {
		v, err := decodeTime(raw, "occurred_at")
		if err != nil {
			return p, err
		}
		p.OccurredAt = services.Some(v)
	}
	if raw, ok := m["symbol"]; ok {
		v, err := decodeNullableString(raw, "symbol")
		if err != nil {
			return p, err
		}
		p.Symbol = services.Some(v)
	}
	if raw, ok := m["note"]; ok {
		v, err := decodeNullableString(raw, "note")
		if err != nil {
			return p, err
		}
		p.Note = services.Some(v)
	}
	return p, nil
}
