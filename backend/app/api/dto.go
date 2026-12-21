package api

import (
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// Wire DTOs. Money/price/quantity values are exact JSON numbers at 6 decimal
// places (core.MoneyJSON); returns (planned_rr, realized_r, twr) are exact JSON
// numbers at 12 decimal places (core.ReturnJSON). Timestamps are RFC3339 UTC;
// date-only values are YYYY-MM-DD strings; nullable fields marshal as null;
// collection fields marshal as [] rather than null.

func jsonTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func jsonTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := jsonTime(*t)
	return &s
}

func moneyPtr(d *decimal.Decimal) *json.Number {
	if d == nil {
		return nil
	}
	n := core.MoneyJSON(*d)
	return &n
}

func returnPtr(d *decimal.Decimal) *json.Number {
	if d == nil {
		return nil
	}
	n := core.ReturnJSON(*d)
	return &n
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func rawJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

func warningsJSON(ws []core.WarningCode) []string {
	out := make([]string, 0, len(ws))
	for _, w := range ws {
		out = append(out, string(w))
	}
	return out
}

// --- trackers ---

// trackerJSON is the common tracker representation returned by detail and
// embedded (flattened) in list summaries.
type trackerJSON struct {
	ID                  string          `json:"id"`
	Key                 string          `json:"key"`
	Mode                core.Mode       `json:"mode"`
	Name                string          `json:"name"`
	StrategyName        *string         `json:"strategy_name"`
	RunID               *string         `json:"run_id"`
	BrokerAccount       *string         `json:"broker_account"`
	BaseCurrency        string          `json:"base_currency"`
	StartedAt           string          `json:"started_at"`
	EndedAt             *string         `json:"ended_at"`
	Meta                json.RawMessage `json:"meta"`
	Notes               *string         `json:"notes"`
	Tags                []string        `json:"tags"`
	Archived            bool            `json:"archived"`
	RecomputePending    bool            `json:"recompute_pending"`
	LastValuedDate      *string         `json:"last_valued_date"`
	ExpectedLastSession *string         `json:"expected_last_session"`
	Stale               bool            `json:"stale"`
	CreatedAt           string          `json:"created_at"`
	UpdatedAt           string          `json:"updated_at"`
	LastSeenAt          string          `json:"last_seen_at"`
}

type trackerDetailJSON struct {
	trackerJSON
	Cash        *json.Number `json:"cash"`
	Equity      *json.Number `json:"equity"`
	TWR         *json.Number `json:"twr"`
	OpenLots    int          `json:"open_lots"`
	RealizedPnL json.Number  `json:"realized_pnl"`
	WinRate     *json.Number `json:"win_rate"`
}

type trackerSummaryJSON struct {
	trackerJSON
	Equity      *json.Number `json:"equity"`
	TWR         *json.Number `json:"twr"`
	OpenLots    int          `json:"open_lots"`
	RealizedPnL json.Number  `json:"realized_pnl"`
	WinRate     *json.Number `json:"win_rate"`
}

type trackersListJSON struct {
	Trackers []trackerSummaryJSON `json:"trackers"`
}

// toTrackerJSON builds the shared tracker wire shape. expectedLastSession is
// the tracker's expected live horizon when known (nil for backtest/archived
// trackers or when the market-data session lookup is unavailable). stale is
// true when a recompute is pending or the stored series ends before the
// expected session.
func toTrackerJSON(t core.Tracker, lastValuedDate, expectedLastSession *core.Date) trackerJSON {
	var lvd, els *string
	if lastValuedDate != nil {
		s := string(*lastValuedDate)
		lvd = &s
	}
	if expectedLastSession != nil {
		s := string(*expectedLastSession)
		els = &s
	}
	recomputePending := t.ValuationDirtyFrom != nil
	stale := recomputePending ||
		(expectedLastSession != nil && (lastValuedDate == nil || *lastValuedDate < *expectedLastSession))
	return trackerJSON{
		ID:                  t.ID,
		Key:                 t.Key,
		Mode:                t.Mode,
		Name:                t.Name,
		StrategyName:        t.StrategyName,
		RunID:               t.RunID,
		BrokerAccount:       t.BrokerAccount,
		BaseCurrency:        t.BaseCurrency,
		StartedAt:           jsonTime(t.StartedAt),
		EndedAt:             jsonTimePtr(t.EndedAt),
		Meta:                rawJSON(t.Meta),
		Notes:               t.Notes,
		Tags:                nonNilStrings(t.Tags),
		Archived:            t.Archived,
		RecomputePending:    recomputePending,
		LastValuedDate:      lvd,
		ExpectedLastSession: els,
		Stale:               stale,
		CreatedAt:           jsonTime(t.CreatedAt),
		UpdatedAt:           jsonTime(t.UpdatedAt),
		LastSeenAt:          jsonTime(t.LastSeenAt),
	}
}

// --- entries ---

type entryJSON struct {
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

// entryMutationJSON is the entry create/patch response: entry fields plus the
// non-fatal validation warnings from the domain layer.
type entryMutationJSON struct {
	entryJSON
	Warnings []string `json:"warnings"`
}

type entriesListJSON struct {
	Entries []entryJSON `json:"entries"`
}

type entryDetailJSON struct {
	Entry       entryJSON     `json:"entry"`
	Exits       []exitJSON    `json:"exits"`
	History     []historyJSON `json:"history"`
	RealizedPnL json.Number   `json:"realized_pnl"`
	RealizedR   *json.Number  `json:"realized_r"`
}

func toEntryJSON(e core.Entry) entryJSON {
	return entryJSON{
		ID:                e.ID,
		TrackerID:         e.TrackerID,
		ExternalID:        e.ExternalID,
		OrderRef:          e.OrderRef,
		Symbol:            e.Symbol,
		Side:              e.Side,
		Quantity:          core.MoneyJSON(e.Quantity),
		RemainingQuantity: core.MoneyJSON(e.RemainingQuantity),
		EntryPrice:        core.MoneyJSON(e.EntryPrice),
		EntryTime:         jsonTime(e.EntryTime),
		Commission:        core.MoneyJSON(e.Commission),
		InitialSL:         moneyPtr(e.InitialSL),
		InitialTP:         moneyPtr(e.InitialTP),
		CurrentSL:         moneyPtr(e.CurrentSL),
		CurrentTP:         moneyPtr(e.CurrentTP),
		Status:            e.Status,
		Source:            e.Source,
		Notes:             e.Notes,
		Tags:              nonNilStrings(e.Tags),
		PlannedRR:         returnPtr(core.PlannedRR(e)),
		CreatedAt:         jsonTime(e.CreatedAt),
		UpdatedAt:         jsonTime(e.UpdatedAt),
	}
}

func entriesToJSON(entries []core.Entry) []entryJSON {
	out := make([]entryJSON, 0, len(entries))
	for _, e := range entries {
		out = append(out, toEntryJSON(e))
	}
	return out
}

// --- exits ---

type exitJSON struct {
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

type exitsCreateJSON struct {
	Allocations []exitJSON `json:"allocations"`
	Created     bool       `json:"created"`
}

func toExitJSON(e core.Exit) exitJSON {
	return exitJSON{
		ID:           e.ID,
		TrackerID:    e.TrackerID,
		EntryID:      e.EntryID,
		ExternalID:   e.ExternalID,
		Quantity:     core.MoneyJSON(e.Quantity),
		Price:        core.MoneyJSON(e.Price),
		ExitTime:     jsonTime(e.ExitTime),
		Commission:   core.MoneyJSON(e.Commission),
		Reason:       e.Reason,
		ReasonSource: e.ReasonSource,
		Source:       e.Source,
		RealizedPnL:  core.MoneyJSON(e.RealizedPnL),
		RealizedR:    returnPtr(e.RealizedR),
		Notes:        e.Notes,
		CreatedAt:    jsonTime(e.CreatedAt),
		UpdatedAt:    jsonTime(e.UpdatedAt),
	}
}

func exitsToJSON(exits []core.Exit) []exitJSON {
	out := make([]exitJSON, 0, len(exits))
	for _, e := range exits {
		out = append(out, toExitJSON(e))
	}
	return out
}

// --- SL/TP history ---

type historyJSON struct {
	ID        string                 `json:"id"`
	EntryID   string                 `json:"entry_id"`
	Field     core.SLTPField         `json:"field"`
	OldPrice  *json.Number           `json:"old_price"`
	NewPrice  *json.Number           `json:"new_price"`
	ChangedAt string                 `json:"changed_at"`
	Source    core.SLTPHistorySource `json:"source"`
}

func historiesToJSON(rows []core.EntrySLTPHistory) []historyJSON {
	out := make([]historyJSON, 0, len(rows))
	for _, h := range rows {
		out = append(out, historyJSON{
			ID:        h.ID,
			EntryID:   h.EntryID,
			Field:     h.Field,
			OldPrice:  moneyPtr(h.OldPrice),
			NewPrice:  moneyPtr(h.NewPrice),
			ChangedAt: jsonTime(h.ChangedAt),
			Source:    h.Source,
		})
	}
	return out
}

// --- cash flows ---

type cashFlowJSON struct {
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

type cashFlowsListJSON struct {
	CashFlows []cashFlowJSON `json:"cash_flows"`
}

func toCashFlowJSON(cf core.CashFlow) cashFlowJSON {
	return cashFlowJSON{
		ID:         cf.ID,
		TrackerID:  cf.TrackerID,
		Type:       cf.Type,
		Amount:     core.MoneyJSON(cf.Amount),
		OccurredAt: jsonTime(cf.OccurredAt),
		Symbol:     cf.Symbol,
		ExternalID: cf.ExternalID,
		External:   cf.IsExternal(),
		Note:       cf.Note,
		CreatedAt:  jsonTime(cf.CreatedAt),
		UpdatedAt:  jsonTime(cf.UpdatedAt),
	}
}

func cashFlowsToJSON(cfs []core.CashFlow) []cashFlowJSON {
	out := make([]cashFlowJSON, 0, len(cfs))
	for _, cf := range cfs {
		out = append(out, toCashFlowJSON(cf))
	}
	return out
}

// --- audit ---

type auditJSON struct {
	ID         string           `json:"id"`
	TrackerID  string           `json:"tracker_id"`
	EntityType string           `json:"entity_type"`
	EntityID   string           `json:"entity_id"`
	Action     core.AuditAction `json:"action"`
	Before     json.RawMessage  `json:"before"`
	After      json.RawMessage  `json:"after"`
	At         string           `json:"at"`
	Actor      core.Actor       `json:"actor"`
}

type auditListJSON struct {
	Audit []auditJSON `json:"audit"`
}

func auditsToJSON(rows []core.AuditLog) []auditJSON {
	out := make([]auditJSON, 0, len(rows))
	for _, a := range rows {
		out = append(out, auditJSON{
			ID:         a.ID,
			TrackerID:  a.TrackerID,
			EntityType: a.EntityType,
			EntityID:   a.EntityID,
			Action:     a.Action,
			Before:     rawJSON(a.Before),
			After:      rawJSON(a.After),
			At:         jsonTime(a.At),
			Actor:      a.Actor,
		})
	}
	return out
}

// toEntryDetailJSON converts the service's EntryDetail (entry, active exits,
// SL/TP history, realized totals and trade R-multiple) to the wire shape.
func toEntryDetailJSON(d *services.EntryDetail) entryDetailJSON {
	return entryDetailJSON{
		Entry:       toEntryJSON(d.Entry),
		Exits:       exitsToJSON(d.Exits),
		History:     historiesToJSON(d.History),
		RealizedPnL: core.MoneyJSON(d.RealizedPnL),
		RealizedR:   returnPtr(d.RealizedR),
	}
}
