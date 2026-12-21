// Package tracker is a plain HTTP client for the trade tracker API.
//
// It depends only on the standard library and defines its own wire types so it
// can be imported by trading_algo_framework without creating a module cycle.
// Mutations are delivered asynchronously through a single FIFO worker with
// retries and log-and-drop on failure; ListOpenEntries is synchronous.
package tracker

import (
	"encoding/json"
	"time"
)

// Decimal fields in requests are float64 and are encoded as JSON numbers via
// Go's shortest round-trip decimal representation (e.g. 123.45 -> 123.45). The
// API accepts JSON numbers or numeric strings; the SDK always sends numbers.
// Decimal fields in responses are decoded from JSON numbers into float64 (the
// server emits money/price/quantity at 6 decimal places). float64 is binary
// floating point: typical prices/quantities round-trip exactly, but values
// needing more than ~15 significant digits of decimal precision are not
// represented exactly.

// TrackerUpsertRequest is the PUT /api/v1/trackers/{key} body. The server
// overwrites all framework-owned fields with the payload, so always send the
// complete payload: omitted optional fields are cleared/defaulted server-side.
type TrackerUpsertRequest struct {
	Mode          string     `json:"mode"`
	Name          string     `json:"name"`
	StrategyName  *string    `json:"strategy_name,omitempty"`
	RunID         *string    `json:"run_id,omitempty"`
	BrokerAccount *string    `json:"broker_account,omitempty"`
	BaseCurrency  string     `json:"base_currency,omitempty"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
	Meta          any        `json:"meta,omitempty"`
}

// Tracker is the tracker detail returned by UpsertTracker; only the fields
// useful to callers (notably ID and Key) are modeled.
type Tracker struct {
	ID            string          `json:"id"`
	Key           string          `json:"key"`
	Mode          string          `json:"mode"`
	Name          string          `json:"name"`
	StrategyName  string          `json:"strategy_name"`
	RunID         string          `json:"run_id"`
	BrokerAccount string          `json:"broker_account"`
	BaseCurrency  string          `json:"base_currency"`
	StartedAt     time.Time       `json:"started_at"`
	EndedAt       *time.Time      `json:"ended_at"`
	Meta          json.RawMessage `json:"meta"`
	Notes         string          `json:"notes"`
	Tags          []string        `json:"tags"`
	Archived      bool            `json:"archived"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// EntryRequest is the POST /api/v1/trackers/{id}/entries body. Include
// ExternalID (from the fill's execution id) so retries are idempotent
// server-side.
type EntryRequest struct {
	Symbol     string    `json:"symbol"`
	Side       string    `json:"side"`
	Quantity   float64   `json:"quantity"`
	Price      float64   `json:"price"`
	ExecutedAt time.Time `json:"executed_at"`
	Commission float64   `json:"commission,omitempty"`
	StopLoss   *float64  `json:"stop_loss,omitempty"`
	TakeProfit *float64  `json:"take_profit,omitempty"`
	OrderRef   string    `json:"order_ref,omitempty"`
	ExternalID string    `json:"external_id,omitempty"`
	Source     string    `json:"source,omitempty"`
	Notes      string    `json:"notes,omitempty"`
	Tags       []string  `json:"tags,omitempty"`
}

// Entry mirrors the API entry representation (used by ListOpenEntries).
type Entry struct {
	ID                string    `json:"id"`
	TrackerID         string    `json:"tracker_id"`
	ExternalID        string    `json:"external_id"`
	OrderRef          string    `json:"order_ref"`
	Symbol            string    `json:"symbol"`
	Side              string    `json:"side"`
	Quantity          float64   `json:"quantity"`
	RemainingQuantity float64   `json:"remaining_quantity"`
	EntryPrice        float64   `json:"entry_price"`
	EntryTime         time.Time `json:"entry_time"`
	Commission        float64   `json:"commission"`
	InitialSL         *float64  `json:"initial_sl"`
	InitialTP         *float64  `json:"initial_tp"`
	CurrentSL         *float64  `json:"current_sl"`
	CurrentTP         *float64  `json:"current_tp"`
	Status            string    `json:"status"`
	Source            string    `json:"source"`
	Notes             string    `json:"notes"`
	Tags              []string  `json:"tags"`
	PlannedRR         *float64  `json:"planned_rr"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// EntryResponse is the flattened entry create/patch response (entry fields
// plus non-fatal validation warnings).
type EntryResponse struct {
	Entry
	Warnings []string `json:"warnings"`
}

// ExitRequest is the POST /api/v1/trackers/{id}/exits body. Include
// ExternalID (from the fill's execution id) so retries are idempotent
// server-side. Reason may be omitted for bracket exit legs (the tracker
// infers it); send "MANUAL" for plain exits the framework placed itself.
type ExitRequest struct {
	Quantity   float64   `json:"quantity"`
	Price      float64   `json:"price"`
	ExecutedAt time.Time `json:"executed_at"`
	Commission float64   `json:"commission,omitempty"`
	ExternalID string    `json:"external_id,omitempty"`
	EntryID    string    `json:"entry_id,omitempty"`
	OrderRef   string    `json:"order_ref,omitempty"`
	Symbol     string    `json:"symbol,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Notes      string    `json:"notes,omitempty"`
	Source     string    `json:"source,omitempty"`
}

// Exit mirrors the API exit allocation representation.
type Exit struct {
	ID           string    `json:"id"`
	TrackerID    string    `json:"tracker_id"`
	EntryID      string    `json:"entry_id"`
	ExternalID   string    `json:"external_id"`
	Quantity     float64   `json:"quantity"`
	Price        float64   `json:"price"`
	ExitTime     time.Time `json:"exit_time"`
	Commission   float64   `json:"commission"`
	Reason       string    `json:"reason"`
	ReasonSource string    `json:"reason_source"`
	Source       string    `json:"source"`
	RealizedPnL  float64   `json:"realized_pnl"`
	RealizedR    *float64  `json:"realized_r"`
	Notes        string    `json:"notes"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ExitResponse is the POST /api/v1/trackers/{id}/exits response. A single
// fill may allocate across multiple entries.
type ExitResponse struct {
	Allocations []Exit `json:"allocations"`
	Created     bool   `json:"created"`
}

// UpdateLevelsRequest is the PATCH /api/v1/entries/{id} body for current SL/TP
// levels. Both fields are always sent: a nil pointer encodes as JSON null,
// which clears that level (the server appends history only when a level
// actually changes, so retries are idempotent).
type UpdateLevelsRequest struct {
	StopLoss   *float64 `json:"stop_loss"`
	TakeProfit *float64 `json:"take_profit"`
}
