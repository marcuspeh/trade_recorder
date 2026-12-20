package core

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// This file holds the pure ledger domain computations (design §5.1–§5.5):
// validation and normalization, SL/TP orientation warnings, exit matching and
// FIFO allocation, pro-rata commission allocation, PnL/R formulas, reason
// inference, entry status and planned R:R. Nothing here reads the clock, the
// database or HTTP; callers pass timestamps and inputs in.

// MaxFutureSkew is the maximum amount a ledger timestamp may lie in the future
// relative to the validation clock before it is rejected as absurdly
// future-dated (§5.1). Twenty-four hours tolerates broker clock drift and
// timezone mistakes on manual entries while still catching typos such as a
// wrong year.
const MaxFutureSkew = 24 * time.Hour

// ValidationError reports an invalid input field so services can map it to an
// HTTP 400 with field-level details.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Field, e.Message)
}

func invalid(field, message string) error {
	return &ValidationError{Field: field, Message: message}
}

// validateTimestamp rejects zero timestamps and timestamps more than
// MaxFutureSkew ahead of now.
func validateTimestamp(field string, ts, now time.Time) error {
	if ts.IsZero() {
		return invalid(field, "timestamp is required")
	}
	if ts.After(now.Add(MaxFutureSkew)) {
		return invalid(field, fmt.Sprintf("timestamp is too far in the future (max %s ahead)", MaxFutureSkew))
	}
	return nil
}

// WarningCode is a non-fatal warning returned alongside a validated entry
// input. Warnings never reject an input (§5.1).
type WarningCode string

const (
	// WarnSLAboveEntry is emitted for a LONG whose stop loss is at or above
	// the entry price (expected SL < entry).
	WarnSLAboveEntry WarningCode = "SL_ABOVE_ENTRY"
	// WarnTPBelowEntry is emitted for a LONG whose take profit is at or below
	// the entry price (expected entry < TP).
	WarnTPBelowEntry WarningCode = "TP_BELOW_ENTRY"
	// WarnSLBelowEntry is emitted for a SHORT whose stop loss is at or below
	// the entry price (expected entry < SL).
	WarnSLBelowEntry WarningCode = "SL_BELOW_ENTRY"
	// WarnTPAboveEntry is emitted for a SHORT whose take profit is at or
	// above the entry price (expected TP < entry).
	WarnTPAboveEntry WarningCode = "TP_ABOVE_ENTRY"
	// WarnMissingSL is emitted when no stop loss was supplied.
	WarnMissingSL WarningCode = "MISSING_SL"
	// WarnMissingTP is emitted when no take profit was supplied.
	WarnMissingTP WarningCode = "MISSING_TP"
)

// EntryInput is the caller-supplied fields of an entry fill.
type EntryInput struct {
	Symbol     string
	Side       Side
	Quantity   decimal.Decimal
	Price      decimal.Decimal
	ExecutedAt time.Time
	Commission decimal.Decimal
	InitialSL  *decimal.Decimal
	InitialTP  *decimal.Decimal
}

// ValidateEntryInput validates and normalizes an entry fill (§5.1).
//
// Normalization: Symbol is trimmed and uppercased; quantity, price, commission
// and SL/TP are rounded half-up to 6 dp, matching the DECIMAL(20,6) columns so
// validation and persistence see the same values; ExecutedAt is converted to
// UTC. Validation requires a non-empty symbol, a valid side, quantity > 0,
// price > 0, commission >= 0, positive SL/TP when supplied, and a non-zero
// timestamp no more than MaxFutureSkew in the future.
//
// Missing or mis-oriented SL/TP levels are accepted, never rejected, and are
// reported as warning codes: SL then TP, each either MISSING_* or the
// side-appropriate mis-orientation warning (equality with the entry price
// counts as mis-oriented).
func ValidateEntryInput(in EntryInput, now time.Time) (EntryInput, []WarningCode, error) {
	in.Symbol = strings.ToUpper(strings.TrimSpace(in.Symbol))
	if in.Symbol == "" {
		return EntryInput{}, nil, invalid("symbol", "symbol is required")
	}
	if !in.Side.Valid() {
		return EntryInput{}, nil, invalid("side", "side must be LONG or SHORT")
	}
	in.Quantity = RoundMoney(in.Quantity)
	in.Price = RoundMoney(in.Price)
	in.Commission = RoundMoney(in.Commission)
	in.InitialSL = roundMoneyPtr(in.InitialSL)
	in.InitialTP = roundMoneyPtr(in.InitialTP)

	if !in.Quantity.IsPositive() {
		return EntryInput{}, nil, invalid("quantity", "quantity must be > 0")
	}
	if !in.Price.IsPositive() {
		return EntryInput{}, nil, invalid("price", "price must be > 0")
	}
	if in.Commission.IsNegative() {
		return EntryInput{}, nil, invalid("commission", "commission must be >= 0")
	}
	if err := validateTimestamp("executed_at", in.ExecutedAt, now); err != nil {
		return EntryInput{}, nil, err
	}
	in.ExecutedAt = in.ExecutedAt.UTC()
	if in.InitialSL != nil && !in.InitialSL.IsPositive() {
		return EntryInput{}, nil, invalid("initial_sl", "stop loss must be > 0")
	}
	if in.InitialTP != nil && !in.InitialTP.IsPositive() {
		return EntryInput{}, nil, invalid("initial_tp", "take profit must be > 0")
	}
	return in, entryLevelWarnings(in.Side, in.Price, in.InitialSL, in.InitialTP), nil
}

// entryLevelWarnings returns SL-then-TP warnings for missing or mis-oriented
// levels.
func entryLevelWarnings(side Side, price decimal.Decimal, sl, tp *decimal.Decimal) []WarningCode {
	var warnings []WarningCode
	if sl == nil {
		warnings = append(warnings, WarnMissingSL)
	} else {
		switch side {
		case SideLong:
			if sl.GreaterThanOrEqual(price) {
				warnings = append(warnings, WarnSLAboveEntry)
			}
		case SideShort:
			if sl.LessThanOrEqual(price) {
				warnings = append(warnings, WarnSLBelowEntry)
			}
		}
	}
	if tp == nil {
		warnings = append(warnings, WarnMissingTP)
	} else {
		switch side {
		case SideLong:
			if tp.LessThanOrEqual(price) {
				warnings = append(warnings, WarnTPBelowEntry)
			}
		case SideShort:
			if tp.GreaterThanOrEqual(price) {
				warnings = append(warnings, WarnTPAboveEntry)
			}
		}
	}
	return warnings
}

func roundMoneyPtr(d *decimal.Decimal) *decimal.Decimal {
	if d == nil {
		return nil
	}
	r := RoundMoney(*d)
	return &r
}

// ExitInput is the caller-supplied fields of an exit fill.
type ExitInput struct {
	Quantity   decimal.Decimal
	Price      decimal.Decimal
	ExecutedAt time.Time
	Commission decimal.Decimal
	Reason     *ExitReason
}

// ValidateExitInput validates and normalizes an exit fill (§5.1).
//
// Quantity, price and commission are rounded half-up to 6 dp; ExecutedAt is
// converted to UTC. Requires quantity > 0, price > 0, commission >= 0, a
// non-zero timestamp no more than MaxFutureSkew in the future, and, when
// Reason is supplied, a known ExitReason (nil means infer the reason).
func ValidateExitInput(in ExitInput, now time.Time) (ExitInput, error) {
	in.Quantity = RoundMoney(in.Quantity)
	in.Price = RoundMoney(in.Price)
	in.Commission = RoundMoney(in.Commission)

	if !in.Quantity.IsPositive() {
		return ExitInput{}, invalid("quantity", "quantity must be > 0")
	}
	if !in.Price.IsPositive() {
		return ExitInput{}, invalid("price", "price must be > 0")
	}
	if in.Commission.IsNegative() {
		return ExitInput{}, invalid("commission", "commission must be >= 0")
	}
	if err := validateTimestamp("executed_at", in.ExecutedAt, now); err != nil {
		return ExitInput{}, err
	}
	in.ExecutedAt = in.ExecutedAt.UTC()
	if in.Reason != nil && !in.Reason.Valid() {
		return ExitInput{}, invalid("reason", "reason must be SL, TP, MANUAL or UNKNOWN")
	}
	return in, nil
}

// CashFlowInput is the caller-supplied fields of a cash flow.
type CashFlowInput struct {
	Type       CashFlowType
	Amount     decimal.Decimal
	OccurredAt time.Time
}

// ValidateCashFlowInput validates and normalizes a cash flow (§5.1).
//
// Sign rules:
//   - DEPOSIT: amount must be > 0 (negative and zero rejected).
//   - WITHDRAWAL: either sign accepted, normalized to negative; zero rejected.
//   - DIVIDEND: amount must be > 0 (positive-only). Design §5.1 omits
//     dividends; PRD §4/§6.3 define dividends as internal cash in, so a
//     cash-out belongs in a signed ADJUSTMENT. Zero rejected.
//   - ADJUSTMENT: either sign accepted and preserved; zero rejected as a no-op.
//
// Amount is rounded half-up to 6 dp before the sign checks. OccurredAt must be
// non-zero and no more than MaxFutureSkew in the future; it is returned in UTC.
func ValidateCashFlowInput(in CashFlowInput, now time.Time) (CashFlowInput, error) {
	if !in.Type.Valid() {
		return CashFlowInput{}, invalid("type", "type must be DEPOSIT, WITHDRAWAL, DIVIDEND or ADJUSTMENT")
	}
	in.Amount = RoundMoney(in.Amount)
	if err := validateTimestamp("occurred_at", in.OccurredAt, now); err != nil {
		return CashFlowInput{}, err
	}
	in.OccurredAt = in.OccurredAt.UTC()
	switch in.Type {
	case CashFlowDeposit:
		if !in.Amount.IsPositive() {
			return CashFlowInput{}, invalid("amount", "deposit amount must be > 0")
		}
	case CashFlowWithdrawal:
		if in.Amount.IsZero() {
			return CashFlowInput{}, invalid("amount", "withdrawal amount must be non-zero")
		}
		in.Amount = in.Amount.Abs().Neg()
	case CashFlowDividend:
		if !in.Amount.IsPositive() {
			return CashFlowInput{}, invalid("amount", "dividend amount must be > 0")
		}
	case CashFlowAdjustment:
		if in.Amount.IsZero() {
			return CashFlowInput{}, invalid("amount", "adjustment amount must be non-zero")
		}
	}
	return in, nil
}

// PlannedRR returns the planned reward:risk ratio
// |initial_tp − entry price| / |entry price − initial_sl|, rounded half-up to
// 12 dp (return precision). It returns nil unless both initial levels are set
// and the risk denominator is non-zero.
func PlannedRR(entry Entry) *decimal.Decimal {
	if entry.InitialSL == nil || entry.InitialTP == nil {
		return nil
	}
	risk := entry.EntryPrice.Sub(*entry.InitialSL).Abs()
	if risk.IsZero() {
		return nil
	}
	reward := entry.InitialTP.Sub(entry.EntryPrice).Abs()
	rr := reward.DivRound(risk, ReturnPlaces)
	return &rr
}

// DeriveEntryStatus derives an entry's lifecycle status from its original quantity
// and remaining quantity: remaining == 0 → CLOSED; remaining == quantity →
// OPEN; 0 < remaining < quantity → PARTIALLY_CLOSED. It returns an error when
// quantity <= 0 or remaining is outside [0, quantity].
func DeriveEntryStatus(quantity, remaining decimal.Decimal) (EntryStatus, error) {
	if !quantity.IsPositive() {
		return "", invalid("quantity", "quantity must be > 0")
	}
	if remaining.IsNegative() {
		return "", invalid("remaining_quantity", "remaining quantity must be >= 0")
	}
	if remaining.GreaterThan(quantity) {
		return "", invalid("remaining_quantity", "remaining quantity must be <= quantity")
	}
	switch {
	case remaining.IsZero():
		return EntryStatusClosed, nil
	case remaining.Equal(quantity):
		return EntryStatusOpen, nil
	default:
		return EntryStatusPartiallyClosed, nil
	}
}

// MatchRule selects the entries an exit fill closes. The first non-empty field
// wins in the order EntryID → OrderRef → Symbol (§5.3). Values are trimmed;
// Symbol is uppercased.
type MatchRule struct {
	EntryID  string
	OrderRef string
	Symbol   string
}

func normalizeMatchRule(rule MatchRule) MatchRule {
	return MatchRule{
		EntryID:  strings.TrimSpace(rule.EntryID),
		OrderRef: strings.TrimSpace(rule.OrderRef),
		Symbol:   strings.ToUpper(strings.TrimSpace(rule.Symbol)),
	}
}

// SelectExitCandidates returns the active entries (not soft-deleted, remaining
// quantity > 0) matching rule, ordered by (entry_time, created_at, id) ASC for
// FIFO allocation. entries is expected to already be scoped to one tracker.
func SelectExitCandidates(entries []Entry, rule MatchRule) []Entry {
	rule = normalizeMatchRule(rule)
	var matches func(Entry) bool
	switch {
	case rule.EntryID != "":
		matches = func(e Entry) bool { return e.ID == rule.EntryID }
	case rule.OrderRef != "":
		matches = func(e Entry) bool {
			return e.OrderRef != nil && strings.TrimSpace(*e.OrderRef) == rule.OrderRef
		}
	case rule.Symbol != "":
		matches = func(e Entry) bool {
			return strings.ToUpper(strings.TrimSpace(e.Symbol)) == rule.Symbol
		}
	default:
		return nil
	}

	candidates := make([]Entry, 0)
	for _, e := range entries {
		if e.DeletedAt != nil || !e.RemainingQuantity.IsPositive() {
			continue
		}
		if matches(e) {
			candidates = append(candidates, e)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return candidateLess(candidates[i], candidates[j])
	})
	return candidates
}

func candidateLess(a, b Entry) bool {
	if !a.EntryTime.Equal(b.EntryTime) {
		return a.EntryTime.Before(b.EntryTime)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// OverCloseError reports an exit fill whose quantity exceeds the total
// remaining quantity of the matched entries. No partial allocation is applied;
// services map this error to HTTP 422 with Available and Entries in the
// response details.
type OverCloseError struct {
	Requested decimal.Decimal
	Available decimal.Decimal
	Entries   []Entry
}

func (e *OverCloseError) Error() string {
	return fmt.Sprintf("over-closing: requested %s, available %s", e.Requested, e.Available)
}

// ExitFill is a validated exit fill (one broker fill, possibly spanning
// several entries). Reason nil means infer the reason per matched entry.
// ReasonSource is used only when Reason is set and defaults to EXPLICIT when
// empty or not one of EXPLICIT/BROKER/MANUAL.
type ExitFill struct {
	Quantity     decimal.Decimal
	Price        decimal.Decimal
	ExecutedAt   time.Time
	Commission   decimal.Decimal
	Reason       *ExitReason
	ReasonSource ReasonSource
}

// AllocateExit resolves the matched entries and splits the fill FIFO across
// them, allocating the fill's commission pro-rata by quantity with the
// rounding remainder on the last allocation (see AllocateFillCommission).
//
// It returns one Exit per touched entry in FIFO order with EntryID, Quantity,
// Price, ExitTime, Commission (the allocated share), Reason and ReasonSource
// populated. The returned exits have no IDs, tracker, source or notes, and
// realized PnL/R are left zero: the caller assigns ID/provenance, persists the
// allocations, and computes PnL/R through RecalculateEntryExits once the new
// exits are combined with each entry's other active exits.
//
// histories maps entry ID to that entry's SL/TP change history; it is consulted
// only when fill.Reason is nil.
//
// Over-closing returns *OverCloseError and no allocations.
func AllocateExit(entries []Entry, rule MatchRule, fill ExitFill, histories map[string][]EntrySLTPHistory) ([]Exit, error) {
	if !fill.Quantity.IsPositive() {
		return nil, invalid("quantity", "quantity must be > 0")
	}
	if fill.Commission.IsNegative() {
		return nil, invalid("commission", "commission must be >= 0")
	}
	if fill.Reason != nil && !fill.Reason.Valid() {
		return nil, invalid("reason", "reason must be SL, TP, MANUAL or UNKNOWN")
	}

	candidates := SelectExitCandidates(entries, rule)
	available := decimal.Zero
	for _, e := range candidates {
		available = available.Add(e.RemainingQuantity)
	}
	if fill.Quantity.GreaterThan(available) {
		return nil, &OverCloseError{
			Requested: fill.Quantity,
			Available: available,
			Entries:   candidates,
		}
	}

	touched := make([]Entry, 0, len(candidates))
	quantities := make([]decimal.Decimal, 0, len(candidates))
	remaining := fill.Quantity
	for _, e := range candidates {
		if !remaining.IsPositive() {
			break
		}
		take := e.RemainingQuantity
		if take.GreaterThan(remaining) {
			take = remaining
		}
		touched = append(touched, e)
		quantities = append(quantities, take)
		remaining = remaining.Sub(take)
	}

	commissions, err := AllocateFillCommission(fill.Commission, quantities)
	if err != nil {
		return nil, err
	}

	allocations := make([]Exit, len(touched))
	for i, e := range touched {
		var reason ExitReason
		var source ReasonSource
		if fill.Reason != nil {
			reason = *fill.Reason
			source = explicitReasonSource(fill.ReasonSource)
		} else {
			reason = InferExitReason(e, histories[e.ID], fill.Price, fill.ExecutedAt)
			source = ReasonSourceInferred
		}
		allocations[i] = Exit{
			EntryID:      e.ID,
			Quantity:     quantities[i],
			Price:        fill.Price,
			ExitTime:     fill.ExecutedAt,
			Commission:   commissions[i],
			Reason:       reason,
			ReasonSource: source,
		}
	}
	return allocations, nil
}

// explicitReasonSource normalizes the provenance of a caller-supplied reason.
// EXPLICIT is the default; BROKER and MANUAL are accepted for the future
// broker path and manual corrections.
func explicitReasonSource(s ReasonSource) ReasonSource {
	switch s {
	case ReasonSourceExplicit, ReasonSourceBroker, ReasonSourceManual:
		return s
	default:
		return ReasonSourceExplicit
	}
}

// AllocateFillCommission splits a fill's total commission across its
// allocations pro-rata by quantity: round(commission × qty_i / totalQty, 6)
// half-up for each allocation except the last, which absorbs the rounding
// remainder so the allocations sum to commission exactly (§5.3). commission is
// expected at money precision (6 dp) and is not re-rounded. quantities must be
// non-empty with every quantity > 0; commission must be >= 0.
func AllocateFillCommission(commission decimal.Decimal, quantities []decimal.Decimal) ([]decimal.Decimal, error) {
	if commission.IsNegative() {
		return nil, invalid("commission", "commission must be >= 0")
	}
	if len(quantities) == 0 {
		return nil, invalid("quantity", "at least one quantity is required")
	}
	totalQty := decimal.Zero
	for _, q := range quantities {
		if !q.IsPositive() {
			return nil, invalid("quantity", "quantities must be > 0")
		}
		totalQty = totalQty.Add(q)
	}

	allocations := make([]decimal.Decimal, len(quantities))
	if len(quantities) == 1 {
		allocations[0] = commission
		return allocations, nil
	}
	sumPrior := decimal.Zero
	for i := 0; i < len(quantities)-1; i++ {
		share := commission.Mul(quantities[i]).DivRound(totalQty, MoneyPlaces)
		allocations[i] = share
		sumPrior = sumPrior.Add(share)
	}
	allocations[len(quantities)-1] = commission.Sub(sumPrior)
	return allocations, nil
}

// AllocateEntryCommission splits an entry's commission across its active exit
// allocations pro-rata by exit quantity (design §5.3 item 6 / PRD §6.4):
//
//   - each non-final active exit bears round(commission × q_i / Q, 6);
//   - the final active exit bears round(commission × closed / Q, 6) minus
//     the sum of the earlier shares, where closed = Σ active exit quantities.
//
// When the entry is fully closed (closed == Q), the allocations sum exactly to
// entry.commission. When it is only partially closed, they sum to
// round(commission × closed / Q, 6): entry commission is charged only for the
// quantity that has actually exited, and the share belonging to the still-open
// remaining quantity is not allocated yet. The last allocation in slice order
// absorbs the rounding remainder. Exit quantities must be non-empty, all > 0,
// and sum to at most entryQuantity; entryQuantity must be > 0 and commission
// >= 0. An empty exitQuantities returns an empty slice and no error.
func AllocateEntryCommission(commission, entryQuantity decimal.Decimal, exitQuantities []decimal.Decimal) ([]decimal.Decimal, error) {
	if !entryQuantity.IsPositive() {
		return nil, invalid("quantity", "entry quantity must be > 0")
	}
	if commission.IsNegative() {
		return nil, invalid("commission", "commission must be >= 0")
	}
	if len(exitQuantities) == 0 {
		return []decimal.Decimal{}, nil
	}
	closed := decimal.Zero
	for _, q := range exitQuantities {
		if !q.IsPositive() {
			return nil, invalid("quantity", "exit quantities must be > 0")
		}
		closed = closed.Add(q)
	}
	if closed.GreaterThan(entryQuantity) {
		return nil, invalid("quantity", "exit quantities exceed entry quantity")
	}

	allocations := make([]decimal.Decimal, len(exitQuantities))
	if len(exitQuantities) == 1 {
		allocations[0] = commission.Mul(closed).DivRound(entryQuantity, MoneyPlaces)
		return allocations, nil
	}
	sumPrior := decimal.Zero
	for i := 0; i < len(exitQuantities)-1; i++ {
		share := commission.Mul(exitQuantities[i]).DivRound(entryQuantity, MoneyPlaces)
		allocations[i] = share
		sumPrior = sumPrior.Add(share)
	}
	total := commission.Mul(closed).DivRound(entryQuantity, MoneyPlaces)
	allocations[len(exitQuantities)-1] = total.Sub(sumPrior)
	return allocations, nil
}

// ExitPnL computes the realized PnL and R-multiple for one exit allocation
// (PRD §6.4, design §5.3):
//
//	d = +1 for LONG, −1 for SHORT
//	realized_pnl = d × (exitPrice − entry.EntryPrice) × quantity
//	               − allocatedEntryFee − allocatedExitFee
//	realized_r   = realized_pnl / (|entry.EntryPrice − entry.InitialSL| × quantity)
//
// The returned PnL is rounded half-up to 6 dp (money precision). R is nil when
// entry.InitialSL is nil, when |entry.EntryPrice − entry.InitialSL| is zero, or
// when quantity is not positive; otherwise it is computed from the unrounded
// PnL against the exact initial risk and rounded half-up to 12 dp (return
// precision). allocatedEntryFee and allocatedExitFee are the already-rounded
// (6 dp) allocated fee shares. entry.Side is assumed valid (LONG or SHORT).
func ExitPnL(entry Entry, quantity, exitPrice, allocatedEntryFee, allocatedExitFee decimal.Decimal) (decimal.Decimal, *decimal.Decimal) {
	d := decimal.NewFromInt(1)
	if entry.Side == SideShort {
		d = decimal.NewFromInt(-1)
	}
	exactPnL := exitPrice.Sub(entry.EntryPrice).Mul(quantity).Mul(d).
		Sub(allocatedEntryFee).Sub(allocatedExitFee)
	pnl := RoundMoney(exactPnL)

	if entry.InitialSL == nil || !quantity.IsPositive() {
		return pnl, nil
	}
	riskPerUnit := entry.EntryPrice.Sub(*entry.InitialSL).Abs()
	if riskPerUnit.IsZero() {
		return pnl, nil
	}
	r := exactPnL.DivRound(riskPerUnit.Mul(quantity), ReturnPlaces)
	return pnl, &r
}

// RecalculateEntryExits recalculates the allocated entry fee, realized PnL
// and realized R for all active exit allocations of entry.
//
// Entry commission is split across the active exits pro-rata by quantity (see
// AllocateEntryCommission), with the last active exit in canonical order
// absorbing the rounding remainder. Canonical order is (ExitTime, CreatedAt,
// ID) ASC — the same FIFO rule as candidate entries. The input slice is not
// mutated; soft-deleted exits (DeletedAt != nil) are ignored. The result is in
// canonical order. Each exit's Commission is treated as its already-allocated
// share of the exit fill's commission and is left unchanged.
func RecalculateEntryExits(entry Entry, exits []Exit) ([]Exit, error) {
	active := make([]Exit, 0, len(exits))
	for _, ex := range exits {
		if ex.DeletedAt != nil {
			continue
		}
		if ex.EntryID != "" && ex.EntryID != entry.ID {
			return nil, fmt.Errorf("core: exit belongs to entry %q, want %q", ex.EntryID, entry.ID)
		}
		active = append(active, ex)
	}
	sort.SliceStable(active, func(i, j int) bool {
		return exitLess(active[i], active[j])
	})
	if len(active) == 0 {
		return active, nil
	}

	quantities := make([]decimal.Decimal, len(active))
	for i := range active {
		quantities[i] = active[i].Quantity
	}
	fees, err := AllocateEntryCommission(entry.Commission, entry.Quantity, quantities)
	if err != nil {
		return nil, err
	}
	for i := range active {
		pnl, r := ExitPnL(entry, active[i].Quantity, active[i].Price, fees[i], active[i].Commission)
		active[i].RealizedPnL = pnl
		active[i].RealizedR = r
	}
	return active, nil
}

func exitLess(a, b Exit) bool {
	if !a.ExitTime.Equal(b.ExitTime) {
		return a.ExitTime.Before(b.ExitTime)
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.ID < b.ID
}

// InferExitReason infers whether an exit at price and executedAt hit the stop
// loss or take profit of entry (§5.3 item 7 / PRD §3.1).
//
// The SL and TP levels in effect are resolved independently: from history
// (this entry's entry_sl_tp_history rows), the latest row per field with
// ChangedAt <= executedAt, falling back to entry.InitialSL / entry.InitialTP
// when no history row applies. A history row with a nil NewPrice clears that
// level. Rows with equal ChangedAt are broken deterministically by larger ID
// (ULID order), and by later input position when IDs also match.
//
// LONG: price <= SL → SL; price >= TP → TP. SHORT: price >= SL → SL;
// price <= TP → TP. SL is tested before TP so a mis-oriented or overlapping
// pair resolves conservatively to SL. If no tested condition holds, or the
// needed level is unset, the result is UNKNOWN.
func InferExitReason(entry Entry, history []EntrySLTPHistory, price decimal.Decimal, executedAt time.Time) ExitReason {
	sl, tp := levelsAt(entry, history, executedAt)
	switch entry.Side {
	case SideLong:
		if sl != nil && price.LessThanOrEqual(*sl) {
			return ExitReasonSL
		}
		if tp != nil && price.GreaterThanOrEqual(*tp) {
			return ExitReasonTP
		}
	case SideShort:
		if sl != nil && price.GreaterThanOrEqual(*sl) {
			return ExitReasonSL
		}
		if tp != nil && price.LessThanOrEqual(*tp) {
			return ExitReasonTP
		}
	}
	return ExitReasonUnknown
}

// levelsAt resolves the SL and TP levels in effect for entry at time at.
func levelsAt(entry Entry, history []EntrySLTPHistory, at time.Time) (sl, tp *decimal.Decimal) {
	sl = entry.InitialSL
	tp = entry.InitialTP
	var slAt, tpAt time.Time
	var slID, tpID string
	haveSL, haveTP := false, false
	for _, h := range history {
		if h.ChangedAt.After(at) {
			continue
		}
		switch h.Field {
		case SLTPFieldSL:
			if !haveSL || historyRowAfter(h, slAt, slID) {
				sl = h.NewPrice
				slAt, slID, haveSL = h.ChangedAt, h.ID, true
			}
		case SLTPFieldTP:
			if !haveTP || historyRowAfter(h, tpAt, tpID) {
				tp = h.NewPrice
				tpAt, tpID, haveTP = h.ChangedAt, h.ID, true
			}
		}
	}
	return sl, tp
}

// historyRowAfter reports whether row h sorts after the current best
// (bestAt, bestID): later ChangedAt wins; equal ChangedAt breaks by larger ID;
// equal timestamps and IDs keep the later input row.
func historyRowAfter(h EntrySLTPHistory, bestAt time.Time, bestID string) bool {
	if h.ChangedAt.After(bestAt) {
		return true
	}
	if h.ChangedAt.Before(bestAt) {
		return false
	}
	if h.ID != bestID {
		return h.ID > bestID
	}
	return true
}

// ResolveExitReason returns the stored reason and reason_source for an exit
// allocation. A valid explicit reason always wins: its source is
// explicitSource when that is EXPLICIT, BROKER or MANUAL, otherwise EXPLICIT.
// With no valid explicit reason, the reason is inferred via InferExitReason
// and the source is INFERRED.
func ResolveExitReason(entry Entry, history []EntrySLTPHistory, price decimal.Decimal, executedAt time.Time, explicit *ExitReason, explicitSource ReasonSource) (ExitReason, ReasonSource) {
	if explicit != nil && explicit.Valid() {
		return *explicit, explicitReasonSource(explicitSource)
	}
	return InferExitReason(entry, history, price, executedAt), ReasonSourceInferred
}
