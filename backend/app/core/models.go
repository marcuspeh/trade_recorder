// Package core holds pure domain logic: models, money, ledger, valuation and
// analytics.
//
// It takes plain Go structs and returns plain Go structs — no SQL, HTTP, or
// clock access — so the accounting rules can be unit-tested in isolation.
package core

import (
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"
)

// Domain structs mirror the MySQL schema in 001_initial_schema.sql:
//
//   - nullable columns (including soft-deleted deleted_at) are pointers; nil
//     means SQL NULL;
//   - money, price and quantity values are exact decimal.Decimal (never
//     float64);
//   - timestamps are UTC time.Time;
//   - date-only values (tracker_daily.trade_date, valuation_dirty_from) are
//     Date strings, not time.Time, so no timezone conversion can shift them;
//   - tags are JSON arrays of strings ([]string);
//   - meta, audit before/after snapshots are raw JSON (json.RawMessage), and
//     tracker_daily flags are JSON arrays of strings ([]string).
//
// Analytics projections (ClosedTrade, OpenLot) belong to analytics.go in M2.

// DateLayout is the format of date-only values: America/New_York calendar
// dates stored in MySQL DATE columns and sent on the wire as-is.
const DateLayout = "2006-01-02"

// Date is an America/New_York calendar date in YYYY-MM-DD form, such as a
// tracker_daily trade_date or a tracker's valuation_dirty_from. It is a string
// rather than a time.Time so it can never be shifted by timezone conversion.
type Date string

// Valid reports whether d is a well-formed YYYY-MM-DD calendar date.
func (d Date) Valid() bool {
	if len(d) != len(DateLayout) {
		return false
	}
	_, err := time.Parse(DateLayout, string(d))
	return err == nil
}

// Mode is a tracker's operating mode (trackers.mode).
type Mode string

const (
	ModeLive     Mode = "live"
	ModeBacktest Mode = "backtest"
)

// Valid reports whether m is a known tracker mode.
func (m Mode) Valid() bool {
	return m == ModeLive || m == ModeBacktest
}

// Side is a position direction (entries.side).
type Side string

const (
	SideLong  Side = "LONG"
	SideShort Side = "SHORT"
)

// Valid reports whether s is a known side.
func (s Side) Valid() bool {
	return s == SideLong || s == SideShort
}

// EntryStatus is an entry's derived lifecycle status (entries.status).
type EntryStatus string

const (
	EntryStatusOpen            EntryStatus = "OPEN"
	EntryStatusPartiallyClosed EntryStatus = "PARTIALLY_CLOSED"
	EntryStatusClosed          EntryStatus = "CLOSED"
)

// Valid reports whether s is a known entry status.
func (s EntryStatus) Valid() bool {
	return s == EntryStatusOpen || s == EntryStatusPartiallyClosed || s == EntryStatusClosed
}

// Source is the provenance of an entry or exit (entries.source, exits.source).
type Source string

const (
	SourceLive     Source = "live"
	SourceBacktest Source = "backtest"
	SourceManual   Source = "manual"
)

// Valid reports whether s is a known source.
func (s Source) Valid() bool {
	return s == SourceLive || s == SourceBacktest || s == SourceManual
}

// ExitReason is why an exit happened (exits.reason).
type ExitReason string

const (
	ExitReasonSL      ExitReason = "SL"
	ExitReasonTP      ExitReason = "TP"
	ExitReasonManual  ExitReason = "MANUAL"
	ExitReasonUnknown ExitReason = "UNKNOWN"
)

// Valid reports whether r is a known exit reason.
func (r ExitReason) Valid() bool {
	return r == ExitReasonSL || r == ExitReasonTP || r == ExitReasonManual || r == ExitReasonUnknown
}

// ReasonSource is how an exit's reason was determined (exits.reason_source).
type ReasonSource string

const (
	ReasonSourceInferred ReasonSource = "INFERRED"
	ReasonSourceExplicit ReasonSource = "EXPLICIT"
	ReasonSourceBroker   ReasonSource = "BROKER"
	ReasonSourceManual   ReasonSource = "MANUAL"
)

// Valid reports whether s is a known reason source.
func (s ReasonSource) Valid() bool {
	return s == ReasonSourceInferred || s == ReasonSourceExplicit ||
		s == ReasonSourceBroker || s == ReasonSourceManual
}

// CashFlowType is a cash flow category (cash_flows.type).
type CashFlowType string

const (
	CashFlowDeposit    CashFlowType = "DEPOSIT"
	CashFlowWithdrawal CashFlowType = "WITHDRAWAL"
	CashFlowDividend   CashFlowType = "DIVIDEND"
	CashFlowAdjustment CashFlowType = "ADJUSTMENT"
)

// Valid reports whether t is a known cash flow type.
func (t CashFlowType) Valid() bool {
	return t == CashFlowDeposit || t == CashFlowWithdrawal ||
		t == CashFlowDividend || t == CashFlowAdjustment
}

// Actor is who performed a mutation (audit_log.actor).
type Actor string

const (
	ActorAPI       Actor = "api"
	ActorUI        Actor = "ui"
	ActorFramework Actor = "framework"
)

// Valid reports whether a is a known actor.
func (a Actor) Valid() bool {
	return a == ActorAPI || a == ActorUI || a == ActorFramework
}

// AuditAction is the kind of mutation recorded in audit_log.action.
type AuditAction string

const (
	AuditActionCreate AuditAction = "CREATE"
	AuditActionUpdate AuditAction = "UPDATE"
	AuditActionDelete AuditAction = "DELETE"
)

// Valid reports whether a is a known audit action.
func (a AuditAction) Valid() bool {
	return a == AuditActionCreate || a == AuditActionUpdate || a == AuditActionDelete
}

// SLTPField identifies which level changed in entry_sl_tp_history.field.
type SLTPField string

const (
	SLTPFieldSL SLTPField = "SL"
	SLTPFieldTP SLTPField = "TP"
)

// Valid reports whether f is a known SL/TP field.
func (f SLTPField) Valid() bool {
	return f == SLTPFieldSL || f == SLTPFieldTP
}

// SLTPHistorySource is who changed a level (entry_sl_tp_history.source).
type SLTPHistorySource string

const (
	SLTPHistorySourceFramework SLTPHistorySource = "framework"
	SLTPHistorySourceUser      SLTPHistorySource = "user"
)

// Valid reports whether s is a known SL/TP history source.
func (s SLTPHistorySource) Valid() bool {
	return s == SLTPHistorySourceFramework || s == SLTPHistorySourceUser
}

// Tracker is the ledger for one strategy run (trackers).
type Tracker struct {
	ID                 string
	Key                string
	Mode               Mode
	Name               string
	StrategyName       *string
	RunID              *string
	BrokerAccount      *string
	BaseCurrency       string
	StartedAt          time.Time
	EndedAt            *time.Time
	Meta               json.RawMessage
	Notes              *string
	Tags               []string
	Archived           bool
	ValuationDirtyFrom *Date
	CreatedAt          time.Time
	UpdatedAt          time.Time
	LastSeenAt         time.Time
}

// Entry is one entry fill (lot) and its current state (entries).
type Entry struct {
	ID                string
	TrackerID         string
	ExternalID        *string
	OrderRef          *string
	Symbol            string
	Side              Side
	Quantity          decimal.Decimal
	RemainingQuantity decimal.Decimal
	EntryPrice        decimal.Decimal
	EntryTime         time.Time
	Commission        decimal.Decimal
	InitialSL         *decimal.Decimal
	InitialTP         *decimal.Decimal
	CurrentSL         *decimal.Decimal
	CurrentTP         *decimal.Decimal
	Status            EntryStatus
	Source            Source
	Notes             *string
	Tags              []string
	DeletedAt         *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// Exit is one (exit fill, entry) allocation (exits). A single fill spanning
// multiple lots produces one Exit per entry, sharing ExternalID.
type Exit struct {
	ID           string
	TrackerID    string
	EntryID      string
	ExternalID   *string
	Quantity     decimal.Decimal
	Price        decimal.Decimal
	ExitTime     time.Time
	Commission   decimal.Decimal
	Reason       ExitReason
	ReasonSource ReasonSource
	Source       Source
	RealizedPnL  decimal.Decimal
	RealizedR    *decimal.Decimal
	Notes        *string
	DeletedAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// EntrySLTPHistory is one SL/TP level change for an entry
// (entry_sl_tp_history).
type EntrySLTPHistory struct {
	ID        string
	EntryID   string
	Field     SLTPField
	OldPrice  *decimal.Decimal
	NewPrice  *decimal.Decimal
	ChangedAt time.Time
	Source    SLTPHistorySource
}

// CashFlow is a deposit, withdrawal, dividend or adjustment (cash_flows).
type CashFlow struct {
	ID         string
	TrackerID  string
	Type       CashFlowType
	Amount     decimal.Decimal
	OccurredAt time.Time
	Symbol     *string
	ExternalID *string
	Note       *string
	DeletedAt  *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// IsExternal reports whether the flow is a deposit or withdrawal — cash moved
// in or out by the user, excluded from TWR via tracker_daily.external_flow.
// The external flag is derived, not stored in the database.
func (c CashFlow) IsExternal() bool {
	return c.Type == CashFlowDeposit || c.Type == CashFlowWithdrawal
}

// AuditLog is one mutation record (audit_log). Before and After are the JSON
// API snapshots of the affected row, nil when not applicable (CREATE has no
// Before, DELETE has no After, a physical purge has neither).
type AuditLog struct {
	ID         string
	TrackerID  string
	EntityType string
	EntityID   string
	Action     AuditAction
	Before     json.RawMessage
	After      json.RawMessage
	At         time.Time
	Actor      Actor
}

// DailyRow is one tracker_daily row: the tracker's valuation as of the close
// of a trading date.
type DailyRow struct {
	TrackerID      string
	TradeDate      Date
	Cash           decimal.Decimal
	PositionsValue decimal.Decimal
	Equity         decimal.Decimal
	ExternalFlow   decimal.Decimal
	DailyReturn    decimal.Decimal
	Flags          []string
	ComputedAt     time.Time
}
