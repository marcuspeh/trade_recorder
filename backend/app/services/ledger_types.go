package services

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// Entity types recorded in audit_log.entity_type.
const (
	EntityTracker  = "tracker"
	EntityEntry    = "entry"
	EntityExit     = "exit"
	EntityCashFlow = "cash_flow"
)

// Optional distinguishes an omitted patch field (Set == false) from a field
// explicitly set to a value (Set == true), including explicit null for pointer
// payloads such as *decimal.Decimal or *string. Use Some to build one.
type Optional[T any] struct {
	Set   bool
	Value T
}

// Some returns a set Optional holding v.
func Some[T any](v T) Optional[T] {
	return Optional[T]{Set: true, Value: v}
}

// TrackerInput is the framework-owned metadata of a tracker upsert
// (PUT /trackers/{key}). User-owned fields (notes, tags, archived) are never
// overwritten by an upsert.
type TrackerInput struct {
	Mode          core.Mode
	Name          string
	StrategyName  *string
	RunID         *string
	BrokerAccount *string
	BaseCurrency  string
	StartedAt     time.Time
	EndedAt       *time.Time
	Meta          json.RawMessage
}

// TrackerPatch updates user-owned tracker fields. Omitted (unset) fields are
// left unchanged.
type TrackerPatch struct {
	Notes    Optional[*string]
	Tags     Optional[[]string]
	Archived Optional[bool]
}

// CreateEntryInput is the caller-supplied fields of an entry fill
// (POST /trackers/{id}/entries). When Source is empty, framework writes
// inherit the tracker mode (live/backtest) and api/ui writes default to manual.
type CreateEntryInput struct {
	core.EntryInput
	OrderRef   *string
	ExternalID *string
	Source     core.Source
	Notes      *string
	Tags       []string
}

// EntryPatch corrects an entry (PATCH /entries/{id}). Omitted (unset) fields
// are left unchanged. StopLoss/TakeProfit write the current levels; InitialSL/
// InitialTP apply the initial-level correction rule (design §5.5).
type EntryPatch struct {
	Price      Optional[decimal.Decimal]
	Quantity   Optional[decimal.Decimal]
	Commission Optional[decimal.Decimal]
	ExecutedAt Optional[time.Time]
	Symbol     Optional[string]
	Side       Optional[core.Side]
	Notes      Optional[*string]
	Tags       Optional[[]string]
	StopLoss   Optional[*decimal.Decimal]
	TakeProfit Optional[*decimal.Decimal]
	InitialSL  Optional[*decimal.Decimal]
	InitialTP  Optional[*decimal.Decimal]
}

// EntryDetail is the result of GetEntry: the entry, its active exit
// allocations, its SL/TP history and realized totals. RealizedPnL is the sum
// of active exit allocation PnLs; RealizedR is the trade R-multiple per PRD
// §6.4 (total realized PnL / (|entry.price − initial_sl| × entry.quantity),
// nil when initial_sl is nil or |entry.price − initial_sl| == 0).
type EntryDetail struct {
	Entry       core.Entry
	Exits       []core.Exit
	History     []core.EntrySLTPHistory
	RealizedPnL decimal.Decimal
	RealizedR   *decimal.Decimal
}

// CreateExitInput is the caller-supplied fields of an exit fill
// (POST /trackers/{id}/exits). EntryID, OrderRef and Symbol form the matching
// rule (first non-empty wins, core.MatchRule). When Source is empty, framework
// writes inherit the tracker mode (live/backtest) and api/ui writes default to
// manual. Commission is the fill's total commission, allocated across lots.
type CreateExitInput struct {
	core.ExitInput
	EntryID    string
	OrderRef   string
	Symbol     string
	ExternalID *string
	Source     core.Source
	Notes      *string
}

// ExitPatch corrects an exit allocation (PATCH /exits/{id}). Omitted (unset)
// fields are left unchanged. A supplied Reason sets reason_source = MANUAL;
// otherwise the stored reason is never re-inferred.
type ExitPatch struct {
	Price      Optional[decimal.Decimal]
	Quantity   Optional[decimal.Decimal]
	Commission Optional[decimal.Decimal]
	ExecutedAt Optional[time.Time]
	Reason     Optional[core.ExitReason]
	Notes      Optional[*string]
}

// CreateCashFlowInput is the caller-supplied fields of a cash flow
// (POST /trackers/{id}/cash-flows). Amount sign rules are applied by
// core.ValidateCashFlowInput.
type CreateCashFlowInput struct {
	core.CashFlowInput
	Symbol     *string
	ExternalID *string
	Note       *string
}

// CashFlowPatch edits a cash flow (PATCH /cash-flows/{id}). Omitted (unset)
// fields are left unchanged; the combined result is re-validated with
// core.ValidateCashFlowInput.
type CashFlowPatch struct {
	Type       Optional[core.CashFlowType]
	Amount     Optional[decimal.Decimal]
	OccurredAt Optional[time.Time]
	Symbol     Optional[*string]
	Note       Optional[*string]
}

// --- validation / normalization helpers ---

func validateTimestamp(field string, ts, now time.Time) error {
	if ts.IsZero() {
		return validationError(field, "timestamp is required")
	}
	if ts.After(now.Add(core.MaxFutureSkew)) {
		return validationError(field, fmt.Sprintf("timestamp is too far in the future (max %s ahead)", core.MaxFutureSkew))
	}
	return nil
}

// normalizeTime stores timestamps at DATETIME(3) millisecond precision in UTC
// so values written to MySQL and values compared for idempotent replays agree.
func normalizeTime(t time.Time) time.Time {
	return t.UTC().Round(time.Millisecond)
}

// normalizeOptionalTrimmed trims a nullable identifier such as external_id or
// order_ref; empty becomes nil.
func normalizeOptionalTrimmed(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	if v == "" {
		return nil
	}
	return &v
}

func normalizeSymbol(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

func normalizeCashFlowSymbol(p *string) *string {
	if p == nil {
		return nil
	}
	v := normalizeSymbol(*p)
	if v == "" {
		return nil
	}
	return &v
}

func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	out := make([]string, len(tags))
	copy(out, tags)
	return out
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneDecPtr(p *decimal.Decimal) *decimal.Decimal {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneTimePtr(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func decPtrEqual(a, b *decimal.Decimal) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func strPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func cloneTracker(t core.Tracker) core.Tracker {
	t.StrategyName = cloneStringPtr(t.StrategyName)
	t.RunID = cloneStringPtr(t.RunID)
	t.BrokerAccount = cloneStringPtr(t.BrokerAccount)
	if t.Meta != nil {
		t.Meta = append(json.RawMessage(nil), t.Meta...)
	}
	t.Notes = cloneStringPtr(t.Notes)
	t.Tags = normalizeTags(t.Tags)
	t.EndedAt = cloneTimePtr(t.EndedAt)
	if t.ValuationDirtyFrom != nil {
		v := *t.ValuationDirtyFrom
		t.ValuationDirtyFrom = &v
	}
	return t
}

func cloneEntry(e core.Entry) core.Entry {
	e.ExternalID = cloneStringPtr(e.ExternalID)
	e.OrderRef = cloneStringPtr(e.OrderRef)
	e.InitialSL = cloneDecPtr(e.InitialSL)
	e.InitialTP = cloneDecPtr(e.InitialTP)
	e.CurrentSL = cloneDecPtr(e.CurrentSL)
	e.CurrentTP = cloneDecPtr(e.CurrentTP)
	e.Notes = cloneStringPtr(e.Notes)
	e.Tags = normalizeTags(e.Tags)
	e.DeletedAt = cloneTimePtr(e.DeletedAt)
	return e
}

func cloneExit(e core.Exit) core.Exit {
	e.ExternalID = cloneStringPtr(e.ExternalID)
	e.RealizedR = cloneDecPtr(e.RealizedR)
	e.Notes = cloneStringPtr(e.Notes)
	e.DeletedAt = cloneTimePtr(e.DeletedAt)
	return e
}

func cloneCashFlow(cf core.CashFlow) core.CashFlow {
	cf.Symbol = cloneStringPtr(cf.Symbol)
	cf.ExternalID = cloneStringPtr(cf.ExternalID)
	cf.Note = cloneStringPtr(cf.Note)
	cf.DeletedAt = cloneTimePtr(cf.DeletedAt)
	return cf
}

func cloneHistory(h core.EntrySLTPHistory) core.EntrySLTPHistory {
	h.OldPrice = cloneDecPtr(h.OldPrice)
	h.NewPrice = cloneDecPtr(h.NewPrice)
	return h
}

func normalizeNullablePrice(field string, p *decimal.Decimal) (*decimal.Decimal, error) {
	if p == nil {
		return nil, nil
	}
	v := core.RoundMoney(*p)
	if !v.IsPositive() {
		return nil, validationError(field, "price must be > 0")
	}
	return &v, nil
}

func normalizeEntryPatch(p EntryPatch, now time.Time) (EntryPatch, error) {
	if p.Price.Set {
		v := core.RoundMoney(p.Price.Value)
		if !v.IsPositive() {
			return EntryPatch{}, validationError("price", "price must be > 0")
		}
		p.Price.Value = v
	}
	if p.Quantity.Set {
		v := core.RoundMoney(p.Quantity.Value)
		if !v.IsPositive() {
			return EntryPatch{}, validationError("quantity", "quantity must be > 0")
		}
		p.Quantity.Value = v
	}
	if p.Commission.Set {
		v := core.RoundMoney(p.Commission.Value)
		if v.IsNegative() {
			return EntryPatch{}, validationError("commission", "commission must be >= 0")
		}
		p.Commission.Value = v
	}
	if p.ExecutedAt.Set {
		if err := validateTimestamp("executed_at", p.ExecutedAt.Value, now); err != nil {
			return EntryPatch{}, err
		}
		p.ExecutedAt.Value = normalizeTime(p.ExecutedAt.Value)
	}
	if p.Symbol.Set {
		v := normalizeSymbol(p.Symbol.Value)
		if v == "" {
			return EntryPatch{}, validationError("symbol", "symbol is required")
		}
		p.Symbol.Value = v
	}
	if p.Side.Set && !p.Side.Value.Valid() {
		return EntryPatch{}, validationError("side", "side must be LONG or SHORT")
	}
	if p.StopLoss.Set {
		v, err := normalizeNullablePrice("stop_loss", p.StopLoss.Value)
		if err != nil {
			return EntryPatch{}, err
		}
		p.StopLoss.Value = v
	}
	if p.TakeProfit.Set {
		v, err := normalizeNullablePrice("take_profit", p.TakeProfit.Value)
		if err != nil {
			return EntryPatch{}, err
		}
		p.TakeProfit.Value = v
	}
	if p.InitialSL.Set {
		v, err := normalizeNullablePrice("initial_sl", p.InitialSL.Value)
		if err != nil {
			return EntryPatch{}, err
		}
		p.InitialSL.Value = v
	}
	if p.InitialTP.Set {
		v, err := normalizeNullablePrice("initial_tp", p.InitialTP.Value)
		if err != nil {
			return EntryPatch{}, err
		}
		p.InitialTP.Value = v
	}
	if p.Tags.Set {
		p.Tags.Value = normalizeTags(p.Tags.Value)
	}
	return p, nil
}

func normalizeExitPatch(p ExitPatch, now time.Time) (ExitPatch, error) {
	if p.Price.Set {
		v := core.RoundMoney(p.Price.Value)
		if !v.IsPositive() {
			return ExitPatch{}, validationError("price", "price must be > 0")
		}
		p.Price.Value = v
	}
	if p.Quantity.Set {
		v := core.RoundMoney(p.Quantity.Value)
		if !v.IsPositive() {
			return ExitPatch{}, validationError("quantity", "quantity must be > 0")
		}
		p.Quantity.Value = v
	}
	if p.Commission.Set {
		v := core.RoundMoney(p.Commission.Value)
		if v.IsNegative() {
			return ExitPatch{}, validationError("commission", "commission must be >= 0")
		}
		p.Commission.Value = v
	}
	if p.ExecutedAt.Set {
		if err := validateTimestamp("executed_at", p.ExecutedAt.Value, now); err != nil {
			return ExitPatch{}, err
		}
		p.ExecutedAt.Value = normalizeTime(p.ExecutedAt.Value)
	}
	if p.Reason.Set && !p.Reason.Value.Valid() {
		return ExitPatch{}, validationError("reason", "reason must be SL, TP, MANUAL or UNKNOWN")
	}
	return p, nil
}

// --- request fingerprints for external_id idempotent replay ---
//
// Fingerprints compare the economically relevant normalized request fields
// against the stored row(s) rather than storing a separate request hash (the
// schema has no fingerprint column):
//
//   - Entry: symbol, side, quantity, entry price, entry time, commission,
//     initial_sl, initial_tp. Excluded: external_id (the dedupe key), order_ref,
//     notes, tags, source.
//   - Exit: total allocated quantity, price, exit time, total allocated
//     commission (sum of allocation rows), and reason classification. Match
//     rule (entry_id/order_ref/symbol), notes and source are excluded.
//   - Cash flow: type, normalized signed amount, occurred_at and symbol.
//     Note is excluded.
//
// Any mismatch returns ErrFingerprintMismatch (409).

func entryFingerprintEqual(e core.Entry, in core.EntryInput) bool {
	return e.Symbol == in.Symbol &&
		e.Side == in.Side &&
		e.Quantity.Equal(in.Quantity) &&
		e.EntryPrice.Equal(in.Price) &&
		e.EntryTime.Equal(in.ExecutedAt) &&
		e.Commission.Equal(in.Commission) &&
		decPtrEqual(e.InitialSL, in.InitialSL) &&
		decPtrEqual(e.InitialTP, in.InitialTP)
}

func exitFingerprintEqual(rows []core.Exit, in core.ExitInput) bool {
	if len(rows) == 0 {
		return false
	}
	totalQty := decimal.Zero
	totalCommission := decimal.Zero
	for _, r := range rows {
		if !r.Price.Equal(in.Price) || !r.ExitTime.Equal(in.ExecutedAt) {
			return false
		}
		totalQty = totalQty.Add(r.Quantity)
		totalCommission = totalCommission.Add(r.Commission)
		if in.Reason != nil {
			if r.Reason != *in.Reason || r.ReasonSource == core.ReasonSourceInferred {
				return false
			}
		} else if r.ReasonSource != core.ReasonSourceInferred {
			return false
		}
	}
	return totalQty.Equal(in.Quantity) && totalCommission.Equal(in.Commission)
}

func cashFlowFingerprintEqual(cf core.CashFlow, in core.CashFlowInput, symbol *string) bool {
	return cf.Type == in.Type &&
		cf.Amount.Equal(in.Amount) &&
		cf.OccurredAt.Equal(in.OccurredAt) &&
		strPtrEqual(cf.Symbol, symbol)
}

// --- snapshot helpers (audit_log before/after JSON) ---

func rfc3339Time(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func rfc3339TimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	v := rfc3339Time(*t)
	return &v
}

func moneyNumberPtr(d *decimal.Decimal) *json.Number {
	if d == nil {
		return nil
	}
	n := core.MoneyJSON(*d)
	return &n
}

func returnNumberPtr(d *decimal.Decimal) *json.Number {
	if d == nil {
		return nil
	}
	n := core.ReturnJSON(*d)
	return &n
}

type trackerSnapshot struct {
	ID            string          `json:"id"`
	Key           string          `json:"key"`
	Mode          core.Mode       `json:"mode"`
	Name          string          `json:"name"`
	StrategyName  *string         `json:"strategy_name"`
	RunID         *string         `json:"run_id"`
	BrokerAccount *string         `json:"broker_account"`
	BaseCurrency  string          `json:"base_currency"`
	StartedAt     string          `json:"started_at"`
	EndedAt       *string         `json:"ended_at"`
	Meta          json.RawMessage `json:"meta"`
	Notes         *string         `json:"notes"`
	Tags          []string        `json:"tags"`
	Archived      bool            `json:"archived"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
	LastSeenAt    string          `json:"last_seen_at"`
}

func trackerSnapshotJSON(t core.Tracker) (json.RawMessage, error) {
	b, err := json.Marshal(trackerSnapshot{
		ID:            t.ID,
		Key:           t.Key,
		Mode:          t.Mode,
		Name:          t.Name,
		StrategyName:  t.StrategyName,
		RunID:         t.RunID,
		BrokerAccount: t.BrokerAccount,
		BaseCurrency:  t.BaseCurrency,
		StartedAt:     rfc3339Time(t.StartedAt),
		EndedAt:       rfc3339TimePtr(t.EndedAt),
		Meta:          t.Meta,
		Notes:         t.Notes,
		Tags:          t.Tags,
		Archived:      t.Archived,
		CreatedAt:     rfc3339Time(t.CreatedAt),
		UpdatedAt:     rfc3339Time(t.UpdatedAt),
		LastSeenAt:    rfc3339Time(t.LastSeenAt),
	})
	if err != nil {
		return nil, fmt.Errorf("services: snapshot tracker: %w", err)
	}
	return b, nil
}

type entrySnapshot struct {
	ID                string           `json:"id"`
	TrackerID         string           `json:"tracker_id"`
	ExternalID        *string          `json:"external_id"`
	OrderRef          *string          `json:"order_ref"`
	Symbol            string           `json:"symbol"`
	Side              core.Side        `json:"side"`
	Quantity          json.Number      `json:"quantity"`
	RemainingQuantity json.Number      `json:"remaining_quantity"`
	EntryPrice        json.Number      `json:"entry_price"`
	EntryTime         string           `json:"entry_time"`
	Commission        json.Number      `json:"commission"`
	InitialSL         *json.Number     `json:"initial_sl"`
	InitialTP         *json.Number     `json:"initial_tp"`
	CurrentSL         *json.Number     `json:"current_sl"`
	CurrentTP         *json.Number     `json:"current_tp"`
	Status            core.EntryStatus `json:"status"`
	Source            core.Source      `json:"source"`
	Notes             *string          `json:"notes"`
	Tags              []string         `json:"tags"`
	PlannedRR         *json.Number     `json:"planned_rr"`
	CreatedAt         string           `json:"created_at"`
	UpdatedAt         string           `json:"updated_at"`
}

func entrySnapshotJSON(e core.Entry) (json.RawMessage, error) {
	plannedRR := core.PlannedRR(e)
	b, err := json.Marshal(entrySnapshot{
		ID:                e.ID,
		TrackerID:         e.TrackerID,
		ExternalID:        e.ExternalID,
		OrderRef:          e.OrderRef,
		Symbol:            e.Symbol,
		Side:              e.Side,
		Quantity:          core.MoneyJSON(e.Quantity),
		RemainingQuantity: core.MoneyJSON(e.RemainingQuantity),
		EntryPrice:        core.MoneyJSON(e.EntryPrice),
		EntryTime:         rfc3339Time(e.EntryTime),
		Commission:        core.MoneyJSON(e.Commission),
		InitialSL:         moneyNumberPtr(e.InitialSL),
		InitialTP:         moneyNumberPtr(e.InitialTP),
		CurrentSL:         moneyNumberPtr(e.CurrentSL),
		CurrentTP:         moneyNumberPtr(e.CurrentTP),
		Status:            e.Status,
		Source:            e.Source,
		Notes:             e.Notes,
		Tags:              e.Tags,
		PlannedRR:         returnNumberPtr(plannedRR),
		CreatedAt:         rfc3339Time(e.CreatedAt),
		UpdatedAt:         rfc3339Time(e.UpdatedAt),
	})
	if err != nil {
		return nil, fmt.Errorf("services: snapshot entry: %w", err)
	}
	return b, nil
}

type exitSnapshot struct {
	ID           string            `json:"id"`
	TrackerID    string            `json:"tracker_id"`
	EntryID      string            `json:"entry_id"`
	ExternalID   *string           `json:"external_id"`
	Quantity     json.Number       `json:"quantity"`
	Price        json.Number       `json:"price"`
	ExitTime     string            `json:"exit_time"`
	Commission   json.Number       `json:"commission"`
	Reason       core.ExitReason   `json:"reason"`
	ReasonSource core.ReasonSource `json:"reason_source"`
	Source       core.Source       `json:"source"`
	RealizedPnL  json.Number       `json:"realized_pnl"`
	RealizedR    *json.Number      `json:"realized_r"`
	Notes        *string           `json:"notes"`
	CreatedAt    string            `json:"created_at"`
	UpdatedAt    string            `json:"updated_at"`
}

func exitSnapshotJSON(e core.Exit) (json.RawMessage, error) {
	b, err := json.Marshal(exitSnapshot{
		ID:           e.ID,
		TrackerID:    e.TrackerID,
		EntryID:      e.EntryID,
		ExternalID:   e.ExternalID,
		Quantity:     core.MoneyJSON(e.Quantity),
		Price:        core.MoneyJSON(e.Price),
		ExitTime:     rfc3339Time(e.ExitTime),
		Commission:   core.MoneyJSON(e.Commission),
		Reason:       e.Reason,
		ReasonSource: e.ReasonSource,
		Source:       e.Source,
		RealizedPnL:  core.MoneyJSON(e.RealizedPnL),
		RealizedR:    returnNumberPtr(e.RealizedR),
		Notes:        e.Notes,
		CreatedAt:    rfc3339Time(e.CreatedAt),
		UpdatedAt:    rfc3339Time(e.UpdatedAt),
	})
	if err != nil {
		return nil, fmt.Errorf("services: snapshot exit: %w", err)
	}
	return b, nil
}

type cashFlowSnapshot struct {
	ID         string            `json:"id"`
	TrackerID  string            `json:"tracker_id"`
	Type       core.CashFlowType `json:"type"`
	Amount     json.Number       `json:"amount"`
	OccurredAt string            `json:"occurred_at"`
	Symbol     *string           `json:"symbol"`
	ExternalID *string           `json:"external_id"`
	External   bool              `json:"external"`
	Note       *string           `json:"note"`
	CreatedAt  string            `json:"created_at"`
	UpdatedAt  string            `json:"updated_at"`
}

func cashFlowSnapshotJSON(cf core.CashFlow) (json.RawMessage, error) {
	b, err := json.Marshal(cashFlowSnapshot{
		ID:         cf.ID,
		TrackerID:  cf.TrackerID,
		Type:       cf.Type,
		Amount:     core.MoneyJSON(cf.Amount),
		OccurredAt: rfc3339Time(cf.OccurredAt),
		Symbol:     cf.Symbol,
		ExternalID: cf.ExternalID,
		External:   cf.IsExternal(),
		Note:       cf.Note,
		CreatedAt:  rfc3339Time(cf.CreatedAt),
		UpdatedAt:  rfc3339Time(cf.UpdatedAt),
	})
	if err != nil {
		return nil, fmt.Errorf("services: snapshot cash flow: %w", err)
	}
	return b, nil
}
