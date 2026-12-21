package services

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// LedgerService orchestrates every ledger mutation: it owns the transaction,
// locks the tracker row, calls the pure domain functions in app/core, persists
// through a Store (repositories in production), writes audit snapshots and the
// tracker's valuation dirty marker in the same transaction, and finally calls
// the optional post-commit valuation recompute hook.
type LedgerService struct {
	store         Store
	now           func() time.Time
	effectiveDate EffectiveDateFunc
	calendar      *CachedEffectiveDate
	trigger       ValuationTrigger
	logger        *slog.Logger
	newIDFunc     func(now time.Time) (string, error)
	entropy       *ulid.LockedMonotonicReader
}

// Config configures LedgerService. Zero values select production defaults:
// time.Now, DefaultEffectiveDate (NY calendar date), no recompute trigger,
// slog.Default, and monotonic ULID ids from crypto/rand.
//
// Calendar, when non-nil and EffectiveDate is nil, enables the design §6.1
// calendar-aware effective trade date using the shared market-data cache
// (clients.CachedSource in production). EffectiveDate is the simple injected
// function seam (tests/legacy) and takes precedence when both are set.
type Config struct {
	Now           func() time.Time
	EffectiveDate EffectiveDateFunc
	Calendar      EffectiveDateSource
	Trigger       ValuationTrigger
	Logger        *slog.Logger
	NewID         func(now time.Time) (string, error)
}

// NewLedgerService builds a LedgerService over store.
func NewLedgerService(store Store, cfg Config) *LedgerService {
	s := &LedgerService{
		store:         store,
		now:           cfg.Now,
		effectiveDate: cfg.EffectiveDate,
		trigger:       cfg.Trigger,
		logger:        cfg.Logger,
		newIDFunc:     cfg.NewID,
		entropy: &ulid.LockedMonotonicReader{
			MonotonicReader: ulid.Monotonic(rand.Reader, 0),
		},
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.effectiveDate == nil {
		if cfg.Calendar != nil {
			s.calendar = NewCachedEffectiveDate(cfg.Calendar, s.logger)
		} else {
			s.effectiveDate = DefaultEffectiveDate
		}
	}
	return s
}

func (s *LedgerService) currentTime() time.Time {
	return normalizeTime(s.now())
}

// effectiveDates returns the EffectiveDateFunc for one mutation. When a
// calendar source is configured it pre-fetches the sessions needed to resolve
// timestamps (outside any tracker row lock) and returns a pure in-memory
// resolver; otherwise it returns the injected EffectiveDateFunc or default.
//
// Callers pass every timestamp the mutation can stamp dirty from, including
// old timestamps pre-read before WithTrackerTx and any new patch timestamps.
// If a concurrent mutation changes a row's timestamp between that pre-read and
// the lock, the un-prefetched timestamp falls back to the New York calendar
// date with a warning and the write still succeeds.
func (s *LedgerService) effectiveDates(ctx context.Context, timestamps ...time.Time) EffectiveDateFunc {
	if s.calendar != nil {
		return s.calendar.Prefetch(ctx, timestamps...)
	}
	return s.effectiveDate
}

func (s *LedgerService) newID(now time.Time) (string, error) {
	if s.newIDFunc != nil {
		return s.newIDFunc(now)
	}
	id, err := ulid.New(ulid.Timestamp(now), s.entropy)
	if err != nil {
		return "", fmt.Errorf("services: generate ulid: %w", err)
	}
	return id.String(), nil
}

func normalizeActor(a core.Actor) (core.Actor, error) {
	if a == "" {
		return core.ActorAPI, nil
	}
	if !a.Valid() {
		return "", validationError("actor", "actor must be api, ui or framework")
	}
	return a, nil
}

func (s *LedgerService) insertAudit(ctx context.Context, tx Tx, now time.Time, trackerID, entityType, entityID string, action core.AuditAction, before, after json.RawMessage, actor core.Actor) error {
	id, err := s.newID(now)
	if err != nil {
		return err
	}
	return tx.InsertAudit(ctx, core.AuditLog{
		ID:         id,
		TrackerID:  trackerID,
		EntityType: entityType,
		EntityID:   entityID,
		Action:     action,
		Before:     before,
		After:      after,
		At:         now,
		Actor:      actor,
	})
}

// recomputeAfterCommit calls the injected ValuationTrigger after the write
// transaction has committed. A recompute failure is logged and swallowed: the
// write is already durable and the dirty marker remains set for retry.
func (s *LedgerService) recomputeAfterCommit(ctx context.Context, trackerID string) {
	if s.trigger == nil {
		return
	}
	if err := s.trigger.Recompute(ctx, trackerID); err != nil {
		s.logger.Warn("valuation recompute failed after commit; dirty marker retained",
			"tracker_id", trackerID, "err", err)
	}
}

func minDate(dates ...core.Date) core.Date {
	var out core.Date
	for _, d := range dates {
		if d == "" {
			continue
		}
		if out == "" || d < out {
			out = d
		}
	}
	return out
}

func earlierDirty(current *core.Date, candidate core.Date) core.Date {
	if current != nil && *current < candidate {
		return *current
	}
	return candidate
}

// defaultSource resolves an omitted entry/exit source: framework writes
// inherit the tracker mode (live/backtest); api/ui writes default to manual.
func defaultSource(actor core.Actor, tracker *core.Tracker) core.Source {
	if actor == core.ActorFramework && tracker != nil {
		if s := core.Source(tracker.Mode); s.Valid() {
			return s
		}
	}
	return core.SourceManual
}

// warningsForEntry computes the non-fatal SL/TP warnings from the entry's
// CURRENT levels. On create current_sl/current_tp equal initial_sl/initial_tp;
// on patch, warnings reflect the levels in effect after the mutation (including
// a current-level correction, clearing via null, or an initial correction that
// auto-moves an untouched current level).
func warningsForEntry(e core.Entry, now time.Time) []core.WarningCode {
	_, warnings, err := core.ValidateEntryInput(core.EntryInput{
		Symbol:     e.Symbol,
		Side:       e.Side,
		Quantity:   e.Quantity,
		Price:      e.EntryPrice,
		ExecutedAt: e.EntryTime,
		Commission: e.Commission,
		InitialSL:  e.CurrentSL,
		InitialTP:  e.CurrentTP,
	}, now)
	if err != nil {
		return nil
	}
	return warnings
}

func sumExitQuantities(exits []core.Exit) decimal.Decimal {
	total := decimal.Zero
	for _, ex := range exits {
		total = total.Add(ex.Quantity)
	}
	return total
}

func findExit(exits []core.Exit, id string) *core.Exit {
	for i := range exits {
		if exits[i].ID == id {
			return &exits[i]
		}
	}
	return nil
}

// --- tracker reads ---

// GetTracker returns a tracker by id (ErrNotFound → 404).
func (s *LedgerService) GetTracker(ctx context.Context, id string) (*core.Tracker, error) {
	t, err := s.store.GetTrackerByID(ctx, id)
	if err != nil {
		return nil, wrapNotFound(err, "tracker", id)
	}
	return t, nil
}

// ListTrackers returns trackers matching filter.
func (s *LedgerService) ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	return s.store.ListTrackers(ctx, filter)
}

// GetAudit lists audit records matching filter.
func (s *LedgerService) GetAudit(ctx context.Context, filter AuditFilter) ([]core.AuditLog, error) {
	return s.store.ListAudit(ctx, filter)
}

// --- tracker mutations ---

func normalizeTrackerInput(key string, in TrackerInput, now time.Time) (string, TrackerInput, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", TrackerInput{}, validationError("key", "key is required")
	}
	if len(key) > 128 {
		return "", TrackerInput{}, validationError("key", "key must be at most 128 characters")
	}
	if !in.Mode.Valid() {
		return "", TrackerInput{}, validationError("mode", "mode must be live or backtest")
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "", TrackerInput{}, validationError("name", "name is required")
	}
	in.BaseCurrency = strings.ToUpper(strings.TrimSpace(in.BaseCurrency))
	if in.BaseCurrency == "" {
		in.BaseCurrency = "USD"
	}
	if len(in.BaseCurrency) != 3 {
		return "", TrackerInput{}, validationError("base_currency", "base_currency must be a 3-letter code")
	}
	if in.StartedAt.IsZero() {
		return "", TrackerInput{}, validationError("started_at", "timestamp is required")
	}
	if in.StartedAt.After(now.Add(core.MaxFutureSkew)) {
		return "", TrackerInput{}, validationError("started_at", fmt.Sprintf("timestamp is too far in the future (max %s ahead)", core.MaxFutureSkew))
	}
	in.StartedAt = normalizeTime(in.StartedAt)
	if in.EndedAt != nil {
		if in.EndedAt.IsZero() {
			return "", TrackerInput{}, validationError("ended_at", "timestamp must not be zero")
		}
		ended := normalizeTime(*in.EndedAt)
		if ended.Before(in.StartedAt) {
			return "", TrackerInput{}, validationError("ended_at", "ended_at must not be before started_at")
		}
		if ended.After(now.Add(core.MaxFutureSkew)) {
			return "", TrackerInput{}, validationError("ended_at", fmt.Sprintf("timestamp is too far in the future (max %s ahead)", core.MaxFutureSkew))
		}
		in.EndedAt = &ended
	}
	if len(in.Meta) > 0 {
		if !json.Valid(in.Meta) {
			return "", TrackerInput{}, validationError("meta", "meta must be valid JSON")
		}
		in.Meta = append(json.RawMessage(nil), in.Meta...)
	} else {
		in.Meta = nil
	}
	in.StrategyName = cloneStringPtr(in.StrategyName)
	in.RunID = cloneStringPtr(in.RunID)
	in.BrokerAccount = cloneStringPtr(in.BrokerAccount)
	return key, in, nil
}

// UpsertTracker creates a tracker or updates its framework-owned fields,
// preserving user-owned notes/tags/archived. It audits CREATE/UPDATE in the
// same transaction and updates last_seen_at.
//
// Dirty marker rules:
//   - create: dirty from the effective date of started_at (so valuation runs
//     over the new tracker's range);
//   - update: if started_at or ended_at changed, dirty from the earliest
//     effective date among the old and new started_at/ended_at boundaries
//     (a range change affects valuation from the earliest affected date);
//   - update without a range change: last_seen_at is refreshed but no dirty
//     marker is set.
func (s *LedgerService) UpsertTracker(ctx context.Context, key string, in TrackerInput, actor core.Actor) (*core.Tracker, bool, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, false, err
	}
	now := s.currentTime()
	key, in, err = normalizeTrackerInput(key, in, now)
	if err != nil {
		return nil, false, err
	}

	// Pre-fetch the calendar sessions needed for the new range boundaries and
	// (best effort) the existing tracker's boundaries before opening the write
	// transaction, so no calendar I/O happens inside it.
	var prefetch []time.Time
	if s.calendar != nil {
		prefetch = append(prefetch, in.StartedAt)
		if in.EndedAt != nil {
			prefetch = append(prefetch, *in.EndedAt)
		}
		if existing, getErr := s.store.GetTrackerByKey(ctx, key); getErr == nil {
			prefetch = append(prefetch, existing.StartedAt)
			if existing.EndedAt != nil {
				prefetch = append(prefetch, *existing.EndedAt)
			}
		}
	}
	eff := s.effectiveDates(ctx, prefetch...)

	var result *core.Tracker
	var created, dirty bool
	err = s.store.WithTx(ctx, func(tx Tx) error {
		existing, getErr := tx.GetTrackerByKey(ctx, key)
		if getErr != nil && !errors.Is(getErr, ErrNotFound) {
			return getErr
		}
		if getErr == nil {
			before := cloneTracker(*existing)
			updated := cloneTracker(*existing)
			updated.Mode = in.Mode
			updated.Name = in.Name
			updated.StrategyName = in.StrategyName
			updated.RunID = in.RunID
			updated.BrokerAccount = in.BrokerAccount
			updated.BaseCurrency = in.BaseCurrency
			updated.StartedAt = in.StartedAt
			updated.EndedAt = in.EndedAt
			updated.Meta = in.Meta
			updated.LastSeenAt = now
			updated.UpdatedAt = now

			rangeChanged := !existing.StartedAt.Equal(in.StartedAt) || !timePtrEqual(existing.EndedAt, in.EndedAt)
			stored, err := tx.UpsertTracker(ctx, updated)
			if err != nil {
				return err
			}
			b, err := trackerSnapshotJSON(before)
			if err != nil {
				return err
			}
			a, err := trackerSnapshotJSON(*stored)
			if err != nil {
				return err
			}
			if err := s.insertAudit(ctx, tx, now, stored.ID, EntityTracker, stored.ID, core.AuditActionUpdate, b, a, actor); err != nil {
				return err
			}
			if rangeChanged {
				dates := []core.Date{eff(existing.StartedAt), eff(in.StartedAt)}
				if existing.EndedAt != nil {
					dates = append(dates, eff(*existing.EndedAt))
				}
				if in.EndedAt != nil {
					dates = append(dates, eff(*in.EndedAt))
				}
				d := minDate(dates...)
				if err := tx.SetDirtyFrom(ctx, stored.ID, d); err != nil {
					return err
				}
				merged := earlierDirty(existing.ValuationDirtyFrom, d)
				stored.ValuationDirtyFrom = &merged
				dirty = true
			}
			result = stored
			created = false
			return nil
		}

		id, err := s.newID(now)
		if err != nil {
			return err
		}
		fresh := core.Tracker{
			ID:            id,
			Key:           key,
			Mode:          in.Mode,
			Name:          in.Name,
			StrategyName:  in.StrategyName,
			RunID:         in.RunID,
			BrokerAccount: in.BrokerAccount,
			BaseCurrency:  in.BaseCurrency,
			StartedAt:     in.StartedAt,
			EndedAt:       in.EndedAt,
			Meta:          in.Meta,
			CreatedAt:     now,
			UpdatedAt:     now,
			LastSeenAt:    now,
		}
		stored, err := tx.UpsertTracker(ctx, fresh)
		if err != nil {
			return err
		}
		a, err := trackerSnapshotJSON(*stored)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, stored.ID, EntityTracker, stored.ID, core.AuditActionCreate, nil, a, actor); err != nil {
			return err
		}
		d := eff(stored.StartedAt)
		if err := tx.SetDirtyFrom(ctx, stored.ID, d); err != nil {
			return err
		}
		stored.ValuationDirtyFrom = &d
		result = stored
		created = true
		dirty = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if dirty {
		s.recomputeAfterCommit(ctx, result.ID)
	}
	return result, created, nil
}

// PatchTracker updates only user-owned tracker fields (notes, tags, archived),
// auditing UPDATE in the same transaction. It never touches framework fields
// or the dirty marker. An all-equal patch is a no-op (no audit row).
func (s *LedgerService) PatchTracker(ctx context.Context, id string, patch TrackerPatch, actor core.Actor) (*core.Tracker, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, err
	}
	now := s.currentTime()

	var result *core.Tracker
	err = s.store.WithTrackerTx(ctx, id, func(tx Tx, tracker *core.Tracker) error {
		before := cloneTracker(*tracker)
		notes := before.Notes
		tags := before.Tags
		archived := before.Archived
		changed := false
		if patch.Notes.Set {
			v := cloneStringPtr(patch.Notes.Value)
			if !strPtrEqual(notes, v) {
				notes = v
				changed = true
			}
		}
		if patch.Tags.Set {
			v := normalizeTags(patch.Tags.Value)
			if !slices.Equal(tags, v) {
				tags = v
				changed = true
			}
		}
		if patch.Archived.Set && archived != patch.Archived.Value {
			archived = patch.Archived.Value
			changed = true
		}
		if !changed {
			result = tracker
			return nil
		}
		if err := tx.UpdateTrackerUserFields(ctx, id, notes, tags, archived); err != nil {
			return err
		}
		after := cloneTracker(before)
		after.Notes = notes
		after.Tags = tags
		after.Archived = archived
		after.UpdatedAt = now
		b, err := trackerSnapshotJSON(before)
		if err != nil {
			return err
		}
		a, err := trackerSnapshotJSON(after)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, id, EntityTracker, id, core.AuditActionUpdate, b, a, actor); err != nil {
			return err
		}
		result = &after
		return nil
	})
	if err != nil {
		return nil, wrapNotFound(err, "tracker", id)
	}
	return result, nil
}

// --- entry reads ---

// GetEntry returns an active entry with its active exit allocations, SL/TP
// history and realized totals. RealizedPnL is the sum of active exit
// allocation PnLs; RealizedR is the trade R-multiple (PRD §6.4):
// total realized PnL / (|entry.price − initial_sl| × entry.quantity), rounded
// half-up to 12 dp, or nil when initial_sl is nil or
// |entry.price − initial_sl| == 0. Soft-deleted or unknown ids return
// ErrNotFound.
func (s *LedgerService) GetEntry(ctx context.Context, id string) (*EntryDetail, error) {
	entry, err := s.store.GetEntryActiveByID(ctx, id)
	if err != nil {
		return nil, wrapNotFound(err, "entry", id)
	}
	exits, err := s.store.ListActiveExitsByEntry(ctx, entry.ID)
	if err != nil {
		return nil, err
	}
	if exits == nil {
		exits = []core.Exit{}
	}
	history, err := s.store.ListHistoryByEntry(ctx, entry.ID)
	if err != nil {
		return nil, err
	}
	if history == nil {
		history = []core.EntrySLTPHistory{}
	}
	totalExact := decimal.Zero
	for _, ex := range exits {
		totalExact = totalExact.Add(ex.RealizedPnL)
	}
	var tradeR *decimal.Decimal
	if entry.InitialSL != nil && entry.Quantity.IsPositive() {
		riskPerUnit := entry.EntryPrice.Sub(*entry.InitialSL).Abs()
		if !riskPerUnit.IsZero() {
			r := totalExact.DivRound(riskPerUnit.Mul(entry.Quantity), core.ReturnPlaces)
			tradeR = &r
		}
	}
	return &EntryDetail{
		Entry:       *entry,
		Exits:       exits,
		History:     history,
		RealizedPnL: core.RoundMoney(totalExact),
		RealizedR:   tradeR,
	}, nil
}

// ListEntries lists active entries of a tracker matching filter. Unknown
// trackers return ErrNotFound.
func (s *LedgerService) ListEntries(ctx context.Context, trackerID string, filter EntryFilter) ([]core.Entry, error) {
	if _, err := s.store.GetTrackerByID(ctx, trackerID); err != nil {
		return nil, wrapNotFound(err, "tracker", trackerID)
	}
	return s.store.ListEntriesByTracker(ctx, trackerID, filter)
}

// --- entry mutations ---

// CreateEntry inserts a new entry fill after locking the tracker row.
//
// Source defaults when omitted: a framework actor inherits the tracker mode
// (live/backtest); api/ui actors default to manual. An explicitly supplied
// source is validated and used as-is.
//
// External_id dedupe: an active entry with the same (tracker, external_id) is
// returned with created=false after comparing the economically relevant
// normalized request fingerprint (symbol, side, quantity, entry price, entry
// time, commission, initial_sl, initial_tp); a mismatch returns
// ErrFingerprintMismatch (409). An external_id belonging to a soft-deleted
// entry returns *DeletedRecordError (409).
//
// On create it audits CREATE, sets the tracker dirty from the entry's
// effective date and runs the post-commit recompute hook.
func (s *LedgerService) CreateEntry(ctx context.Context, trackerID string, in CreateEntryInput, actor core.Actor) (*core.Entry, []core.WarningCode, bool, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, nil, false, err
	}
	now := s.currentTime()
	validated, warnings, err := core.ValidateEntryInput(in.EntryInput, now)
	if err != nil {
		return nil, nil, false, mapCoreError(err)
	}
	validated.ExecutedAt = normalizeTime(validated.ExecutedAt)
	if in.Source != "" && !in.Source.Valid() {
		return nil, nil, false, validationError("source", "source must be live, backtest or manual")
	}
	externalID := normalizeOptionalTrimmed(in.ExternalID)
	orderRef := normalizeOptionalTrimmed(in.OrderRef)
	notes := cloneStringPtr(in.Notes)
	tags := normalizeTags(in.Tags)
	eff := s.effectiveDates(ctx, validated.ExecutedAt)

	var result *core.Entry
	var created, dirty bool
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		source := in.Source
		if source == "" {
			source = defaultSource(actor, tracker)
		}
		if externalID != nil {
			existing, err := tx.GetEntryByExternalID(ctx, trackerID, *externalID)
			if err == nil {
				if existing.DeletedAt != nil {
					return &DeletedRecordError{Entity: EntityEntry, ExternalID: *externalID}
				}
				if !entryFingerprintEqual(*existing, validated) {
					return fmt.Errorf("%w: entry external_id %q", ErrFingerprintMismatch, *externalID)
				}
				result = existing
				created = false
				return nil
			}
			if !errors.Is(err, ErrNotFound) {
				return err
			}
		}

		id, err := s.newID(now)
		if err != nil {
			return err
		}
		e := core.Entry{
			ID:                id,
			TrackerID:         trackerID,
			ExternalID:        externalID,
			OrderRef:          orderRef,
			Symbol:            validated.Symbol,
			Side:              validated.Side,
			Quantity:          validated.Quantity,
			RemainingQuantity: validated.Quantity,
			EntryPrice:        validated.Price,
			EntryTime:         validated.ExecutedAt,
			Commission:        validated.Commission,
			InitialSL:         cloneDecPtr(validated.InitialSL),
			InitialTP:         cloneDecPtr(validated.InitialTP),
			CurrentSL:         cloneDecPtr(validated.InitialSL),
			CurrentTP:         cloneDecPtr(validated.InitialTP),
			Status:            core.EntryStatusOpen,
			Source:            source,
			Notes:             notes,
			Tags:              tags,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		if err := tx.InsertEntry(ctx, e); err != nil {
			return err
		}
		stored, err := tx.GetEntryActiveByID(ctx, id)
		if err != nil {
			return err
		}
		after, err := entrySnapshotJSON(*stored)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityEntry, id, core.AuditActionCreate, nil, after, actor); err != nil {
			return err
		}
		if err := tx.SetDirtyFrom(ctx, trackerID, eff(stored.EntryTime)); err != nil {
			return err
		}
		result = stored
		created = true
		dirty = true
		return nil
	})
	if err != nil {
		return nil, nil, false, wrapNotFound(err, "tracker", trackerID)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return result, warnings, created, nil
}

func (s *LedgerService) appendHistory(histories *[]core.EntrySLTPHistory, now time.Time, entryID string, field core.SLTPField, oldPrice, newPrice *decimal.Decimal) error {
	id, err := s.newID(now)
	if err != nil {
		return err
	}
	*histories = append(*histories, core.EntrySLTPHistory{
		ID:        id,
		EntryID:   entryID,
		Field:     field,
		OldPrice:  cloneDecPtr(oldPrice),
		NewPrice:  cloneDecPtr(newPrice),
		ChangedAt: now,
		Source:    core.SLTPHistorySourceUser,
	})
	return nil
}

// PatchEntry applies level changes and/or economic corrections to an active
// entry (design §5.5).
//
//   - StopLoss/TakeProfit write current_sl/current_tp and append history
//     (source=user) only when the value actually changes.
//   - InitialSL/InitialTP write initial_* and append history (source=user);
//     if the matching current level still equals the old initial value it is
//     moved too (with its own history row). Initial corrections recalculate
//     realized R (not PnL) on active exits and set the dirty marker.
//   - Price/quantity/commission/executed_at/symbol/side changes recalculate
//     allocated entry fee, realized PnL and R on all active exits, update
//     remaining_quantity/status when quantity changed, and set dirty from
//     min(old, new effective date). Existing INFERRED exit reasons are never
//     rewritten.
//   - Notes/tags-only changes are audited but do not recompute or set dirty.
//
// All persisted row changes (entry and any recalculated exits) are audited in
// the same transaction. If nothing changes, no audit/dirty/recompute occurs.
func (s *LedgerService) PatchEntry(ctx context.Context, id string, patch EntryPatch, actor core.Actor) (*core.Entry, []core.WarningCode, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, nil, err
	}
	now := s.currentTime()
	patch, err = normalizeEntryPatch(patch, now)
	if err != nil {
		return nil, nil, err
	}
	current, err := s.store.GetEntryActiveByID(ctx, id)
	if err != nil {
		return nil, nil, wrapNotFound(err, "entry", id)
	}
	trackerID := current.TrackerID
	prefetch := []time.Time{current.EntryTime}
	if patch.ExecutedAt.Set {
		prefetch = append(prefetch, patch.ExecutedAt.Value)
	}
	eff := s.effectiveDates(ctx, prefetch...)

	var result *core.Entry
	var dirty bool
	type exitChange struct {
		before core.Exit
		after  core.Exit
	}
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		entry, err := tx.GetEntryActiveByID(ctx, id)
		if err != nil {
			return wrapNotFound(err, "entry", id)
		}
		before := cloneEntry(*entry)
		updated := cloneEntry(*entry)

		var histories []core.EntrySLTPHistory

		// Initial-level corrections first; they may also move the matching
		// current level when it was never changed since entry.
		if patch.InitialSL.Set {
			newVal := cloneDecPtr(patch.InitialSL.Value)
			if !decPtrEqual(entry.InitialSL, newVal) {
				if err := s.appendHistory(&histories, now, entry.ID, core.SLTPFieldSL, entry.InitialSL, newVal); err != nil {
					return err
				}
				updated.InitialSL = newVal
				if decPtrEqual(entry.CurrentSL, entry.InitialSL) && !decPtrEqual(updated.CurrentSL, newVal) {
					if err := s.appendHistory(&histories, now, entry.ID, core.SLTPFieldSL, updated.CurrentSL, newVal); err != nil {
						return err
					}
					updated.CurrentSL = cloneDecPtr(newVal)
				}
			}
		}
		if patch.InitialTP.Set {
			newVal := cloneDecPtr(patch.InitialTP.Value)
			if !decPtrEqual(entry.InitialTP, newVal) {
				if err := s.appendHistory(&histories, now, entry.ID, core.SLTPFieldTP, entry.InitialTP, newVal); err != nil {
					return err
				}
				updated.InitialTP = newVal
				if decPtrEqual(entry.CurrentTP, entry.InitialTP) && !decPtrEqual(updated.CurrentTP, newVal) {
					if err := s.appendHistory(&histories, now, entry.ID, core.SLTPFieldTP, updated.CurrentTP, newVal); err != nil {
						return err
					}
					updated.CurrentTP = cloneDecPtr(newVal)
				}
			}
		}
		// Explicit current-level patches apply after the initial correction
		// auto-move, so an explicit stop_loss/take_profit wins.
		if patch.StopLoss.Set {
			newVal := cloneDecPtr(patch.StopLoss.Value)
			if !decPtrEqual(updated.CurrentSL, newVal) {
				if err := s.appendHistory(&histories, now, entry.ID, core.SLTPFieldSL, updated.CurrentSL, newVal); err != nil {
					return err
				}
				updated.CurrentSL = newVal
			}
		}
		if patch.TakeProfit.Set {
			newVal := cloneDecPtr(patch.TakeProfit.Value)
			if !decPtrEqual(updated.CurrentTP, newVal) {
				if err := s.appendHistory(&histories, now, entry.ID, core.SLTPFieldTP, updated.CurrentTP, newVal); err != nil {
					return err
				}
				updated.CurrentTP = newVal
			}
		}
		initialChanged := !decPtrEqual(before.InitialSL, updated.InitialSL) || !decPtrEqual(before.InitialTP, updated.InitialTP)

		economicChanged := false
		notesTagsChanged := false
		if patch.Price.Set && !patch.Price.Value.Equal(entry.EntryPrice) {
			updated.EntryPrice = patch.Price.Value
			economicChanged = true
		}
		if patch.Commission.Set && !patch.Commission.Value.Equal(entry.Commission) {
			updated.Commission = patch.Commission.Value
			economicChanged = true
		}
		if patch.ExecutedAt.Set && !patch.ExecutedAt.Value.Equal(entry.EntryTime) {
			updated.EntryTime = patch.ExecutedAt.Value
			economicChanged = true
		}
		if patch.Symbol.Set && patch.Symbol.Value != entry.Symbol {
			updated.Symbol = patch.Symbol.Value
			economicChanged = true
		}
		if patch.Side.Set && patch.Side.Value != entry.Side {
			updated.Side = patch.Side.Value
			economicChanged = true
		}
		if patch.Notes.Set {
			v := cloneStringPtr(patch.Notes.Value)
			if !strPtrEqual(entry.Notes, v) {
				updated.Notes = v
				notesTagsChanged = true
			}
		}
		if patch.Tags.Set {
			v := normalizeTags(patch.Tags.Value)
			if !slices.Equal(entry.Tags, v) {
				updated.Tags = v
				notesTagsChanged = true
			}
		}

		var activeExits []core.Exit
		exitsLoaded := false
		loadExits := func() error {
			if exitsLoaded {
				return nil
			}
			exits, err := tx.ListExitsByEntry(ctx, entry.ID, false)
			if err != nil {
				return err
			}
			activeExits = exits
			exitsLoaded = true
			return nil
		}

		if patch.Quantity.Set && !patch.Quantity.Value.Equal(entry.Quantity) {
			if err := loadExits(); err != nil {
				return err
			}
			closed := sumExitQuantities(activeExits)
			if patch.Quantity.Value.LessThan(closed) {
				return &EntryQuantityBelowExitsError{
					EntryID:   entry.ID,
					Requested: patch.Quantity.Value,
					Closed:    closed,
				}
			}
			updated.Quantity = patch.Quantity.Value
			updated.RemainingQuantity = patch.Quantity.Value.Sub(closed)
			status, err := core.DeriveEntryStatus(updated.Quantity, updated.RemainingQuantity)
			if err != nil {
				return mapCoreError(err)
			}
			updated.Status = status
			economicChanged = true
		}

		levelsChanged := len(histories) > 0
		if !levelsChanged && !initialChanged && !economicChanged && !notesTagsChanged {
			result = entry
			return nil
		}
		updated.UpdatedAt = now

		var exitChanges []exitChange
		if initialChanged || economicChanged {
			if err := loadExits(); err != nil {
				return err
			}
			recalc, err := core.RecalculateEntryExits(updated, activeExits)
			if err != nil {
				return mapCoreError(err)
			}
			for _, re := range recalc {
				old := findExit(activeExits, re.ID)
				if old == nil {
					continue
				}
				if old.RealizedPnL.Equal(re.RealizedPnL) && decPtrEqual(old.RealizedR, re.RealizedR) {
					continue
				}
				re.UpdatedAt = now
				exitChanges = append(exitChanges, exitChange{before: cloneExit(*old), after: cloneExit(re)})
			}
		}

		if err := tx.UpdateEntry(ctx, updated); err != nil {
			return err
		}
		for _, h := range histories {
			if err := tx.InsertHistory(ctx, h); err != nil {
				return err
			}
		}
		for _, ch := range exitChanges {
			if err := tx.UpdateExit(ctx, ch.after); err != nil {
				return err
			}
			storedExit, err := tx.GetExitActiveByID(ctx, ch.after.ID)
			if err != nil {
				return err
			}
			eb, err := exitSnapshotJSON(ch.before)
			if err != nil {
				return err
			}
			ea, err := exitSnapshotJSON(*storedExit)
			if err != nil {
				return err
			}
			if err := s.insertAudit(ctx, tx, now, trackerID, EntityExit, ch.after.ID, core.AuditActionUpdate, eb, ea, actor); err != nil {
				return err
			}
		}
		storedEntry, err := tx.GetEntryActiveByID(ctx, entry.ID)
		if err != nil {
			return err
		}
		b, err := entrySnapshotJSON(before)
		if err != nil {
			return err
		}
		a, err := entrySnapshotJSON(*storedEntry)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityEntry, entry.ID, core.AuditActionUpdate, b, a, actor); err != nil {
			return err
		}

		if initialChanged || economicChanged {
			d := minDate(eff(before.EntryTime), eff(updated.EntryTime))
			if err := tx.SetDirtyFrom(ctx, trackerID, d); err != nil {
				return err
			}
			dirty = true
		}
		result = storedEntry
		return nil
	})
	if err != nil {
		return nil, nil, wrapNotFound(err, "entry", id)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return result, warningsForEntry(*result, now), nil
}

// DeleteEntry soft-deletes an active entry only when it has no active exit
// allocations (otherwise *EntryHasExitsError → 422). It audits DELETE, sets
// dirty from the entry's effective date, and keeps SL/TP history rows.
func (s *LedgerService) DeleteEntry(ctx context.Context, id string, actor core.Actor) error {
	actor, err := normalizeActor(actor)
	if err != nil {
		return err
	}
	now := s.currentTime()
	current, err := s.store.GetEntryActiveByID(ctx, id)
	if err != nil {
		return wrapNotFound(err, "entry", id)
	}
	trackerID := current.TrackerID
	eff := s.effectiveDates(ctx, current.EntryTime)

	var dirty bool
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		entry, err := tx.GetEntryActiveByID(ctx, id)
		if err != nil {
			return wrapNotFound(err, "entry", id)
		}
		exits, err := tx.ListExitsByEntry(ctx, entry.ID, false)
		if err != nil {
			return err
		}
		if len(exits) > 0 {
			return &EntryHasExitsError{EntryID: entry.ID, ActiveExits: len(exits)}
		}
		before, err := entrySnapshotJSON(*entry)
		if err != nil {
			return err
		}
		if err := tx.SoftDeleteEntry(ctx, entry.ID, now); err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityEntry, entry.ID, core.AuditActionDelete, before, nil, actor); err != nil {
			return err
		}
		if err := tx.SetDirtyFrom(ctx, trackerID, eff(entry.EntryTime)); err != nil {
			return err
		}
		dirty = true
		return nil
	})
	if err != nil {
		return wrapNotFound(err, "entry", id)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return nil
}

// --- exit reads ---

// GetExit returns an active exit allocation by id.
func (s *LedgerService) GetExit(ctx context.Context, id string) (*core.Exit, error) {
	e, err := s.store.GetExitActiveByID(ctx, id)
	if err != nil {
		return nil, wrapNotFound(err, "exit", id)
	}
	return e, nil
}

// --- exit mutations ---

// CreateExit creates one exit allocation per matched entry, FIFO via
// core.SelectExitCandidates/AllocateExit (entry_id → order_ref → symbol).
//
// Source defaults when omitted: a framework actor inherits the tracker mode
// (live/backtest); api/ui actors default to manual. An explicitly supplied
// source is validated and used as-is.
//
// External_id dedupe: if any soft-deleted row shares (tracker, external_id),
// it returns *DeletedRecordError (409). Otherwise active rows sharing it are
// returned with created=false after fingerprint comparison (total quantity,
// price, exit time, total commission, reason classification); a mismatch
// returns ErrFingerprintMismatch (409).
//
// Over-closing returns *OverCloseError (422) and rolls back with no partial
// allocation. For each touched entry the entry's remaining quantity and
// derived status are updated, and entry commission is reallocated across all
// active exits (persisting any existing exit whose PnL/R changed). It audits
// CREATE per new allocation (and UPDATE for derived rows that changed), sets
// dirty from the earliest allocation effective date, and runs the recompute
// hook after commit.
func (s *LedgerService) CreateExit(ctx context.Context, trackerID string, in CreateExitInput, actor core.Actor) ([]core.Exit, bool, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, false, err
	}
	now := s.currentTime()
	validated, err := core.ValidateExitInput(in.ExitInput, now)
	if err != nil {
		return nil, false, mapCoreError(err)
	}
	validated.ExecutedAt = normalizeTime(validated.ExecutedAt)
	if in.Source != "" && !in.Source.Valid() {
		return nil, false, validationError("source", "source must be live, backtest or manual")
	}
	externalID := normalizeOptionalTrimmed(in.ExternalID)
	notes := cloneStringPtr(in.Notes)
	rule := core.MatchRule{
		EntryID:  strings.TrimSpace(in.EntryID),
		OrderRef: strings.TrimSpace(in.OrderRef),
		Symbol:   normalizeSymbol(in.Symbol),
	}
	fill := core.ExitFill{
		Quantity:   validated.Quantity,
		Price:      validated.Price,
		ExecutedAt: validated.ExecutedAt,
		Commission: validated.Commission,
		Reason:     validated.Reason,
	}
	eff := s.effectiveDates(ctx, validated.ExecutedAt)

	var result []core.Exit
	var created, dirty bool
	type exitChange struct {
		before core.Exit
		after  core.Exit
	}
	type entryChange struct {
		before core.Entry
		after  core.Entry
	}
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		source := in.Source
		if source == "" {
			source = defaultSource(actor, tracker)
		}
		if externalID != nil {
			rows, err := tx.ListExitsByExternalID(ctx, trackerID, *externalID)
			if err != nil {
				return err
			}
			if len(rows) > 0 {
				for _, r := range rows {
					if r.DeletedAt != nil {
						return &DeletedRecordError{Entity: EntityExit, ExternalID: *externalID}
					}
				}
				if !exitFingerprintEqual(rows, validated) {
					return fmt.Errorf("%w: exit external_id %q", ErrFingerprintMismatch, *externalID)
				}
				result = rows
				created = false
				return nil
			}
		}

		openEntries, err := tx.ListOpenEntriesByTracker(ctx, trackerID)
		if err != nil {
			return err
		}
		candidates := core.SelectExitCandidates(openEntries, rule)
		ids := make([]string, len(candidates))
		for i := range candidates {
			ids[i] = candidates[i].ID
		}
		historyRows, err := tx.ListHistoryByEntries(ctx, ids)
		if err != nil {
			return err
		}
		histories := make(map[string][]core.EntrySLTPHistory)
		for _, h := range historyRows {
			histories[h.EntryID] = append(histories[h.EntryID], h)
		}
		allocations, err := core.AllocateExit(openEntries, rule, fill, histories)
		if err != nil {
			return mapCoreError(err)
		}

		entryByID := make(map[string]core.Entry, len(openEntries))
		for _, e := range openEntries {
			entryByID[e.ID] = e
		}

		newExits := make([]core.Exit, len(allocations))
		for i, a := range allocations {
			id, err := s.newID(now)
			if err != nil {
				return err
			}
			newExits[i] = core.Exit{
				ID:           id,
				TrackerID:    trackerID,
				EntryID:      a.EntryID,
				ExternalID:   cloneStringPtr(externalID),
				Quantity:     a.Quantity,
				Price:        a.Price,
				ExitTime:     a.ExitTime,
				Commission:   a.Commission,
				Reason:       a.Reason,
				ReasonSource: a.ReasonSource,
				Source:       source,
				Notes:        cloneStringPtr(notes),
				CreatedAt:    now,
				UpdatedAt:    now,
			}
		}

		recalculatedNew := make(map[string]core.Exit, len(newExits))
		var existingChanges []exitChange
		var entryChanges []entryChange
		for i := range newExits {
			ne := newExits[i]
			entry, ok := entryByID[ne.EntryID]
			if !ok {
				return fmt.Errorf("services: allocation references unknown entry %s", ne.EntryID)
			}
			newRemaining := entry.RemainingQuantity.Sub(ne.Quantity)
			status, err := core.DeriveEntryStatus(entry.Quantity, newRemaining)
			if err != nil {
				return mapCoreError(err)
			}
			updatedEntry := entry
			updatedEntry.RemainingQuantity = newRemaining
			updatedEntry.Status = status
			updatedEntry.UpdatedAt = now

			existingExits, err := tx.ListExitsByEntry(ctx, ne.EntryID, false)
			if err != nil {
				return err
			}
			combined := make([]core.Exit, 0, len(existingExits)+1)
			combined = append(combined, existingExits...)
			combined = append(combined, ne)
			recalc, err := core.RecalculateEntryExits(updatedEntry, combined)
			if err != nil {
				return mapCoreError(err)
			}
			for _, re := range recalc {
				if re.ID == ne.ID {
					recalculatedNew[ne.ID] = re
					continue
				}
				old := findExit(existingExits, re.ID)
				if old == nil {
					continue
				}
				if old.RealizedPnL.Equal(re.RealizedPnL) && decPtrEqual(old.RealizedR, re.RealizedR) {
					continue
				}
				re.UpdatedAt = now
				existingChanges = append(existingChanges, exitChange{before: cloneExit(*old), after: cloneExit(re)})
			}
			entryChanges = append(entryChanges, entryChange{before: cloneEntry(entry), after: cloneEntry(updatedEntry)})
		}

		result = make([]core.Exit, len(newExits))
		for i, ne := range newExits {
			re := recalculatedNew[ne.ID]
			if err := tx.InsertExit(ctx, re); err != nil {
				return err
			}
			stored, err := tx.GetExitActiveByID(ctx, re.ID)
			if err != nil {
				return err
			}
			after, err := exitSnapshotJSON(*stored)
			if err != nil {
				return err
			}
			if err := s.insertAudit(ctx, tx, now, trackerID, EntityExit, re.ID, core.AuditActionCreate, nil, after, actor); err != nil {
				return err
			}
			result[i] = *stored
		}
		for _, ch := range existingChanges {
			if err := tx.UpdateExit(ctx, ch.after); err != nil {
				return err
			}
			stored, err := tx.GetExitActiveByID(ctx, ch.after.ID)
			if err != nil {
				return err
			}
			b, err := exitSnapshotJSON(ch.before)
			if err != nil {
				return err
			}
			a, err := exitSnapshotJSON(*stored)
			if err != nil {
				return err
			}
			if err := s.insertAudit(ctx, tx, now, trackerID, EntityExit, ch.after.ID, core.AuditActionUpdate, b, a, actor); err != nil {
				return err
			}
		}
		for _, ch := range entryChanges {
			if err := tx.UpdateEntryRemaining(ctx, ch.after.ID, ch.after.RemainingQuantity, ch.after.Status); err != nil {
				return err
			}
			stored, err := tx.GetEntryActiveByID(ctx, ch.after.ID)
			if err != nil {
				return err
			}
			b, err := entrySnapshotJSON(ch.before)
			if err != nil {
				return err
			}
			a, err := entrySnapshotJSON(*stored)
			if err != nil {
				return err
			}
			if err := s.insertAudit(ctx, tx, now, trackerID, EntityEntry, ch.after.ID, core.AuditActionUpdate, b, a, actor); err != nil {
				return err
			}
		}

		dates := make([]core.Date, len(allocations))
		for i := range allocations {
			dates[i] = eff(allocations[i].ExitTime)
		}
		if err := tx.SetDirtyFrom(ctx, trackerID, minDate(dates...)); err != nil {
			return err
		}
		created = true
		dirty = true
		return nil
	})
	if err != nil {
		return nil, false, wrapNotFound(err, "tracker", trackerID)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return result, created, nil
}

// PatchExit corrects an active exit allocation (design §5.4): price, quantity,
// commission, executed_at, reason and notes. A supplied reason sets
// reason_source = MANUAL; otherwise the stored reason is never re-inferred.
// The new quantity must keep the entry's sum of active exit quantities <=
// entry.quantity (otherwise *ExitQuantityExceedsEntryError → 422).
//
// Price/quantity/commission/executed_at changes reallocate the entry commission
// across all active exits and recalculate PnL/R and update entry
// remaining/status when quantity changed. ANY persisted change — including
// reason-only and notes-only edits — sets dirty from min(old, new effective
// date) and triggers recompute after commit; unlike entry notes/tags-only
// patches there is no no-recompute carve-out. Every persisted row change is
// audited in the same transaction.
func (s *LedgerService) PatchExit(ctx context.Context, id string, patch ExitPatch, actor core.Actor) (*core.Exit, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, err
	}
	now := s.currentTime()
	patch, err = normalizeExitPatch(patch, now)
	if err != nil {
		return nil, err
	}
	current, err := s.store.GetExitActiveByID(ctx, id)
	if err != nil {
		return nil, wrapNotFound(err, "exit", id)
	}
	trackerID := current.TrackerID
	prefetch := []time.Time{current.ExitTime}
	if patch.ExecutedAt.Set {
		prefetch = append(prefetch, patch.ExecutedAt.Value)
	}
	eff := s.effectiveDates(ctx, prefetch...)

	var result *core.Exit
	var dirty bool
	type exitChange struct {
		before core.Exit
		after  core.Exit
	}
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		exit, err := tx.GetExitActiveByID(ctx, id)
		if err != nil {
			return wrapNotFound(err, "exit", id)
		}
		entry, err := tx.GetEntryActiveByID(ctx, exit.EntryID)
		if err != nil {
			return wrapNotFound(err, "entry", exit.EntryID)
		}
		beforeExit := cloneExit(*exit)
		beforeEntry := cloneEntry(*entry)
		updated := cloneExit(*exit)

		var activeExits []core.Exit
		exitsLoaded := false
		loadExits := func() error {
			if exitsLoaded {
				return nil
			}
			exits, err := tx.ListExitsByEntry(ctx, exit.EntryID, false)
			if err != nil {
				return err
			}
			activeExits = exits
			exitsLoaded = true
			return nil
		}

		changed := false
		recalcNeeded := false
		quantityChanged := false
		if patch.Price.Set && !patch.Price.Value.Equal(exit.Price) {
			updated.Price = patch.Price.Value
			changed = true
			recalcNeeded = true
		}
		if patch.Commission.Set && !patch.Commission.Value.Equal(exit.Commission) {
			updated.Commission = patch.Commission.Value
			changed = true
			recalcNeeded = true
		}
		if patch.ExecutedAt.Set && !patch.ExecutedAt.Value.Equal(exit.ExitTime) {
			updated.ExitTime = patch.ExecutedAt.Value
			changed = true
			recalcNeeded = true
		}
		if patch.Quantity.Set && !patch.Quantity.Value.Equal(exit.Quantity) {
			if err := loadExits(); err != nil {
				return err
			}
			otherQty := decimal.Zero
			for _, ex := range activeExits {
				if ex.ID != exit.ID {
					otherQty = otherQty.Add(ex.Quantity)
				}
			}
			available := entry.Quantity.Sub(otherQty)
			if patch.Quantity.Value.GreaterThan(available) {
				return &ExitQuantityExceedsEntryError{
					ExitID:    exit.ID,
					EntryID:   entry.ID,
					Requested: patch.Quantity.Value,
					Available: available,
				}
			}
			updated.Quantity = patch.Quantity.Value
			changed = true
			quantityChanged = true
			recalcNeeded = true
		}
		if patch.Reason.Set {
			if updated.Reason != patch.Reason.Value || updated.ReasonSource != core.ReasonSourceManual {
				updated.Reason = patch.Reason.Value
				updated.ReasonSource = core.ReasonSourceManual
				changed = true
			}
		}
		if patch.Notes.Set {
			v := cloneStringPtr(patch.Notes.Value)
			if !strPtrEqual(updated.Notes, v) {
				updated.Notes = v
				changed = true
			}
		}
		if !changed {
			result = exit
			return nil
		}

		updatedEntry := cloneEntry(*entry)
		entryChanged := false
		if quantityChanged {
			if err := loadExits(); err != nil {
				return err
			}
			totalClosed := decimal.Zero
			for _, ex := range activeExits {
				if ex.ID == exit.ID {
					totalClosed = totalClosed.Add(updated.Quantity)
				} else {
					totalClosed = totalClosed.Add(ex.Quantity)
				}
			}
			newRemaining := entry.Quantity.Sub(totalClosed)
			status, err := core.DeriveEntryStatus(entry.Quantity, newRemaining)
			if err != nil {
				return mapCoreError(err)
			}
			if !newRemaining.Equal(entry.RemainingQuantity) || status != entry.Status {
				updatedEntry.RemainingQuantity = newRemaining
				updatedEntry.Status = status
				updatedEntry.UpdatedAt = now
				entryChanged = true
			}
		}

		var otherChanges []exitChange
		if recalcNeeded {
			if err := loadExits(); err != nil {
				return err
			}
			combined := make([]core.Exit, len(activeExits))
			for i, ex := range activeExits {
				if ex.ID == exit.ID {
					combined[i] = updated
				} else {
					combined[i] = ex
				}
			}
			recalc, err := core.RecalculateEntryExits(updatedEntry, combined)
			if err != nil {
				return mapCoreError(err)
			}
			for _, re := range recalc {
				if re.ID == exit.ID {
					updated = re
					continue
				}
				old := findExit(activeExits, re.ID)
				if old == nil {
					continue
				}
				if old.RealizedPnL.Equal(re.RealizedPnL) && decPtrEqual(old.RealizedR, re.RealizedR) {
					continue
				}
				re.UpdatedAt = now
				otherChanges = append(otherChanges, exitChange{before: cloneExit(*old), after: cloneExit(re)})
			}
		}

		updated.UpdatedAt = now
		if err := tx.UpdateExit(ctx, updated); err != nil {
			return err
		}
		storedExit, err := tx.GetExitActiveByID(ctx, updated.ID)
		if err != nil {
			return err
		}
		eb, err := exitSnapshotJSON(beforeExit)
		if err != nil {
			return err
		}
		ea, err := exitSnapshotJSON(*storedExit)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityExit, exit.ID, core.AuditActionUpdate, eb, ea, actor); err != nil {
			return err
		}
		for _, ch := range otherChanges {
			if err := tx.UpdateExit(ctx, ch.after); err != nil {
				return err
			}
			stored, err := tx.GetExitActiveByID(ctx, ch.after.ID)
			if err != nil {
				return err
			}
			b, err := exitSnapshotJSON(ch.before)
			if err != nil {
				return err
			}
			a, err := exitSnapshotJSON(*stored)
			if err != nil {
				return err
			}
			if err := s.insertAudit(ctx, tx, now, trackerID, EntityExit, ch.after.ID, core.AuditActionUpdate, b, a, actor); err != nil {
				return err
			}
		}
		if entryChanged {
			if err := tx.UpdateEntryRemaining(ctx, entry.ID, updatedEntry.RemainingQuantity, updatedEntry.Status); err != nil {
				return err
			}
			storedEntry, err := tx.GetEntryActiveByID(ctx, entry.ID)
			if err != nil {
				return err
			}
			b, err := entrySnapshotJSON(beforeEntry)
			if err != nil {
				return err
			}
			a, err := entrySnapshotJSON(*storedEntry)
			if err != nil {
				return err
			}
			if err := s.insertAudit(ctx, tx, now, trackerID, EntityEntry, entry.ID, core.AuditActionUpdate, b, a, actor); err != nil {
				return err
			}
		}

		d := minDate(eff(beforeExit.ExitTime), eff(updated.ExitTime))
		if err := tx.SetDirtyFrom(ctx, trackerID, d); err != nil {
			return err
		}
		dirty = true
		result = storedExit
		return nil
	})
	if err != nil {
		return nil, wrapNotFound(err, "exit", id)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return result, nil
}

// DeleteExit soft-deletes an active exit allocation, restores the entry's
// remaining quantity and derived status, reallocates entry commission and
// recalculates PnL/R across the remaining active exits of the entry, audits
// every persisted change, and sets dirty from the exit's effective date.
func (s *LedgerService) DeleteExit(ctx context.Context, id string, actor core.Actor) error {
	actor, err := normalizeActor(actor)
	if err != nil {
		return err
	}
	now := s.currentTime()
	current, err := s.store.GetExitActiveByID(ctx, id)
	if err != nil {
		return wrapNotFound(err, "exit", id)
	}
	trackerID := current.TrackerID
	eff := s.effectiveDates(ctx, current.ExitTime)

	var dirty bool
	type exitChange struct {
		before core.Exit
		after  core.Exit
	}
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		exit, err := tx.GetExitActiveByID(ctx, id)
		if err != nil {
			return wrapNotFound(err, "exit", id)
		}
		entry, err := tx.GetEntryActiveByID(ctx, exit.EntryID)
		if err != nil {
			return wrapNotFound(err, "entry", exit.EntryID)
		}
		beforeExit := cloneExit(*exit)
		beforeEntry := cloneEntry(*entry)
		activeBefore, err := tx.ListExitsByEntry(ctx, exit.EntryID, false)
		if err != nil {
			return err
		}

		beforeJSON, err := exitSnapshotJSON(beforeExit)
		if err != nil {
			return err
		}
		if err := tx.SoftDeleteExit(ctx, exit.ID, now); err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityExit, exit.ID, core.AuditActionDelete, beforeJSON, nil, actor); err != nil {
			return err
		}

		remainingExits := make([]core.Exit, 0, len(activeBefore))
		for _, ex := range activeBefore {
			if ex.ID != exit.ID {
				remainingExits = append(remainingExits, ex)
			}
		}
		closed := sumExitQuantities(remainingExits)
		newRemaining := entry.Quantity.Sub(closed)
		status, err := core.DeriveEntryStatus(entry.Quantity, newRemaining)
		if err != nil {
			return mapCoreError(err)
		}
		updatedEntry := cloneEntry(*entry)
		updatedEntry.RemainingQuantity = newRemaining
		updatedEntry.Status = status
		updatedEntry.UpdatedAt = now
		if err := tx.UpdateEntryRemaining(ctx, entry.ID, newRemaining, status); err != nil {
			return err
		}
		storedEntry, err := tx.GetEntryActiveByID(ctx, entry.ID)
		if err != nil {
			return err
		}
		eb, err := entrySnapshotJSON(beforeEntry)
		if err != nil {
			return err
		}
		ea, err := entrySnapshotJSON(*storedEntry)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityEntry, entry.ID, core.AuditActionUpdate, eb, ea, actor); err != nil {
			return err
		}

		if len(remainingExits) > 0 {
			recalc, err := core.RecalculateEntryExits(updatedEntry, remainingExits)
			if err != nil {
				return mapCoreError(err)
			}
			var changes []exitChange
			for _, re := range recalc {
				old := findExit(remainingExits, re.ID)
				if old == nil {
					continue
				}
				if old.RealizedPnL.Equal(re.RealizedPnL) && decPtrEqual(old.RealizedR, re.RealizedR) {
					continue
				}
				re.UpdatedAt = now
				changes = append(changes, exitChange{before: cloneExit(*old), after: cloneExit(re)})
			}
			for _, ch := range changes {
				if err := tx.UpdateExit(ctx, ch.after); err != nil {
					return err
				}
				stored, err := tx.GetExitActiveByID(ctx, ch.after.ID)
				if err != nil {
					return err
				}
				b, err := exitSnapshotJSON(ch.before)
				if err != nil {
					return err
				}
				a, err := exitSnapshotJSON(*stored)
				if err != nil {
					return err
				}
				if err := s.insertAudit(ctx, tx, now, trackerID, EntityExit, ch.after.ID, core.AuditActionUpdate, b, a, actor); err != nil {
					return err
				}
			}
		}

		if err := tx.SetDirtyFrom(ctx, trackerID, eff(exit.ExitTime)); err != nil {
			return err
		}
		dirty = true
		return nil
	})
	if err != nil {
		return wrapNotFound(err, "exit", id)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return nil
}

// --- cash flow reads ---

// GetCashFlow returns an active cash flow by id.
func (s *LedgerService) GetCashFlow(ctx context.Context, id string) (*core.CashFlow, error) {
	cf, err := s.store.GetCashFlowActiveByID(ctx, id)
	if err != nil {
		return nil, wrapNotFound(err, "cash flow", id)
	}
	return cf, nil
}

// ListCashFlows lists a tracker's active cash flows ordered by occurred_at.
// Unknown trackers return ErrNotFound.
func (s *LedgerService) ListCashFlows(ctx context.Context, trackerID string, from, to *time.Time) ([]core.CashFlow, error) {
	if _, err := s.store.GetTrackerByID(ctx, trackerID); err != nil {
		return nil, wrapNotFound(err, "tracker", trackerID)
	}
	if from != nil {
		f := from.UTC()
		from = &f
	}
	if to != nil {
		t := to.UTC()
		to = &t
	}
	return s.store.ListCashFlowsByTracker(ctx, trackerID, from, to)
}

// --- cash flow mutations ---

// CreateCashFlow validates/normalizes signs via core (DEPOSIT positive,
// WITHDRAWAL normalized negative, DIVIDEND positive, ADJUSTMENT signed),
// handles external_id replay/deleted conflicts like entries/exits, audits
// CREATE and sets dirty from the effective occurred date.
func (s *LedgerService) CreateCashFlow(ctx context.Context, trackerID string, in CreateCashFlowInput, actor core.Actor) (*core.CashFlow, bool, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, false, err
	}
	now := s.currentTime()
	validated, err := core.ValidateCashFlowInput(in.CashFlowInput, now)
	if err != nil {
		return nil, false, mapCoreError(err)
	}
	validated.OccurredAt = normalizeTime(validated.OccurredAt)
	symbol := normalizeCashFlowSymbol(in.Symbol)
	externalID := normalizeOptionalTrimmed(in.ExternalID)
	note := cloneStringPtr(in.Note)
	eff := s.effectiveDates(ctx, validated.OccurredAt)

	var result *core.CashFlow
	var created, dirty bool
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		if externalID != nil {
			existing, err := tx.FindCashFlowByExternalID(ctx, trackerID, *externalID)
			if err == nil {
				if existing.DeletedAt != nil {
					return &DeletedRecordError{Entity: EntityCashFlow, ExternalID: *externalID}
				}
				if !cashFlowFingerprintEqual(*existing, validated, symbol) {
					return fmt.Errorf("%w: cash flow external_id %q", ErrFingerprintMismatch, *externalID)
				}
				result = existing
				created = false
				return nil
			}
			if !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		id, err := s.newID(now)
		if err != nil {
			return err
		}
		cf := core.CashFlow{
			ID:         id,
			TrackerID:  trackerID,
			Type:       validated.Type,
			Amount:     validated.Amount,
			OccurredAt: validated.OccurredAt,
			Symbol:     symbol,
			ExternalID: externalID,
			Note:       note,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if err := tx.InsertCashFlow(ctx, cf); err != nil {
			return err
		}
		stored, err := tx.GetCashFlowActiveByID(ctx, id)
		if err != nil {
			return err
		}
		after, err := cashFlowSnapshotJSON(*stored)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityCashFlow, id, core.AuditActionCreate, nil, after, actor); err != nil {
			return err
		}
		if err := tx.SetDirtyFrom(ctx, trackerID, eff(stored.OccurredAt)); err != nil {
			return err
		}
		result = stored
		created = true
		dirty = true
		return nil
	})
	if err != nil {
		return nil, false, wrapNotFound(err, "tracker", trackerID)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return result, created, nil
}

// PatchCashFlow edits any mutable cash-flow field and re-validates the
// combined result with core (so e.g. changing type to DEPOSIT with a negative
// amount is a 400 validation error). It audits UPDATE and sets dirty from
// min(old, new effective date). Soft-deleted/unknown ids return ErrNotFound.
func (s *LedgerService) PatchCashFlow(ctx context.Context, id string, patch CashFlowPatch, actor core.Actor) (*core.CashFlow, error) {
	actor, err := normalizeActor(actor)
	if err != nil {
		return nil, err
	}
	now := s.currentTime()
	current, err := s.store.GetCashFlowActiveByID(ctx, id)
	if err != nil {
		return nil, wrapNotFound(err, "cash flow", id)
	}
	trackerID := current.TrackerID
	prefetch := []time.Time{current.OccurredAt}
	if patch.OccurredAt.Set {
		prefetch = append(prefetch, patch.OccurredAt.Value)
	}
	eff := s.effectiveDates(ctx, prefetch...)

	var result *core.CashFlow
	var dirty bool
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		cf, err := tx.GetCashFlowActiveByID(ctx, id)
		if err != nil {
			return wrapNotFound(err, "cash flow", id)
		}
		before := cloneCashFlow(*cf)
		updated := cloneCashFlow(*cf)
		if patch.Type.Set {
			updated.Type = patch.Type.Value
		}
		if patch.Amount.Set {
			updated.Amount = patch.Amount.Value
		}
		if patch.OccurredAt.Set {
			updated.OccurredAt = patch.OccurredAt.Value
		}
		if patch.Symbol.Set {
			updated.Symbol = normalizeCashFlowSymbol(patch.Symbol.Value)
		}
		if patch.Note.Set {
			updated.Note = cloneStringPtr(patch.Note.Value)
		}
		validated, err := core.ValidateCashFlowInput(core.CashFlowInput{
			Type:       updated.Type,
			Amount:     updated.Amount,
			OccurredAt: updated.OccurredAt,
		}, now)
		if err != nil {
			return mapCoreError(err)
		}
		updated.Type = validated.Type
		updated.Amount = validated.Amount
		updated.OccurredAt = normalizeTime(validated.OccurredAt)

		changed := updated.Type != before.Type ||
			!updated.Amount.Equal(before.Amount) ||
			!updated.OccurredAt.Equal(before.OccurredAt) ||
			!strPtrEqual(updated.Symbol, before.Symbol) ||
			!strPtrEqual(updated.Note, before.Note)
		if !changed {
			result = cf
			return nil
		}
		updated.UpdatedAt = now
		if err := tx.UpdateCashFlow(ctx, updated); err != nil {
			return err
		}
		stored, err := tx.GetCashFlowActiveByID(ctx, id)
		if err != nil {
			return err
		}
		b, err := cashFlowSnapshotJSON(before)
		if err != nil {
			return err
		}
		a, err := cashFlowSnapshotJSON(*stored)
		if err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityCashFlow, id, core.AuditActionUpdate, b, a, actor); err != nil {
			return err
		}
		d := minDate(eff(before.OccurredAt), eff(updated.OccurredAt))
		if err := tx.SetDirtyFrom(ctx, trackerID, d); err != nil {
			return err
		}
		dirty = true
		result = stored
		return nil
	})
	if err != nil {
		return nil, wrapNotFound(err, "cash flow", id)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return result, nil
}

// DeleteCashFlow soft-deletes an active cash flow, auditing DELETE and setting
// dirty from its effective occurred date. Soft-deleted/unknown ids return
// ErrNotFound.
func (s *LedgerService) DeleteCashFlow(ctx context.Context, id string, actor core.Actor) error {
	actor, err := normalizeActor(actor)
	if err != nil {
		return err
	}
	now := s.currentTime()
	current, err := s.store.GetCashFlowActiveByID(ctx, id)
	if err != nil {
		return wrapNotFound(err, "cash flow", id)
	}
	trackerID := current.TrackerID
	eff := s.effectiveDates(ctx, current.OccurredAt)

	var dirty bool
	err = s.store.WithTrackerTx(ctx, trackerID, func(tx Tx, tracker *core.Tracker) error {
		cf, err := tx.GetCashFlowActiveByID(ctx, id)
		if err != nil {
			return wrapNotFound(err, "cash flow", id)
		}
		before, err := cashFlowSnapshotJSON(*cf)
		if err != nil {
			return err
		}
		if err := tx.SoftDeleteCashFlow(ctx, cf.ID, now); err != nil {
			return err
		}
		if err := s.insertAudit(ctx, tx, now, trackerID, EntityCashFlow, cf.ID, core.AuditActionDelete, before, nil, actor); err != nil {
			return err
		}
		if err := tx.SetDirtyFrom(ctx, trackerID, eff(cf.OccurredAt)); err != nil {
			return err
		}
		dirty = true
		return nil
	})
	if err != nil {
		return wrapNotFound(err, "cash flow", id)
	}
	if dirty {
		s.recomputeAfterCommit(ctx, trackerID)
	}
	return nil
}
