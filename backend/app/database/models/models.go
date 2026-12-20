package models

import (
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// Database-only row structs.
//
// Tables that map to a domain model use the core types directly (core.Tracker,
// core.Entry, core.Exit, core.EntrySLTPHistory, core.CashFlow, core.AuditLog,
// core.DailyRow). The three tables below have no core domain model, so their
// row structs live here and are scanned/returned by the repositories package.

// DailyClose is one cached raw daily close (daily_closes).
type DailyClose struct {
	Symbol    string
	TradeDate core.Date
	Close     decimal.Decimal
	FetchedAt time.Time
}

// MarketDay is one cached market-calendar answer (market_days).
type MarketDay struct {
	TradeDate       core.Date
	Status          string
	IsTradingDay    bool
	SessionCloseUTC *time.Time
	FetchedAt       time.Time
}

// IdempotencyKey is one stored Idempotency-Key response (idempotency_keys).
type IdempotencyKey struct {
	Key          string
	Method       string
	Path         string
	RequestHash  string
	StatusCode   int
	ResponseBody json.RawMessage
	CreatedAt    time.Time
}
