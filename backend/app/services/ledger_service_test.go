package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/internal/memstore"
)

// --- test harness and helpers ---

type testHarness struct {
	t            *testing.T
	ctx          context.Context
	now          time.Time
	store        *memstore.Store
	svc          *LedgerService
	triggerCalls []string
	triggerErr   error
	// hook runs inside ValuationTrigger before triggerErr is returned.
	triggerHook func(trackerID string)
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError + 1}))
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	h := &testHarness{
		t:   t,
		ctx: context.Background(),
		now: time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC),
	}
	h.store = memstore.New(func() time.Time { return h.now })
	h.svc = NewLedgerService(h.store, Config{
		Now: func() time.Time { return h.now },
		Trigger: ValuationTriggerFunc(func(ctx context.Context, trackerID string) error {
			h.triggerCalls = append(h.triggerCalls, trackerID)
			if h.triggerHook != nil {
				h.triggerHook(trackerID)
			}
			return h.triggerErr
		}),
		Logger: discardLogger(),
	})
	return h
}

var (
	tImmediate = time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC)
	tStarted   = time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC)
	tEntry     = time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	tEntry2    = time.Date(2026, 12, 11, 15, 30, 0, 0, time.UTC)
	tExit1     = time.Date(2026, 12, 15, 16, 0, 0, 0, time.UTC)
	tExit2     = time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	tExit3     = time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)
)

func mustDec(t *testing.T, s string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(s)
	if err != nil {
		t.Fatalf("decimal %q: %v", s, err)
	}
	return d
}

func mustDecPtr(t *testing.T, s string) *decimal.Decimal {
	t.Helper()
	d := mustDec(t, s)
	return &d
}

func ptr[T any](v T) *T { return &v }

func (h *testHarness) seedTracker() *core.Tracker {
	h.t.Helper()
	tr, _, err := h.svc.UpsertTracker(h.ctx, "test-key", TrackerInput{
		Mode:          core.ModeLive,
		Name:          "Test Tracker",
		BaseCurrency:  "USD",
		StartedAt:     tStarted,
		StrategyName:  ptr("strat"),
		BrokerAccount: ptr("DU123"),
	}, core.ActorFramework)
	if err != nil {
		h.t.Fatalf("seedTracker UpsertTracker: %v", err)
	}
	h.reset(tr.ID)
	return tr
}

// reset clears setup side effects (audit rows, dirty marker, trigger calls) so
// a test can assert on the operation under test in isolation.
func (h *testHarness) reset(trackerID string) {
	h.store.ResetSetup(true, trackerID)
	h.triggerCalls = nil
	h.triggerErr = nil
	h.triggerHook = nil
}

func baseEntryInput(t *testing.T, symbol string, side core.Side, qty, price, sl, tp string, at time.Time) CreateEntryInput {
	t.Helper()
	in := CreateEntryInput{
		EntryInput: core.EntryInput{
			Symbol:     symbol,
			Side:       side,
			Quantity:   mustDec(t, qty),
			Price:      mustDec(t, price),
			ExecutedAt: at,
		},
	}
	if sl != "" {
		in.InitialSL = mustDecPtr(t, sl)
	}
	if tp != "" {
		in.InitialTP = mustDecPtr(t, tp)
	}
	return in
}

func (h *testHarness) createEntry(trackerID string, in CreateEntryInput) *core.Entry {
	h.t.Helper()
	e, _, created, err := h.svc.CreateEntry(h.ctx, trackerID, in, core.ActorUI)
	if err != nil {
		h.t.Fatalf("CreateEntry: %v", err)
	}
	if !created {
		h.t.Fatalf("CreateEntry: expected created=true")
	}
	return e
}

func (h *testHarness) createExit(trackerID string, in CreateExitInput) []core.Exit {
	h.t.Helper()
	exits, created, err := h.svc.CreateExit(h.ctx, trackerID, in, core.ActorUI)
	if err != nil {
		h.t.Fatalf("CreateExit: %v", err)
	}
	if !created {
		h.t.Fatalf("CreateExit: expected created=true")
	}
	return exits
}

func (h *testHarness) audits(entityType string) []core.AuditLog {
	h.t.Helper()
	as, err := h.svc.GetAudit(h.ctx, AuditFilter{EntityType: entityType})
	if err != nil {
		h.t.Fatalf("GetAudit: %v", err)
	}
	return as
}

func decodeSnapshot(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	if len(raw) == 0 {
		t.Fatal("nil snapshot")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode snapshot %s: %v", raw, err)
	}
	return m
}

func snapshotField(t *testing.T, raw json.RawMessage, key string) any {
	t.Helper()
	m := decodeSnapshot(t, raw)
	v, ok := m[key]
	if !ok {
		t.Fatalf("snapshot missing field %q: %s", key, raw)
	}
	return v
}

func assertSnapshotString(t *testing.T, raw json.RawMessage, key, want string) {
	t.Helper()
	v := snapshotField(t, raw, key)
	got, _ := v.(string)
	if got != want {
		t.Fatalf("snapshot field %q = %#v, want %q (raw %s)", key, v, want, raw)
	}
}

func assertSnapshotNumber(t *testing.T, raw json.RawMessage, key, want string) {
	t.Helper()
	v := snapshotField(t, raw, key)
	n, ok := v.(json.Number)
	if !ok {
		t.Fatalf("snapshot field %q = %#v, want JSON number %s (raw %s)", key, v, want, raw)
	}
	if n.String() != want {
		t.Fatalf("snapshot field %q = %s, want %s (raw %s)", key, n, want, raw)
	}
}

func assertSnapshotNull(t *testing.T, raw json.RawMessage, key string) {
	t.Helper()
	v := snapshotField(t, raw, key)
	if v != nil {
		t.Fatalf("snapshot field %q = %#v, want null", key, v)
	}
}

func assertDecEqual(t *testing.T, label string, got decimal.Decimal, want string) {
	t.Helper()
	if !got.Equal(mustDec(t, want)) {
		t.Fatalf("%s = %s, want %s", label, got.String(), want)
	}
}

func assertDecPtrEqual(t *testing.T, label string, got *decimal.Decimal, want string) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s = nil, want %s", label, want)
	}
	assertDecEqual(t, label, *got, want)
}

func assertDecPtrNil(t *testing.T, label string, got *decimal.Decimal) {
	t.Helper()
	if got != nil {
		t.Fatalf("%s = %s, want nil", label, got.String())
	}
}

func assertDirty(t *testing.T, h *testHarness, trackerID, want string) {
	t.Helper()
	got := h.store.DirtyFrom(trackerID)
	if want == "" {
		if got != nil {
			t.Fatalf("dirty marker = %s, want nil", *got)
		}
		return
	}
	if got == nil || string(*got) != want {
		t.Fatalf("dirty marker = %v, want %s", got, want)
	}
}

func requireErrIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want errors.Is(%v)", err, target)
	}
}

func requireValidationError(t *testing.T, err error, field string) {
	t.Helper()
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error = %v, want *ValidationError", err)
	}
	if ve.Field != field {
		t.Fatalf("validation field = %q, want %q (err %v)", ve.Field, field, err)
	}
}

// splitAuditByAction counts audit rows by action.
func countAuditsByAction(t *testing.T, audits []core.AuditLog) map[core.AuditAction]int {
	t.Helper()
	out := make(map[core.AuditAction]int)
	for _, a := range audits {
		out[a.Action]++
	}
	return out
}

// --- tracker tests ---

func TestUpsertTrackerCreateUpdatePreservesUserFieldsAndAudits(t *testing.T) {
	h := newTestHarness(t)
	meta := json.RawMessage(`{"config":{"fast":10}}`)
	tr, created, err := h.svc.UpsertTracker(h.ctx, "strat-a", TrackerInput{
		Mode:          core.ModeLive,
		Name:          "Strat A",
		StrategyName:  ptr("sma"),
		RunID:         ptr("run-1"),
		BrokerAccount: ptr("DU123"),
		StartedAt:     tStarted,
		Meta:          meta,
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("UpsertTracker create: %v", err)
	}
	if !created {
		t.Fatal("created = false, want true")
	}
	if len(tr.ID) != 26 {
		t.Fatalf("tracker ID = %q, want 26-char ULID", tr.ID)
	}
	if tr.BaseCurrency != "USD" || tr.Key != "strat-a" || tr.Name != "Strat A" || tr.Mode != core.ModeLive {
		t.Fatalf("unexpected tracker fields: %+v", tr)
	}
	if tr.Notes != nil || tr.Tags != nil || tr.Archived {
		t.Fatalf("new tracker user fields not empty: notes=%v tags=%v archived=%v", tr.Notes, tr.Tags, tr.Archived)
	}
	if !tr.LastSeenAt.Equal(h.now) {
		t.Fatalf("LastSeenAt = %s, want %s", tr.LastSeenAt, h.now)
	}
	assertDirty(t, h, tr.ID, "2026-12-01")
	if len(h.triggerCalls) != 1 || h.triggerCalls[0] != tr.ID {
		t.Fatalf("trigger calls = %v, want [%s]", h.triggerCalls, tr.ID)
	}

	audits := h.audits(EntityTracker)
	if len(audits) != 1 || audits[0].Action != core.AuditActionCreate || audits[0].Actor != core.ActorFramework {
		t.Fatalf("audit rows = %+v", audits)
	}
	if audits[0].Before != nil {
		t.Fatalf("CREATE before = %s, want nil", audits[0].Before)
	}
	assertSnapshotString(t, audits[0].After, "id", tr.ID)
	assertSnapshotString(t, audits[0].After, "key", "strat-a")
	assertSnapshotString(t, audits[0].After, "mode", "live")
	assertSnapshotString(t, audits[0].After, "started_at", rfc3339Time(tStarted))
	if got := snapshotField(t, audits[0].After, "meta"); got == nil {
		t.Fatal("snapshot meta = nil")
	}

	// User-owned PATCH sets notes/tags/archived without touching dirty.
	h.store.ResetSetup(true, tr.ID)
	h.triggerCalls = nil
	patched, err := h.svc.PatchTracker(h.ctx, tr.ID, TrackerPatch{
		Notes:    Some(ptr("my notes")),
		Tags:     Some([]string{"core", "swing"}),
		Archived: Some(true),
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchTracker: %v", err)
	}
	if patched.Notes == nil || *patched.Notes != "my notes" || len(patched.Tags) != 2 || !patched.Archived {
		t.Fatalf("patched user fields: %+v", patched)
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("user-only tracker patch called trigger: %v", h.triggerCalls)
	}
	puAudits := h.audits(EntityTracker)
	if len(puAudits) != 1 || puAudits[0].Action != core.AuditActionUpdate || puAudits[0].Actor != core.ActorUI {
		t.Fatalf("patch tracker audits = %+v", puAudits)
	}
	assertSnapshotNull(t, puAudits[0].Before, "notes")
	assertSnapshotString(t, puAudits[0].After, "notes", "my notes")
	if v, _ := snapshotField(t, puAudits[0].After, "archived").(bool); !v {
		t.Fatal("patched archived snapshot = false, want true")
	}

	// Framework upsert again: overwrites framework fields, preserves user
	// fields, updates last_seen_at, no dirty since range unchanged.
	h.now = h.now.Add(2 * time.Hour)
	h.store.ResetSetup(true, tr.ID)
	h.triggerCalls = nil
	tr2, created2, err := h.svc.UpsertTracker(h.ctx, "strat-a", TrackerInput{
		Mode:          core.ModeBacktest,
		Name:          "Strat A v2",
		StrategyName:  ptr("ema"),
		RunID:         ptr("run-2"),
		BrokerAccount: ptr("DU456"),
		BaseCurrency:  "eur",
		StartedAt:     tStarted,
		Meta:          json.RawMessage(`{"config":{"fast":20}}`),
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("UpsertTracker update: %v", err)
	}
	if created2 {
		t.Fatal("created = true on existing key, want false")
	}
	if tr2.ID != tr.ID {
		t.Fatalf("tracker id changed: %s -> %s", tr.ID, tr2.ID)
	}
	if tr2.Name != "Strat A v2" || tr2.Mode != core.ModeBacktest || tr2.BaseCurrency != "EUR" || *tr2.RunID != "run-2" {
		t.Fatalf("framework fields not updated: %+v", tr2)
	}
	if tr2.Notes == nil || *tr2.Notes != "my notes" || len(tr2.Tags) != 2 || !tr2.Archived {
		t.Fatalf("user fields not preserved: notes=%v tags=%v archived=%v", tr2.Notes, tr2.Tags, tr2.Archived)
	}
	if !tr2.LastSeenAt.Equal(h.now) {
		t.Fatalf("LastSeenAt = %s, want %s", tr2.LastSeenAt, h.now)
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("upsert without range change called trigger: %v", h.triggerCalls)
	}
	upAudits := h.audits(EntityTracker)
	if len(upAudits) != 1 || upAudits[0].Action != core.AuditActionUpdate {
		t.Fatalf("upsert update audits = %+v", upAudits)
	}
	assertSnapshotString(t, upAudits[0].Before, "name", "Strat A")
	assertSnapshotString(t, upAudits[0].After, "name", "Strat A v2")
	assertSnapshotString(t, upAudits[0].After, "notes", "my notes")

	// Validation error: no tx mutation/audit.
	_, _, err = h.svc.UpsertTracker(h.ctx, "bad", TrackerInput{Mode: core.Mode("nope"), Name: "x", StartedAt: tStarted}, core.ActorAPI)
	requireValidationError(t, err, "mode")
	_, _, err = h.svc.UpsertTracker(h.ctx, "bad", TrackerInput{Mode: core.ModeLive, Name: "x", StartedAt: tStarted}, core.Actor("robot"))
	requireValidationError(t, err, "actor")
	futureEnd := h.now.Add(48 * time.Hour)
	_, _, err = h.svc.UpsertTracker(h.ctx, "bad-ended", TrackerInput{Mode: core.ModeBacktest, Name: "x", StartedAt: tStarted, EndedAt: &futureEnd}, core.ActorAPI)
	requireValidationError(t, err, "ended_at")
}

func TestUpsertTrackerRangeChangeSetsDirtyFromMinOldNew(t *testing.T) {
	h := newTestHarness(t)
	tr, _, err := h.svc.UpsertTracker(h.ctx, "range-key", TrackerInput{
		Mode: core.ModeBacktest, Name: "Range", StartedAt: time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC),
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	h.store.ResetSetup(true, tr.ID)
	h.triggerCalls = nil

	// started_at moves later: min(old Dec 5, new Dec 8) = Dec 5.
	_, _, err = h.svc.UpsertTracker(h.ctx, "range-key", TrackerInput{
		Mode: core.ModeBacktest, Name: "Range", StartedAt: time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC),
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("update 1: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-05")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// started_at moves earlier: min(old Dec 8, new Dec 1) = Dec 1.
	h.store.ResetSetup(false, tr.ID)
	h.triggerCalls = nil
	_, _, err = h.svc.UpsertTracker(h.ctx, "range-key", TrackerInput{
		Mode: core.ModeBacktest, Name: "Range", StartedAt: time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC),
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("update 2: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-01")

	// ended_at changes: dirty from earliest boundary (started_at Dec 1).
	h.store.ResetSetup(false, tr.ID)
	ended := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	_, _, err = h.svc.UpsertTracker(h.ctx, "range-key", TrackerInput{
		Mode: core.ModeBacktest, Name: "Range", StartedAt: time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC), EndedAt: &ended,
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("update 3: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-12-01")

	// LEAST semantics: an earlier dirty marker is never overwritten by a later one.
	h.store.ResetSetup(false, tr.ID)
	_ = h.store.WithTrackerTx(h.ctx, tr.ID, func(tx Tx, _ *core.Tracker) error {
		return tx.SetDirtyFrom(h.ctx, tr.ID, "2026-11-30")
	})
	_, _, err = h.svc.UpsertTracker(h.ctx, "range-key", TrackerInput{
		Mode: core.ModeBacktest, Name: "Range", StartedAt: time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC), EndedAt: &ended,
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("update 4: %v", err)
	}
	assertDirty(t, h, tr.ID, "2026-11-30")
}

// --- entry tests ---

func TestCreateEntryWarningsReplayMismatchDeletedAndAuditDirty(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()

	in := CreateEntryInput{
		EntryInput: core.EntryInput{
			Symbol:     " aapl ",
			Side:       core.SideLong,
			Quantity:   mustDec(t, "10"),
			Price:      mustDec(t, "100"),
			ExecutedAt: tEntry,
			Commission: mustDec(t, "1.25"),
			InitialSL:  mustDecPtr(t, "95"),
		},
		OrderRef:   ptr("ref-1"),
		ExternalID: ptr("ext-1"),
		Source:     core.SourceLive,
		Notes:      ptr("initial"),
		Tags:       []string{"breakout"},
	}
	e, warnings, created, err := h.svc.CreateEntry(h.ctx, tr.ID, in, core.ActorFramework)
	if err != nil {
		t.Fatalf("CreateEntry: %v", err)
	}
	if !created {
		t.Fatal("created = false, want true")
	}
	if len(warnings) != 1 || warnings[0] != core.WarnMissingTP {
		t.Fatalf("warnings = %v, want [MISSING_TP]", warnings)
	}
	if len(e.ID) != 26 || e.Symbol != "AAPL" || e.Side != core.SideLong {
		t.Fatalf("entry = %+v", e)
	}
	assertDecEqual(t, "quantity", e.Quantity, "10")
	assertDecEqual(t, "remaining", e.RemainingQuantity, "10")
	assertDecEqual(t, "price", e.EntryPrice, "100")
	assertDecEqual(t, "commission", e.Commission, "1.25")
	assertDecPtrEqual(t, "initial_sl", e.InitialSL, "95")
	assertDecPtrEqual(t, "current_sl", e.CurrentSL, "95")
	assertDecPtrNil(t, "initial_tp", e.InitialTP)
	assertDecPtrNil(t, "current_tp", e.CurrentTP)
	if e.Status != core.EntryStatusOpen || e.Source != core.SourceLive {
		t.Fatalf("status/source = %s/%s", e.Status, e.Source)
	}
	if e.OrderRef == nil || *e.OrderRef != "ref-1" || e.ExternalID == nil || *e.ExternalID != "ext-1" {
		t.Fatalf("provenance = order_ref %v external_id %v", e.OrderRef, e.ExternalID)
	}
	if e.Notes == nil || *e.Notes != "initial" || len(e.Tags) != 1 || e.Tags[0] != "breakout" {
		t.Fatalf("notes/tags = %v/%v", e.Notes, e.Tags)
	}
	if !e.EntryTime.Equal(tEntry) {
		t.Fatalf("EntryTime = %s, want %s", e.EntryTime, tEntry)
	}
	assertDirty(t, h, tr.ID, "2026-12-10")
	if len(h.triggerCalls) != 1 || h.triggerCalls[0] != tr.ID {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	audits := h.audits(EntityEntry)
	if len(audits) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(audits))
	}
	if audits[0].Action != core.AuditActionCreate || audits[0].Actor != core.ActorFramework || audits[0].Before != nil {
		t.Fatalf("audit row = %+v", audits[0])
	}
	assertSnapshotString(t, audits[0].After, "id", e.ID)
	assertSnapshotString(t, audits[0].After, "symbol", "AAPL")
	assertSnapshotNumber(t, audits[0].After, "quantity", "10")
	assertSnapshotNumber(t, audits[0].After, "entry_price", "100")
	assertSnapshotNumber(t, audits[0].After, "commission", "1.25")
	assertSnapshotNumber(t, audits[0].After, "initial_sl", "95")
	assertSnapshotNull(t, audits[0].After, "initial_tp")
	assertSnapshotString(t, audits[0].After, "status", "OPEN")
	assertSnapshotString(t, audits[0].After, "source", "live")
	assertSnapshotString(t, audits[0].After, "entry_time", rfc3339Time(tEntry))

	// Idempotent replay: same economic fields, different non-economic fields.
	h.store.ResetSetup(true, tr.ID)
	h.triggerCalls = nil
	replay := in
	replay.OrderRef = ptr("different-ref")
	replay.Notes = ptr("retry note")
	replay.Source = core.SourceManual
	replay.Tags = []string{"other"}
	got, replayWarnings, created, err := h.svc.CreateEntry(h.ctx, tr.ID, replay, core.ActorFramework)
	if err != nil {
		t.Fatalf("replay CreateEntry: %v", err)
	}
	if created {
		t.Fatal("replay created = true, want false")
	}
	if got.ID != e.ID {
		t.Fatalf("replay id = %s, want %s", got.ID, e.ID)
	}
	if len(replayWarnings) != 1 || replayWarnings[0] != core.WarnMissingTP {
		t.Fatalf("replay warnings = %v", replayWarnings)
	}
	if len(h.audits(EntityEntry)) != 0 {
		t.Fatal("replay wrote audit row")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("replay triggered recompute: %v", h.triggerCalls)
	}

	// Fingerprint mismatch: changed economic field -> 409 sentinel.
	mismatch := in
	mismatch.Price = mustDec(t, "101")
	_, _, _, err = h.svc.CreateEntry(h.ctx, tr.ID, mismatch, core.ActorFramework)
	requireErrIs(t, err, ErrFingerprintMismatch)
	if len(h.audits(EntityEntry)) != 0 {
		t.Fatal("fingerprint mismatch wrote audit row")
	}

	// Mis-oriented levels produce warnings, never rejection.
	badLevels := baseEntryInput(t, "MSFT", core.SideLong, "5", "100", "105", "90", tEntry)
	badLevels.ExternalID = ptr("ext-mis")
	e2, warnings2, created2, err := h.svc.CreateEntry(h.ctx, tr.ID, badLevels, core.ActorAPI)
	if err != nil {
		t.Fatalf("mis-oriented create: %v", err)
	}
	if !created2 {
		t.Fatal("mis-oriented entry not created")
	}
	if len(warnings2) != 2 || warnings2[0] != core.WarnSLAboveEntry || warnings2[1] != core.WarnTPBelowEntry {
		t.Fatalf("mis-oriented warnings = %v", warnings2)
	}

	// Soft delete, then replaying the external_id is a 409 deleted-record conflict.
	if err := h.svc.DeleteEntry(h.ctx, e2.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	h.store.ResetSetup(true, tr.ID)
	h.triggerCalls = nil
	_, _, _, err = h.svc.CreateEntry(h.ctx, tr.ID, badLevels, core.ActorFramework)
	var dre *DeletedRecordError
	if !errors.As(err, &dre) {
		t.Fatalf("error = %v, want *DeletedRecordError", err)
	}
	if err.Error() != "external_id belongs to a deleted record" {
		t.Fatalf("error string = %q", err.Error())
	}
	if dre.ExternalID != "ext-mis" || dre.Entity != EntityEntry {
		t.Fatalf("DeletedRecordError = %+v", dre)
	}
	if len(h.audits(EntityEntry)) != 0 {
		t.Fatal("deleted conflict wrote audit row")
	}
	if got := h.store.ActiveExitCount(); got != 0 {
		t.Fatalf("active exits = %d", got)
	}

	// Validation error leaves nothing.
	invalid := baseEntryInput(t, "AAPL", core.SideLong, "0", "100", "95", "", tEntry)
	_, _, _, err = h.svc.CreateEntry(h.ctx, tr.ID, invalid, core.ActorUI)
	requireValidationError(t, err, "quantity")
	if len(h.audits(EntityEntry)) != 0 {
		t.Fatal("validation error wrote audit")
	}

	// Unknown tracker -> ErrNotFound.
	_, _, _, err = h.svc.CreateEntry(h.ctx, "missing-tracker", baseEntryInput(t, "AAPL", core.SideLong, "1", "100", "", "", tEntry), core.ActorUI)
	requireErrIs(t, err, ErrNotFound)
}

func TestCreateEntryDefaultsToManualSourceAndAutoPlannedRR(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	in := baseEntryInput(t, "aapl", core.SideLong, "10", "100", "90", "110", tEntry)
	e, _, created, err := h.svc.CreateEntry(h.ctx, tr.ID, in, core.ActorUI)
	if err != nil || !created {
		t.Fatalf("CreateEntry: %v created=%v", err, created)
	}
	if e.Source != core.SourceManual {
		t.Fatalf("default source = %q, want manual", e.Source)
	}
	rr := core.PlannedRR(*e)
	assertDecPtrEqual(t, "planned_rr", rr, "1")
	audits := h.audits(EntityEntry)
	if len(audits) != 1 {
		t.Fatalf("audits = %d", len(audits))
	}
	assertSnapshotNumber(t, audits[0].After, "planned_rr", "1")
}

func TestGetEntryDetailWithExitsHistoryAndTotals(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry))
	h.reset(tr.ID)

	// Exit 4 @ 110 -> TP inferred; PnL (110-100)*4 = 40, R 40/(10*4) = 1.
	exits := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "4"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   e.ID,
	})
	if len(exits) != 1 {
		t.Fatalf("allocations = %d", len(exits))
	}
	// Exit 2 @ 95 -> between levels -> UNKNOWN; PnL -10, R -0.5.
	exits2 := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "2"), Price: mustDec(t, "95"), ExecutedAt: tExit2},
		EntryID:   e.ID,
	})
	if len(exits2) != 1 {
		t.Fatalf("allocations2 = %d", len(exits2))
	}

	if _, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{StopLoss: Some(mustDecPtr(t, "98"))}, core.ActorUI); err != nil {
		t.Fatalf("PatchEntry SL: %v", err)
	}

	detail, err := h.svc.GetEntry(h.ctx, e.ID)
	if err != nil {
		t.Fatalf("GetEntry: %v", err)
	}
	if detail.Entry.ID != e.ID {
		t.Fatalf("entry id = %s", detail.Entry.ID)
	}
	assertDecEqual(t, "remaining", detail.Entry.RemainingQuantity, "4")
	if detail.Entry.Status != core.EntryStatusPartiallyClosed {
		t.Fatalf("status = %s, want PARTIALLY_CLOSED", detail.Entry.Status)
	}
	if len(detail.Exits) != 2 {
		t.Fatalf("exits = %d, want 2", len(detail.Exits))
	}
	if len(detail.History) != 1 || detail.History[0].Field != core.SLTPFieldSL ||
		detail.History[0].Source != core.SLTPHistorySourceUser {
		t.Fatalf("history = %+v", detail.History)
	}
	assertDecEqual(t, "realized total pnl", detail.RealizedPnL, "30")
	// Trade R = total realized PnL / (|entry - initial_sl| * entry.quantity)
	// = 30 / (|100 - 90| * 10) = 0.3 (PRD §6.4).
	assertDecPtrEqual(t, "realized trade r", detail.RealizedR, "0.3")

	// Entry without initial_sl: nil R (even with no exits).
	noExits := h.createEntry(tr.ID, baseEntryInput(t, "MSFT", core.SideLong, "5", "50", "", "", tEntry2))
	detail2, err := h.svc.GetEntry(h.ctx, noExits.ID)
	if err != nil {
		t.Fatalf("GetEntry no exits: %v", err)
	}
	assertDecEqual(t, "no-exit pnl", detail2.RealizedPnL, "0")
	assertDecPtrNil(t, "no-exit r", detail2.RealizedR)
	if len(detail2.Exits) != 0 || len(detail2.History) != 0 {
		t.Fatalf("expected empty exits/history: %+v", detail2)
	}

	// Entry with initial_sl and no exits: trade R is 0.
	openWithSL := h.createEntry(tr.ID, baseEntryInput(t, "NVDA", core.SideLong, "5", "50", "45", "60", tEntry2))
	detail3, err := h.svc.GetEntry(h.ctx, openWithSL.ID)
	if err != nil {
		t.Fatalf("GetEntry open with SL: %v", err)
	}
	assertDecEqual(t, "open pnl", detail3.RealizedPnL, "0")
	assertDecPtrEqual(t, "open trade r", detail3.RealizedR, "0")

	// Zero initial risk (|entry price - initial_sl| == 0) -> nil R.
	zeroRisk := h.createEntry(tr.ID, baseEntryInput(t, "TSLA", core.SideLong, "5", "50", "50", "60", tEntry2))
	h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "2"), Price: mustDec(t, "55"), ExecutedAt: tExit1},
		EntryID:   zeroRisk.ID,
	})
	detail4, err := h.svc.GetEntry(h.ctx, zeroRisk.ID)
	if err != nil {
		t.Fatalf("GetEntry zero risk: %v", err)
	}
	assertDecEqual(t, "zero-risk pnl", detail4.RealizedPnL, "10")
	assertDecPtrNil(t, "zero-risk r", detail4.RealizedR)

	// Unknown/deleted entries -> ErrNotFound.
	_, err = h.svc.GetEntry(h.ctx, "missing")
	requireErrIs(t, err, ErrNotFound)
	if err := h.svc.DeleteEntry(h.ctx, noExits.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	_, err = h.svc.GetEntry(h.ctx, noExits.ID)
	requireErrIs(t, err, ErrNotFound)
}

func TestPatchEntryCurrentLevelsIdempotentHistoryAndNoDirty(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "95", "110", tEntry))
	h.reset(tr.ID)

	updated, warnings, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{StopLoss: Some(mustDecPtr(t, "97"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry SL: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("warnings = %v, want none", warnings)
	}
	assertDecPtrEqual(t, "current_sl", updated.CurrentSL, "97")
	assertDecPtrEqual(t, "initial_sl unchanged", updated.InitialSL, "95")
	rows := h.store.HistoryRows(e.ID)
	if len(rows) != 1 {
		t.Fatalf("history rows = %d, want 1", len(rows))
	}
	if rows[0].Field != core.SLTPFieldSL || rows[0].Source != core.SLTPHistorySourceUser {
		t.Fatalf("history row = %+v", rows[0])
	}
	assertDecPtrEqual(t, "history old", rows[0].OldPrice, "95")
	assertDecPtrEqual(t, "history new", rows[0].NewPrice, "97")
	if !rows[0].ChangedAt.Equal(h.now) {
		t.Fatalf("history changed_at = %s, want %s", rows[0].ChangedAt, h.now)
	}
	audits := h.audits(EntityEntry)
	if len(audits) != 1 || audits[0].Action != core.AuditActionUpdate || audits[0].Actor != core.ActorUI {
		t.Fatalf("audits = %+v", audits)
	}
	if audits[0].Before == nil || audits[0].After == nil {
		t.Fatal("UPDATE audits must have before and after")
	}
	assertSnapshotNumber(t, audits[0].Before, "current_sl", "95")
	assertSnapshotNumber(t, audits[0].After, "current_sl", "97")
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("level-only patch triggered recompute: %v", h.triggerCalls)
	}

	// Idempotent retry: same value -> no new history, no audit, no dirty.
	updated2, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{StopLoss: Some(mustDecPtr(t, "97"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry repeat: %v", err)
	}
	if n := h.store.HistoryCount(e.ID); n != 1 {
		t.Fatalf("history count after repeat = %d, want 1", n)
	}
	if len(h.audits(EntityEntry)) != 1 {
		t.Fatalf("repeat patch wrote audit: %d", len(h.audits(EntityEntry)))
	}
	assertDecPtrEqual(t, "current_sl", updated2.CurrentSL, "97")
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("repeat patch triggered recompute: %v", h.triggerCalls)
	}

	// Clearing take_profit writes nil + history row (old 110 -> nil).
	updated3, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{TakeProfit: Some[*decimal.Decimal](nil)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry clear TP: %v", err)
	}
	assertDecPtrNil(t, "current_tp", updated3.CurrentTP)
	assertDecPtrEqual(t, "initial_tp unchanged", updated3.InitialTP, "110")
	rows = h.store.HistoryRows(e.ID)
	if len(rows) != 2 {
		t.Fatalf("history rows = %d, want 2", len(rows))
	}
	if rows[1].Field != core.SLTPFieldTP || rows[1].NewPrice != nil {
		t.Fatalf("TP history row = %+v", rows[1])
	}
	assertDecPtrEqual(t, "TP old", rows[1].OldPrice, "110")
	if len(h.audits(EntityEntry)) != 2 {
		t.Fatalf("audits after TP clear = %d", len(h.audits(EntityEntry)))
	}
	// Current-level edits still leave history source user and dirty nil.
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatal("clear TP triggered recompute")
	}
}

func TestPatchEntryWarningsUseCurrentLevels(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "95", "110", tEntry))
	h.reset(tr.ID)

	// Current SL above entry -> SL_ABOVE_ENTRY even though initial_sl stays 95.
	updated, warnings, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{StopLoss: Some(mustDecPtr(t, "105"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry SL above entry: %v", err)
	}
	if len(warnings) != 1 || warnings[0] != core.WarnSLAboveEntry {
		t.Fatalf("warnings = %v, want [SL_ABOVE_ENTRY]", warnings)
	}
	assertDecPtrEqual(t, "current_sl", updated.CurrentSL, "105")
	assertDecPtrEqual(t, "initial_sl unchanged", updated.InitialSL, "95")

	// Current TP below entry -> SL_ABOVE_ENTRY then TP_BELOW_ENTRY.
	updated, warnings, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{TakeProfit: Some(mustDecPtr(t, "90"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry TP below entry: %v", err)
	}
	if len(warnings) != 2 || warnings[0] != core.WarnSLAboveEntry || warnings[1] != core.WarnTPBelowEntry {
		t.Fatalf("warnings = %v, want [SL_ABOVE_ENTRY TP_BELOW_ENTRY]", warnings)
	}
	assertDecPtrEqual(t, "current_tp", updated.CurrentTP, "90")

	// Clearing current SL via null -> MISSING_SL then TP_BELOW_ENTRY.
	updated, warnings, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{StopLoss: Some[*decimal.Decimal](nil)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry clear SL: %v", err)
	}
	if len(warnings) != 2 || warnings[0] != core.WarnMissingSL || warnings[1] != core.WarnTPBelowEntry {
		t.Fatalf("warnings = %v, want [MISSING_SL TP_BELOW_ENTRY]", warnings)
	}
	assertDecPtrNil(t, "current_sl", updated.CurrentSL)

	// Clearing both current levels -> MISSING_SL, MISSING_TP.
	updated, warnings, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{TakeProfit: Some[*decimal.Decimal](nil)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry clear TP: %v", err)
	}
	if len(warnings) != 2 || warnings[0] != core.WarnMissingSL || warnings[1] != core.WarnMissingTP {
		t.Fatalf("warnings = %v, want [MISSING_SL MISSING_TP]", warnings)
	}
	assertDecPtrNil(t, "current_tp", updated.CurrentTP)

	// Initial-only correction that auto-moves an untouched current level is
	// reflected in warnings (current == new initial).
	e2 := h.createEntry(tr.ID, baseEntryInput(t, "MSFT", core.SideLong, "5", "100", "95", "110", tEntry))
	updated, warnings, err = h.svc.PatchEntry(h.ctx, e2.ID, EntryPatch{InitialSL: Some(mustDecPtr(t, "105"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry initial SL correction: %v", err)
	}
	assertDecPtrEqual(t, "initial_sl", updated.InitialSL, "105")
	assertDecPtrEqual(t, "current_sl auto-moved", updated.CurrentSL, "105")
	if len(warnings) != 1 || warnings[0] != core.WarnSLAboveEntry {
		t.Fatalf("warnings after initial correction = %v, want [SL_ABOVE_ENTRY]", warnings)
	}

	// Moving current SL back leaves initial_sl=105 at its bad orientation, but
	// warnings track current levels and are clean.
	updated, warnings, err = h.svc.PatchEntry(h.ctx, e2.ID, EntryPatch{StopLoss: Some(mustDecPtr(t, "95"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry current SL restore: %v", err)
	}
	assertDecPtrEqual(t, "initial_sl still", updated.InitialSL, "105")
	assertDecPtrEqual(t, "current_sl restored", updated.CurrentSL, "95")
	if len(warnings) != 0 {
		t.Fatalf("warnings after restoring current SL = %v, want none", warnings)
	}
}

func TestPatchEntryInitialCorrectionRules(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry))
	exits := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "5"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   e.ID,
	})
	if len(exits) != 1 || exits[0].Reason != core.ExitReasonTP || exits[0].ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("setup exit = %+v", exits)
	}
	assertDecEqual(t, "setup exit pnl", exits[0].RealizedPnL, "50")
	assertDecPtrEqual(t, "setup exit r", exits[0].RealizedR, "1")
	h.reset(tr.ID)

	// Case A: current SL was never moved (== old initial) -> moves with initial.
	updated, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{InitialSL: Some(mustDecPtr(t, "92"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry InitialSL: %v", err)
	}
	assertDecPtrEqual(t, "initial_sl", updated.InitialSL, "92")
	assertDecPtrEqual(t, "current_sl moved", updated.CurrentSL, "92")

	rows := h.store.HistoryRows(e.ID)
	if len(rows) != 2 {
		t.Fatalf("history rows = %d, want 2 (initial + current)", len(rows))
	}
	for i, row := range rows {
		if row.Field != core.SLTPFieldSL || row.Source != core.SLTPHistorySourceUser || !row.ChangedAt.Equal(h.now) {
			t.Fatalf("history[%d] = %+v", i, row)
		}
		assertDecPtrEqual(t, "history old", row.OldPrice, "90")
		assertDecPtrEqual(t, "history new", row.NewPrice, "92")
	}

	// R recalculated (not PnL); inferred reason is not rewritten.
	ex := h.store.ExitByID(exits[0].ID)
	assertDecEqual(t, "exit pnl unchanged", ex.RealizedPnL, "50")
	assertDecPtrEqual(t, "exit r recalculated", ex.RealizedR, "1.25")
	if ex.Reason != core.ExitReasonTP || ex.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("exit reason rewritten: %s/%s", ex.Reason, ex.ReasonSource)
	}
	entryAudits := h.audits(EntityEntry)
	if len(entryAudits) != 1 || entryAudits[0].Action != core.AuditActionUpdate {
		t.Fatalf("entry audits = %+v", entryAudits)
	}
	assertSnapshotNumber(t, entryAudits[0].Before, "initial_sl", "90")
	assertSnapshotNumber(t, entryAudits[0].Before, "current_sl", "90")
	assertSnapshotNumber(t, entryAudits[0].After, "initial_sl", "92")
	assertSnapshotNumber(t, entryAudits[0].After, "current_sl", "92")
	assertSnapshotNumber(t, entryAudits[0].Before, "planned_rr", "1")
	assertSnapshotNumber(t, entryAudits[0].After, "planned_rr", "1.25")
	exitAudits := h.audits(EntityExit)
	if len(exitAudits) != 1 || exitAudits[0].Action != core.AuditActionUpdate {
		t.Fatalf("exit audits = %+v", exitAudits)
	}
	assertSnapshotNumber(t, exitAudits[0].Before, "realized_r", "1")
	assertSnapshotNumber(t, exitAudits[0].After, "realized_r", "1.25")
	assertSnapshotNumber(t, exitAudits[0].After, "realized_pnl", "50")
	assertDirty(t, h, tr.ID, "2026-12-10")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// Case B: current SL moved first to 94, then initial corrected 92 -> 96.
	h.reset(tr.ID)
	if _, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{StopLoss: Some(mustDecPtr(t, "94"))}, core.ActorUI); err != nil {
		t.Fatalf("PatchEntry current SL: %v", err)
	}
	if h.store.HistoryCount(e.ID) != 3 {
		t.Fatalf("history count = %d, want 3", h.store.HistoryCount(e.ID))
	}
	h.reset(tr.ID)
	updated, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{InitialSL: Some(mustDecPtr(t, "96"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry InitialSL 2: %v", err)
	}
	assertDecPtrEqual(t, "initial_sl 2", updated.InitialSL, "96")
	assertDecPtrEqual(t, "current_sl left alone", updated.CurrentSL, "94")
	rows = h.store.HistoryRows(e.ID)
	if len(rows) != 4 {
		t.Fatalf("history rows = %d, want 4", len(rows))
	}
	last := rows[3]
	if last.Field != core.SLTPFieldSL || last.Source != core.SLTPHistorySourceUser {
		t.Fatalf("last history row = %+v", last)
	}
	assertDecPtrEqual(t, "last old", last.OldPrice, "92")
	assertDecPtrEqual(t, "last new", last.NewPrice, "96")

	ex = h.store.ExitByID(exits[0].ID)
	assertDecEqual(t, "exit pnl still 50", ex.RealizedPnL, "50")
	assertDecPtrEqual(t, "exit r with sl 96", ex.RealizedR, "2.5")
	if ex.Reason != core.ExitReasonTP || ex.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("exit reason rewritten: %s/%s", ex.Reason, ex.ReasonSource)
	}
	assertDirty(t, h, tr.ID, "2026-12-10")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	if got := countAuditsByAction(t, h.audits(EntityExit)); got[core.AuditActionUpdate] != 1 {
		t.Fatalf("exit update audits = %d, want 1", got[core.AuditActionUpdate])
	}

	// Idempotent initial retry: no history, no audit, no dirty, no recompute.
	h.reset(tr.ID)
	updated, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{InitialSL: Some(mustDecPtr(t, "96"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry InitialSL repeat: %v", err)
	}
	assertDecPtrEqual(t, "initial_sl repeat", updated.InitialSL, "96")
	if h.store.HistoryCount(e.ID) != 4 {
		t.Fatalf("history count after repeat = %d, want 4", h.store.HistoryCount(e.ID))
	}
	if len(h.audits(EntityEntry)) != 0 || len(h.audits(EntityExit)) != 0 {
		t.Fatal("idempotent initial retry wrote audit")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("idempotent initial retry triggered: %v", h.triggerCalls)
	}
}

func TestPatchEntryEconomicCorrectionsReallocateCommissionAndDirty(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, func() CreateEntryInput {
		in := baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry)
		in.Commission = mustDec(t, "2")
		return in
	}())
	exits := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "3"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   e.ID,
	})
	exits2 := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "3"), Price: mustDec(t, "105"), ExecutedAt: tExit2},
		EntryID:   e.ID,
	})
	if len(exits) != 1 || len(exits2) != 1 {
		t.Fatal("unexpected setup allocations")
	}
	assertDecEqual(t, "setup exit1 pnl", h.store.ExitByID(exits[0].ID).RealizedPnL, "29.4")
	assertDecEqual(t, "setup exit2 pnl", h.store.ExitByID(exits2[0].ID).RealizedPnL, "14.4")
	assertDecPtrEqual(t, "setup exit1 r", h.store.ExitByID(exits[0].ID).RealizedR, "0.98")
	assertDecPtrEqual(t, "setup exit2 r", h.store.ExitByID(exits2[0].ID).RealizedR, "0.48")
	h.reset(tr.ID)

	// Quantity correction 10 -> 8 reallocates entry commission across exits.
	updated, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{Quantity: Some(mustDec(t, "8"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry quantity: %v", err)
	}
	assertDecEqual(t, "quantity", updated.Quantity, "8")
	assertDecEqual(t, "remaining", updated.RemainingQuantity, "2")
	if updated.Status != core.EntryStatusPartiallyClosed {
		t.Fatalf("status = %s", updated.Status)
	}
	ex1 := h.store.ExitByID(exits[0].ID)
	ex2 := h.store.ExitByID(exits2[0].ID)
	assertDecEqual(t, "exit1 pnl", ex1.RealizedPnL, "29.25")
	assertDecPtrEqual(t, "exit1 r", ex1.RealizedR, "0.975")
	assertDecEqual(t, "exit2 pnl", ex2.RealizedPnL, "14.25")
	assertDecPtrEqual(t, "exit2 r", ex2.RealizedR, "0.475")
	if ex1.Reason != core.ExitReasonTP || ex1.ReasonSource != core.ReasonSourceInferred ||
		ex2.Reason != core.ExitReasonUnknown || ex2.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("inferred reasons changed: %s/%s %s/%s", ex1.Reason, ex1.ReasonSource, ex2.Reason, ex2.ReasonSource)
	}
	actions := countAuditsByAction(t, h.audits(EntityEntry))
	if actions[core.AuditActionUpdate] != 1 {
		t.Fatalf("entry update audits = %d", actions[core.AuditActionUpdate])
	}
	ea := h.audits(EntityEntry)[0]
	assertSnapshotNumber(t, ea.Before, "quantity", "10")
	assertSnapshotNumber(t, ea.Before, "remaining_quantity", "4")
	assertSnapshotNumber(t, ea.After, "quantity", "8")
	assertSnapshotNumber(t, ea.After, "remaining_quantity", "2")
	if got := countAuditsByAction(t, h.audits(EntityExit))[core.AuditActionUpdate]; got != 2 {
		t.Fatalf("exit update audits = %d, want 2", got)
	}
	assertDirty(t, h, tr.ID, "2026-12-10")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// executed_at correction moves dirty to min(old, new effective date).
	h.reset(tr.ID)
	earlier := time.Date(2026, 12, 5, 15, 30, 0, 0, time.UTC)
	updated, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{ExecutedAt: Some(earlier)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry executed_at: %v", err)
	}
	if !updated.EntryTime.Equal(earlier) {
		t.Fatalf("EntryTime = %s, want %s", updated.EntryTime, earlier)
	}
	assertDirty(t, h, tr.ID, "2026-12-05")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	// No exit PnL change for a time-only edit, so no exit updates are audited.
	if got := len(h.audits(EntityExit)); got != 0 {
		t.Fatalf("exit audits on time-only edit = %d, want 0", got)
	}
	if got := len(h.audits(EntityEntry)); got != 1 {
		t.Fatalf("entry audits on time-only edit = %d, want 1", got)
	}

	// Side correction flips PnL/R sign and does not rewrite inferred reasons.
	h.reset(tr.ID)
	updated, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{Side: Some(core.SideShort)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry side: %v", err)
	}
	if updated.Side != core.SideShort {
		t.Fatalf("side = %s", updated.Side)
	}
	ex1 = h.store.ExitByID(exits[0].ID)
	ex2 = h.store.ExitByID(exits2[0].ID)
	assertDecEqual(t, "short exit1 pnl", ex1.RealizedPnL, "-30.75")
	assertDecPtrEqual(t, "short exit1 r", ex1.RealizedR, "-1.025")
	assertDecEqual(t, "short exit2 pnl", ex2.RealizedPnL, "-15.75")
	assertDecPtrEqual(t, "short exit2 r", ex2.RealizedR, "-0.525")
	if ex1.Reason != core.ExitReasonTP || ex1.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("reason changed on side edit: %s/%s", ex1.Reason, ex1.ReasonSource)
	}
	assertDirty(t, h, tr.ID, "2026-12-05")
	if got := countAuditsByAction(t, h.audits(EntityExit))[core.AuditActionUpdate]; got != 2 {
		t.Fatalf("exit audit updates = %d, want 2", got)
	}

	// Quantity below closed quantity (6) -> 422 typed error, nothing persisted.
	h.reset(tr.ID)
	beforeEntry := h.store.EntryByID(e.ID)
	beforeExits := h.store.AllExits()
	_, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{Quantity: Some(mustDec(t, "5"))}, core.ActorUI)
	var qErr *EntryQuantityBelowExitsError
	if !errors.As(err, &qErr) {
		t.Fatalf("error = %v, want *EntryQuantityBelowExitsError", err)
	}
	assertDecEqual(t, "requested", qErr.Requested, "5")
	assertDecEqual(t, "closed", qErr.Closed, "6")
	if !h.store.EntryByID(e.ID).Quantity.Equal(beforeEntry.Quantity) {
		t.Fatal("entry quantity mutated on rejected patch")
	}
	if len(h.store.AllExits()) != len(beforeExits) {
		t.Fatal("exits mutated on rejected patch")
	}
	if len(h.audits(EntityEntry)) != 0 || len(h.audits(EntityExit)) != 0 {
		t.Fatal("rejected patch wrote audit")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("rejected patch triggered: %v", h.triggerCalls)
	}

	// Notes/tags-only patch: audited, no recompute, no dirty, no exit changes.
	h.reset(tr.ID)
	beforeEx1 := h.store.ExitByID(exits[0].ID)
	updated, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{
		Notes: Some(ptr("note")),
		Tags:  Some([]string{"tag-a"}),
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry notes/tags: %v", err)
	}
	if updated.Notes == nil || *updated.Notes != "note" || len(updated.Tags) != 1 || updated.Tags[0] != "tag-a" {
		t.Fatalf("notes/tags = %v/%v", updated.Notes, updated.Tags)
	}
	if got := len(h.audits(EntityEntry)); got != 1 {
		t.Fatalf("entry audits = %d, want 1", got)
	}
	if got := len(h.audits(EntityExit)); got != 0 {
		t.Fatalf("exit audits = %d, want 0", got)
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("notes-only patch triggered: %v", h.triggerCalls)
	}
	if !h.store.ExitByID(exits[0].ID).RealizedPnL.Equal(beforeEx1.RealizedPnL) {
		t.Fatal("notes-only patch changed exit PnL")
	}

	// Validation and not-found errors.
	_, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{Price: Some(mustDec(t, "0"))}, core.ActorUI)
	requireValidationError(t, err, "price")
	_, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{ExecutedAt: Some(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))}, core.ActorUI)
	requireValidationError(t, err, "executed_at")
	_, _, err = h.svc.PatchEntry(h.ctx, "missing", EntryPatch{Notes: Some(ptr("x"))}, core.ActorUI)
	requireErrIs(t, err, ErrNotFound)
}

func TestDeleteEntryBlockedWithExitsAllowedWithout(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	withExit := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry))
	h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "4"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   withExit.ID,
	})
	h.reset(tr.ID)

	err := h.svc.DeleteEntry(h.ctx, withExit.ID, core.ActorUI)
	var he *EntryHasExitsError
	if !errors.As(err, &he) {
		t.Fatalf("error = %v, want *EntryHasExitsError", err)
	}
	if he.EntryID != withExit.ID || he.ActiveExits != 1 {
		t.Fatalf("EntryHasExitsError = %+v", he)
	}
	if _, err := h.svc.GetEntry(h.ctx, withExit.ID); err != nil {
		t.Fatalf("entry should still exist: %v", err)
	}
	if len(h.audits(EntityEntry)) != 0 || len(h.audits(EntityExit)) != 0 {
		t.Fatal("blocked delete wrote audit")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("blocked delete triggered: %v", h.triggerCalls)
	}

	// Entry without exits, with SL/TP history, can be soft-deleted.
	withoutExit := h.createEntry(tr.ID, baseEntryInput(t, "MSFT", core.SideLong, "5", "50", "45", "60", tEntry2))
	if _, _, err := h.svc.PatchEntry(h.ctx, withoutExit.ID, EntryPatch{StopLoss: Some(mustDecPtr(t, "46"))}, core.ActorUI); err != nil {
		t.Fatalf("PatchEntry history setup: %v", err)
	}
	if h.store.HistoryCount(withoutExit.ID) != 1 {
		t.Fatal("setup history missing")
	}
	h.reset(tr.ID)
	if err := h.svc.DeleteEntry(h.ctx, withoutExit.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	if got := h.store.EntryByID(withoutExit.ID); got.DeletedAt == nil {
		t.Fatal("entry not soft-deleted")
	}
	if _, err := h.svc.GetEntry(h.ctx, withoutExit.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetEntry after delete = %v, want ErrNotFound", err)
	}
	audits := h.audits(EntityEntry)
	if len(audits) != 1 || audits[0].Action != core.AuditActionDelete || audits[0].Actor != core.ActorUI {
		t.Fatalf("delete audits = %+v", audits)
	}
	if audits[0].Before == nil || audits[0].After != nil {
		t.Fatalf("DELETE snapshots = before %s after %s", audits[0].Before, audits[0].After)
	}
	assertSnapshotString(t, audits[0].Before, "id", withoutExit.ID)
	assertDirty(t, h, tr.ID, "2026-12-11")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	if h.store.HistoryCount(withoutExit.ID) != 1 {
		t.Fatal("SL/TP history was not kept after delete")
	}
	if _, err := h.svc.GetEntry(h.ctx, withoutExit.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetEntry deleted = %v", err)
	}
	if err := h.svc.DeleteEntry(h.ctx, withoutExit.ID, core.ActorUI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteEntry twice = %v, want ErrNotFound", err)
	}
	if _, _, err := h.svc.PatchEntry(h.ctx, withoutExit.ID, EntryPatch{Notes: Some(ptr("x"))}, core.ActorUI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("PatchEntry deleted = %v, want ErrNotFound", err)
	}
}

// --- exit tests ---

func TestCreateExitFIFOSpanningLotsAllocationAuditDirty(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e1 := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "4", "100", "90", "105", tEntry))
	e2 := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "5", "105", "95", "115", tEntry2))
	h.reset(tr.ID)

	result, created, err := h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{
			Quantity:   mustDec(t, "6"),
			Price:      mustDec(t, "108"),
			ExecutedAt: tExit1,
			Commission: mustDec(t, "0.1"),
		},
		Symbol:     " aapl ",
		ExternalID: ptr("fill-1"),
		Source:     core.SourceLive,
		Notes:      ptr("partial fill"),
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("CreateExit: %v", err)
	}
	if !created {
		t.Fatal("created = false, want true")
	}
	if len(result) != 2 {
		t.Fatalf("allocations = %d, want 2", len(result))
	}
	a1, a2 := result[0], result[1]
	if a1.EntryID != e1.ID || a2.EntryID != e2.ID {
		t.Fatalf("allocation order = [%s, %s], want [%s, %s]", a1.EntryID, a2.EntryID, e1.ID, e2.ID)
	}
	assertDecEqual(t, "a1 qty", a1.Quantity, "4")
	assertDecEqual(t, "a2 qty", a2.Quantity, "2")
	assertDecEqual(t, "a1 commission", a1.Commission, "0.066667")
	assertDecEqual(t, "a2 commission", a2.Commission, "0.033333")
	assertDecEqual(t, "commission sum", a1.Commission.Add(a2.Commission), "0.1")
	if a1.Reason != core.ExitReasonTP || a1.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("a1 reason = %s/%s, want TP/INFERRED", a1.Reason, a1.ReasonSource)
	}
	if a2.Reason != core.ExitReasonUnknown || a2.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("a2 reason = %s/%s, want UNKNOWN/INFERRED", a2.Reason, a2.ReasonSource)
	}
	assertDecEqual(t, "a1 pnl", a1.RealizedPnL, "31.933333")
	assertDecPtrEqual(t, "a1 r", a1.RealizedR, "0.798333325")
	assertDecEqual(t, "a2 pnl", a2.RealizedPnL, "5.966667")
	assertDecPtrEqual(t, "a2 r", a2.RealizedR, "0.29833335")
	for _, a := range result {
		if a.ExternalID == nil || *a.ExternalID != "fill-1" || a.Source != core.SourceLive ||
			a.Notes == nil || *a.Notes != "partial fill" || a.TrackerID != tr.ID ||
			!a.ExitTime.Equal(tExit1) || len(a.ID) != 26 {
			t.Fatalf("allocation provenance = %+v", a)
		}
	}

	// Entry states updated.
	gotE1 := h.store.EntryByID(e1.ID)
	gotE2 := h.store.EntryByID(e2.ID)
	assertDecEqual(t, "e1 remaining", gotE1.RemainingQuantity, "0")
	if gotE1.Status != core.EntryStatusClosed {
		t.Fatalf("e1 status = %s, want CLOSED", gotE1.Status)
	}
	assertDecEqual(t, "e2 remaining", gotE2.RemainingQuantity, "3")
	if gotE2.Status != core.EntryStatusPartiallyClosed {
		t.Fatalf("e2 status = %s, want PARTIALLY_CLOSED", gotE2.Status)
	}

	// Audit: CREATE per allocation row + UPDATE per touched entry.
	exitAudits := h.audits(EntityExit)
	if len(exitAudits) != 2 {
		t.Fatalf("exit audits = %d, want 2", len(exitAudits))
	}
	seen := map[string]bool{}
	for _, a := range exitAudits {
		if a.Action != core.AuditActionCreate || a.Actor != core.ActorFramework || a.Before != nil {
			t.Fatalf("exit audit = %+v", a)
		}
		seen[a.EntityID] = true
		assertSnapshotString(t, a.After, "external_id", "fill-1")
		assertSnapshotString(t, a.After, "source", "live")
		assertSnapshotString(t, a.After, "reason_source", "INFERRED")
		assertSnapshotNumber(t, a.After, "price", "108")
		assertSnapshotString(t, a.After, "exit_time", rfc3339Time(tExit1))
	}
	if !seen[a1.ID] || !seen[a2.ID] {
		t.Fatalf("audit ids = %v, want both allocation ids", seen)
	}
	assertSnapshotNumber(t, exitAudits[0].After, "quantity", "4")
	assertSnapshotNumber(t, exitAudits[0].After, "commission", "0.066667")
	assertSnapshotString(t, exitAudits[0].After, "reason", "TP")
	assertSnapshotNumber(t, exitAudits[0].After, "realized_pnl", "31.933333")
	assertSnapshotNumber(t, exitAudits[0].After, "realized_r", "0.798333325")
	assertSnapshotNumber(t, exitAudits[1].After, "quantity", "2")
	assertSnapshotNumber(t, exitAudits[1].After, "commission", "0.033333")
	assertSnapshotString(t, exitAudits[1].After, "reason", "UNKNOWN")

	entryAudits := h.audits(EntityEntry)
	if len(entryAudits) != 2 {
		t.Fatalf("entry update audits = %d, want 2", len(entryAudits))
	}
	for _, a := range entryAudits {
		if a.Action != core.AuditActionUpdate || a.Before == nil || a.After == nil {
			t.Fatalf("entry update audit = %+v", a)
		}
	}
	// Locate e1's entry audit to check snapshot fields.
	var e1Audit *core.AuditLog
	for i := range entryAudits {
		if entryAudits[i].EntityID == e1.ID {
			e1Audit = &entryAudits[i]
		}
	}
	if e1Audit == nil {
		t.Fatal("missing entry audit for e1")
	}
	assertSnapshotNumber(t, e1Audit.Before, "remaining_quantity", "4")
	assertSnapshotString(t, e1Audit.Before, "status", "OPEN")
	assertSnapshotNumber(t, e1Audit.After, "remaining_quantity", "0")
	assertSnapshotString(t, e1Audit.After, "status", "CLOSED")

	assertDirty(t, h, tr.ID, "2026-12-15")
	if len(h.triggerCalls) != 1 || h.triggerCalls[0] != tr.ID {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// GetEntry reflects the allocation and totals.
	detail, err := h.svc.GetEntry(h.ctx, e1.ID)
	if err != nil {
		t.Fatalf("GetEntry: %v", err)
	}
	if len(detail.Exits) != 1 || detail.Exits[0].ID != a1.ID {
		t.Fatalf("detail exits = %+v", detail.Exits)
	}
	assertDecEqual(t, "detail pnl", detail.RealizedPnL, "31.933333")
	assertDecPtrEqual(t, "detail r", detail.RealizedR, "0.798333325")
}

func TestCreateExitMatchingPrecedence(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e1 := h.createEntry(tr.ID, func() CreateEntryInput {
		in := baseEntryInput(t, "AAPL", core.SideLong, "2", "100", "90", "110", tEntry)
		in.OrderRef = ptr("ref-1")
		return in
	}())
	e2 := h.createEntry(tr.ID, func() CreateEntryInput {
		in := baseEntryInput(t, "AAPL", core.SideLong, "2", "101", "90", "110", tEntry2)
		in.OrderRef = ptr("ref-1")
		return in
	}())
	e3 := h.createEntry(tr.ID, func() CreateEntryInput {
		in := baseEntryInput(t, "MSFT", core.SideLong, "5", "50", "45", "55", tEntry)
		in.OrderRef = ptr("ref-2")
		return in
	}())
	h.reset(tr.ID)

	// order_ref wins over symbol; FIFO across entries sharing the ref.
	res, _, err := h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "3"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		OrderRef:  "ref-1",
		Symbol:    "MSFT",
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("order_ref exit: %v", err)
	}
	if len(res) != 2 || res[0].EntryID != e1.ID || res[1].EntryID != e2.ID {
		t.Fatalf("order_ref allocations = %+v", res)
	}
	if !res[0].Quantity.Equal(mustDec(t, "2")) || !res[1].Quantity.Equal(mustDec(t, "1")) {
		t.Fatalf("order_ref quantities = %s, %s", res[0].Quantity, res[1].Quantity)
	}
	if res[0].Source != core.SourceManual {
		t.Fatalf("default exit source = %s, want manual", res[0].Source)
	}

	// entry_id wins over order_ref and symbol.
	res2, _, err := h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "55"), ExecutedAt: tExit2},
		EntryID:   e3.ID,
		OrderRef:  "ref-1",
		Symbol:    "AAPL",
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("entry_id exit: %v", err)
	}
	if len(res2) != 1 || res2[0].EntryID != e3.ID || res2[0].Reason != core.ExitReasonTP {
		t.Fatalf("entry_id allocations = %+v", res2)
	}

	// symbol FIFO remaining candidate is e2 (e1 is closed).
	res3, _, err := h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "105"), ExecutedAt: tExit3},
		Symbol:    "aapl",
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("symbol exit: %v", err)
	}
	if len(res3) != 1 || res3[0].EntryID != e2.ID {
		t.Fatalf("symbol allocations = %+v", res3)
	}
}

func TestCreateExitOverCloseRollsBackNothing(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "5", "100", "90", "110", tEntry))
	h.reset(tr.ID)

	_, _, err := h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "6"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		Symbol:    "AAPL",
	}, core.ActorUI)
	var oc *OverCloseError
	if !errors.As(err, &oc) {
		t.Fatalf("error = %v, want *OverCloseError", err)
	}
	assertDecEqual(t, "requested", oc.Requested, "6")
	assertDecEqual(t, "available", oc.Available, "5")
	if len(oc.Entries) != 1 || oc.Entries[0].ID != e.ID {
		t.Fatalf("over-close entries = %+v", oc.Entries)
	}
	if h.store.ActiveExitCount() != 0 {
		t.Fatalf("active exits after over-close = %d", h.store.ActiveExitCount())
	}
	got := h.store.EntryByID(e.ID)
	assertDecEqual(t, "remaining unchanged", got.RemainingQuantity, "5")
	if got.Status != core.EntryStatusOpen {
		t.Fatalf("status = %s", got.Status)
	}
	if len(h.audits("")) != 0 {
		t.Fatalf("over-close wrote audits: %d", len(h.audits("")))
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("over-close triggered: %v", h.triggerCalls)
	}

	// No matching entries -> available 0.
	_, _, err = h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "10"), ExecutedAt: tExit1},
		Symbol:    "TSLA",
	}, core.ActorUI)
	if !errors.As(err, &oc) {
		t.Fatalf("no-match error = %v, want *OverCloseError", err)
	}
	assertDecEqual(t, "available", oc.Available, "0")
	if len(oc.Entries) != 0 {
		t.Fatalf("no-match entries = %+v", oc.Entries)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("no-match over-close wrote audits")
	}
	assertDirty(t, h, tr.ID, "")
}

func TestCreateExitExternalIDReplayMismatchDeletedConflict(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry))
	h.reset(tr.ID)

	createIn := CreateExitInput{
		ExitInput:  core.ExitInput{Quantity: mustDec(t, "4"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:    e.ID,
		ExternalID: ptr("x1"),
		Source:     core.SourceLive,
	}
	first, created, err := h.svc.CreateExit(h.ctx, tr.ID, createIn, core.ActorFramework)
	if err != nil || !created || len(first) != 1 {
		t.Fatalf("CreateExit: %v created=%v len=%d", err, created, len(first))
	}
	h.reset(tr.ID)

	// Replay with different non-economic fields -> same allocation, no audit/dirty/trigger.
	replay := createIn
	replay.Notes = ptr("retry")
	replay.Source = core.SourceManual
	replay.EntryID = ""
	replay.Symbol = "AAPL"
	got, created, err := h.svc.CreateExit(h.ctx, tr.ID, replay, core.ActorFramework)
	if err != nil || created {
		t.Fatalf("replay: err=%v created=%v", err, created)
	}
	if len(got) != 1 || got[0].ID != first[0].ID {
		t.Fatalf("replay result = %+v", got)
	}
	if len(h.audits("")) != 0 {
		t.Fatalf("replay wrote audits: %d", len(h.audits("")))
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("replay triggered: %v", h.triggerCalls)
	}

	// Economic mismatch -> ErrFingerprintMismatch.
	mismatch := createIn
	mismatch.Price = mustDec(t, "111")
	_, _, err = h.svc.CreateExit(h.ctx, tr.ID, mismatch, core.ActorFramework)
	requireErrIs(t, err, ErrFingerprintMismatch)
	// Explicit reason on an inferred original also mismatches.
	mismatch = createIn
	mismatch.Reason = ptr(core.ExitReasonManual)
	_, _, err = h.svc.CreateExit(h.ctx, tr.ID, mismatch, core.ActorFramework)
	requireErrIs(t, err, ErrFingerprintMismatch)
	if len(h.audits("")) != 0 {
		t.Fatal("mismatch wrote audits")
	}

	// Explicit-reason replay matches.
	explicitIn := CreateExitInput{
		ExitInput: core.ExitInput{
			Quantity: mustDec(t, "2"), Price: mustDec(t, "105"), ExecutedAt: tExit2,
			Reason: ptr(core.ExitReasonManual),
		},
		EntryID:    e.ID,
		ExternalID: ptr("x2"),
	}
	exp1, created, err := h.svc.CreateExit(h.ctx, tr.ID, explicitIn, core.ActorUI)
	if err != nil || !created || len(exp1) != 1 {
		t.Fatalf("explicit create: %v created=%v", err, created)
	}
	if exp1[0].Reason != core.ExitReasonManual || exp1[0].ReasonSource != core.ReasonSourceExplicit {
		t.Fatalf("explicit reason/source = %s/%s", exp1[0].Reason, exp1[0].ReasonSource)
	}
	h.reset(tr.ID)
	expReplay, created, err := h.svc.CreateExit(h.ctx, tr.ID, explicitIn, core.ActorUI)
	if err != nil || created || len(expReplay) != 1 || expReplay[0].ID != exp1[0].ID {
		t.Fatalf("explicit replay: %v created=%v %+v", err, created, expReplay)
	}
	explicitMismatch := explicitIn
	explicitMismatch.Reason = ptr(core.ExitReasonTP)
	_, _, err = h.svc.CreateExit(h.ctx, tr.ID, explicitMismatch, core.ActorUI)
	requireErrIs(t, err, ErrFingerprintMismatch)

	// Delete x1 then retry its external_id -> deleted-record conflict.
	h.reset(tr.ID)
	if err := h.svc.DeleteExit(h.ctx, first[0].ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteExit x1: %v", err)
	}
	h.reset(tr.ID)
	_, _, err = h.svc.CreateExit(h.ctx, tr.ID, createIn, core.ActorFramework)
	var dre *DeletedRecordError
	if !errors.As(err, &dre) {
		t.Fatalf("deleted replay error = %v, want *DeletedRecordError", err)
	}
	if dre.ExternalID != "x1" || dre.Entity != EntityExit || dre.Error() != "external_id belongs to a deleted record" {
		t.Fatalf("DeletedRecordError = %+v", dre)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("deleted conflict wrote audits")
	}

	// Spanning fill: if one allocation row of the external_id group is
	// soft-deleted, replaying the group is a deleted-record conflict.
	eB := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "2", "100", "90", "110", tEntry2))
	h.reset(tr.ID)
	spanIn := CreateExitInput{
		ExitInput:  core.ExitInput{Quantity: mustDec(t, "9"), Price: mustDec(t, "108"), ExecutedAt: tExit3},
		Symbol:     "AAPL",
		ExternalID: ptr("x3"),
	}
	span, created, err := h.svc.CreateExit(h.ctx, tr.ID, spanIn, core.ActorUI)
	if err != nil || !created || len(span) != 2 {
		t.Fatalf("spanning create: %v created=%v len=%d", err, created, len(span))
	}
	if span[0].EntryID != e.ID {
		t.Fatalf("spanning expected original entry first: %+v", span)
	}
	if err := h.svc.DeleteExit(h.ctx, span[0].ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteExit span allocation: %v", err)
	}
	_, _, err = h.svc.CreateExit(h.ctx, tr.ID, spanIn, core.ActorUI)
	if !errors.As(err, &dre) {
		t.Fatalf("partial-deleted span replay error = %v, want *DeletedRecordError (eB=%s)", err, eB.ID)
	}
}

func TestCreateExitReallocatesExistingExitOnRoundingRemainder(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	in := baseEntryInput(t, "AAPL", core.SideLong, "3", "100", "90", "110", tEntry)
	in.Commission = mustDec(t, "1")
	e := h.createEntry(tr.ID, in)
	for _, at := range []time.Time{tExit1, tExit2} {
		h.createExit(tr.ID, CreateExitInput{
			ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "100"), ExecutedAt: at},
			EntryID:   e.ID,
		})
	}
	beforeExits := h.store.AllExits()
	if len(beforeExits) != 2 {
		t.Fatalf("setup exits = %d", len(beforeExits))
	}
	// After two exits: q1 share 0.333333, q2 share 0.333334.
	assertDecEqual(t, "q1 pnl", beforeExits[0].RealizedPnL, "-0.333333")
	assertDecEqual(t, "q2 pnl", beforeExits[1].RealizedPnL, "-0.333334")
	h.reset(tr.ID)

	third, _, err := h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "100"), ExecutedAt: tExit3},
		EntryID:   e.ID,
	}, core.ActorUI)
	if err != nil || len(third) != 1 {
		t.Fatalf("third exit: %v len=%d", err, len(third))
	}
	ex1 := h.store.ExitByID(beforeExits[0].ID)
	ex2 := h.store.ExitByID(beforeExits[1].ID)
	assertDecEqual(t, "q1 unchanged", ex1.RealizedPnL, "-0.333333")
	assertDecEqual(t, "q2 reallocated", ex2.RealizedPnL, "-0.333333")
	assertDecEqual(t, "third pnl", third[0].RealizedPnL, "-0.333334")

	if got := countAuditsByAction(t, h.audits(EntityExit))[core.AuditActionCreate]; got != 1 {
		t.Fatalf("exit CREATE audits = %d, want 1", got)
	}
	updates := h.audits(EntityExit)
	var updateAudit *core.AuditLog
	for i := range updates {
		if updates[i].Action == core.AuditActionUpdate {
			updateAudit = &updates[i]
		}
	}
	if updateAudit == nil {
		t.Fatal("missing exit UPDATE audit for reallocated existing exit")
	}
	if updateAudit.EntityID != beforeExits[1].ID {
		t.Fatalf("updated exit = %s, want %s", updateAudit.EntityID, beforeExits[1].ID)
	}
	assertSnapshotNumber(t, updateAudit.Before, "realized_pnl", "-0.333334")
	assertSnapshotNumber(t, updateAudit.After, "realized_pnl", "-0.333333")
	if got := countAuditsByAction(t, h.audits(EntityEntry))[core.AuditActionUpdate]; got != 1 {
		t.Fatalf("entry UPDATE audits = %d, want 1", got)
	}
	assertDirty(t, h, tr.ID, "2026-12-17")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
}

func TestPatchExitQuantityLimitReasonSourceReallocationAndDirty(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	in := baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry)
	in.Commission = mustDec(t, "1")
	e := h.createEntry(tr.ID, in)
	ex1 := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "4"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   e.ID,
	})[0]
	ex2 := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "3"), Price: mustDec(t, "105"), ExecutedAt: tExit2},
		EntryID:   e.ID,
	})[0]
	assertDecEqual(t, "setup ex1 pnl", ex1.RealizedPnL, "39.6")
	assertDecEqual(t, "setup ex2 pnl", ex2.RealizedPnL, "14.7")
	assertDecPtrEqual(t, "setup ex1 r", ex1.RealizedR, "0.99")
	assertDecPtrEqual(t, "setup ex2 r", ex2.RealizedR, "0.49")
	h.reset(tr.ID)

	// Quantity exceeding available (10 - other 3 = 7) -> 422 typed error, rollback.
	_, err := h.svc.PatchExit(h.ctx, ex1.ID, ExitPatch{Quantity: Some(mustDec(t, "8"))}, core.ActorUI)
	var qErr *ExitQuantityExceedsEntryError
	if !errors.As(err, &qErr) {
		t.Fatalf("error = %v, want *ExitQuantityExceedsEntryError", err)
	}
	assertDecEqual(t, "requested", qErr.Requested, "8")
	assertDecEqual(t, "available", qErr.Available, "7")
	if !h.store.ExitByID(ex1.ID).Quantity.Equal(mustDec(t, "4")) {
		t.Fatal("exit quantity mutated on rejected patch")
	}
	gotEntry := h.store.EntryByID(e.ID)
	assertDecEqual(t, "entry remaining unchanged", gotEntry.RemainingQuantity, "3")
	if gotEntry.Status != core.EntryStatusPartiallyClosed {
		t.Fatalf("entry status = %s", gotEntry.Status)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("rejected patch wrote audits")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("rejected patch triggered: %v", h.triggerCalls)
	}

	// Allowed quantity 7 closes the entry; entry commission reallocated; PnL/R recalculated.
	updated, err := h.svc.PatchExit(h.ctx, ex1.ID, ExitPatch{Quantity: Some(mustDec(t, "7"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchExit quantity: %v", err)
	}
	assertDecEqual(t, "ex1 qty", updated.Quantity, "7")
	assertDecEqual(t, "ex1 pnl", updated.RealizedPnL, "69.3")
	assertDecPtrEqual(t, "ex1 r", updated.RealizedR, "0.99")
	gotEntry = h.store.EntryByID(e.ID)
	assertDecEqual(t, "entry remaining", gotEntry.RemainingQuantity, "0")
	if gotEntry.Status != core.EntryStatusClosed {
		t.Fatalf("entry status = %s, want CLOSED", gotEntry.Status)
	}
	ex2After := h.store.ExitByID(ex2.ID)
	assertDecEqual(t, "ex2 pnl unchanged", ex2After.RealizedPnL, "14.7")
	if got := countAuditsByAction(t, h.audits(EntityExit))[core.AuditActionUpdate]; got != 1 {
		t.Fatalf("exit update audits = %d, want 1 (only target exit)", got)
	}
	if got := countAuditsByAction(t, h.audits(EntityEntry))[core.AuditActionUpdate]; got != 1 {
		t.Fatalf("entry update audits = %d, want 1", got)
	}
	entryAudit := h.audits(EntityEntry)[0]
	assertSnapshotString(t, entryAudit.Before, "status", "PARTIALLY_CLOSED")
	assertSnapshotNumber(t, entryAudit.Before, "remaining_quantity", "3")
	assertSnapshotString(t, entryAudit.After, "status", "CLOSED")
	assertSnapshotNumber(t, entryAudit.After, "remaining_quantity", "0")
	assertDirty(t, h, tr.ID, "2026-12-15")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// Reason supplied -> reason_source = MANUAL; audited; dirty min(old,new effective).
	h.reset(tr.ID)
	updated, err = h.svc.PatchExit(h.ctx, ex1.ID, ExitPatch{Reason: Some(core.ExitReasonManual)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchExit reason: %v", err)
	}
	if updated.Reason != core.ExitReasonManual || updated.ReasonSource != core.ReasonSourceManual {
		t.Fatalf("reason/source = %s/%s, want MANUAL/MANUAL", updated.Reason, updated.ReasonSource)
	}
	assertDecEqual(t, "pnl unchanged", updated.RealizedPnL, "69.3")
	ra := h.audits(EntityExit)
	if len(ra) != 1 || ra[0].Action != core.AuditActionUpdate {
		t.Fatalf("reason audits = %+v", ra)
	}
	assertSnapshotString(t, ra[0].Before, "reason", "TP")
	assertSnapshotString(t, ra[0].Before, "reason_source", "INFERRED")
	assertSnapshotString(t, ra[0].After, "reason", "MANUAL")
	assertSnapshotString(t, ra[0].After, "reason_source", "MANUAL")
	assertDirty(t, h, tr.ID, "2026-12-15")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// Price edit on inferred exit: PnL/R recalculated, stored reason NOT re-inferred.
	h.reset(tr.ID)
	updated, err = h.svc.PatchExit(h.ctx, ex2.ID, ExitPatch{Price: Some(mustDec(t, "115"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchExit price: %v", err)
	}
	assertDecEqual(t, "ex2 pnl", updated.RealizedPnL, "44.7")
	assertDecPtrEqual(t, "ex2 r", updated.RealizedR, "1.49")
	if updated.Reason != core.ExitReasonUnknown || updated.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("reason was re-inferred: %s/%s, want UNKNOWN/INFERRED", updated.Reason, updated.ReasonSource)
	}
	ea := h.audits(EntityExit)
	if len(ea) != 1 || ea[0].Action != core.AuditActionUpdate || ea[0].EntityID != ex2.ID {
		t.Fatalf("price edit audits = %+v", ea)
	}
	assertSnapshotNumber(t, ea[0].Before, "realized_pnl", "14.7")
	assertSnapshotNumber(t, ea[0].After, "realized_pnl", "44.7")
	assertSnapshotString(t, ea[0].After, "reason", "UNKNOWN")
	assertDirty(t, h, tr.ID, "2026-12-16")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// executed_at edit: dirty from min(old effective, new effective).
	h.reset(tr.ID)
	earlier := time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)
	updated, err = h.svc.PatchExit(h.ctx, ex2.ID, ExitPatch{ExecutedAt: Some(earlier)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchExit executed_at: %v", err)
	}
	if !updated.ExitTime.Equal(earlier) {
		t.Fatalf("ExitTime = %s, want %s", updated.ExitTime, earlier)
	}
	assertDirty(t, h, tr.ID, "2026-12-05")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// Notes-only edit: audited, dirty from exit effective date.
	h.reset(tr.ID)
	updated, err = h.svc.PatchExit(h.ctx, ex2.ID, ExitPatch{Notes: Some(ptr("corrected note"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchExit notes: %v", err)
	}
	if updated.Notes == nil || *updated.Notes != "corrected note" {
		t.Fatalf("notes = %v", updated.Notes)
	}
	if got := len(h.audits(EntityExit)); got != 1 {
		t.Fatalf("notes edit audits = %d, want 1", got)
	}
	assertDirty(t, h, tr.ID, "2026-12-05")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// No-op patch writes nothing.
	h.reset(tr.ID)
	if _, err := h.svc.PatchExit(h.ctx, ex2.ID, ExitPatch{Price: Some(mustDec(t, "115"))}, core.ActorUI); err != nil {
		t.Fatalf("no-op patch: %v", err)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("no-op patch wrote audit")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("no-op patch triggered: %v", h.triggerCalls)
	}

	// Validation errors and not-found after delete.
	_, err = h.svc.PatchExit(h.ctx, ex2.ID, ExitPatch{Quantity: Some(mustDec(t, "0"))}, core.ActorUI)
	requireValidationError(t, err, "quantity")
	_, err = h.svc.PatchExit(h.ctx, ex2.ID, ExitPatch{Reason: Some(core.ExitReason("NOPE"))}, core.ActorUI)
	requireValidationError(t, err, "reason")
	_, err = h.svc.PatchExit(h.ctx, "missing", ExitPatch{Price: Some(mustDec(t, "1"))}, core.ActorUI)
	requireErrIs(t, err, ErrNotFound)
	if err := h.svc.DeleteExit(h.ctx, ex2.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteExit: %v", err)
	}
	_, err = h.svc.PatchExit(h.ctx, ex2.ID, ExitPatch{Price: Some(mustDec(t, "1"))}, core.ActorUI)
	requireErrIs(t, err, ErrNotFound)
}

func TestDeleteExitRestoresRemainingStatusAndAudits(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	in := baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry)
	in.Commission = mustDec(t, "1")
	e := h.createEntry(tr.ID, in)
	ex1 := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "4"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   e.ID,
	})[0]
	ex2 := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "3"), Price: mustDec(t, "105"), ExecutedAt: tExit2},
		EntryID:   e.ID,
	})[0]
	h.reset(tr.ID)

	if err := h.svc.DeleteExit(h.ctx, ex2.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteExit: %v", err)
	}
	if h.store.ExitByID(ex2.ID).DeletedAt == nil {
		t.Fatal("exit not soft-deleted")
	}
	gotEntry := h.store.EntryByID(e.ID)
	assertDecEqual(t, "remaining restored", gotEntry.RemainingQuantity, "6")
	if gotEntry.Status != core.EntryStatusPartiallyClosed {
		t.Fatalf("status = %s, want PARTIALLY_CLOSED", gotEntry.Status)
	}
	if !h.store.ExitByID(ex1.ID).RealizedPnL.Equal(mustDec(t, "39.6")) {
		t.Fatal("remaining exit PnL changed unexpectedly")
	}
	exitAudits := h.audits(EntityExit)
	if len(exitAudits) != 1 || exitAudits[0].Action != core.AuditActionDelete || exitAudits[0].EntityID != ex2.ID {
		t.Fatalf("exit audits = %+v", exitAudits)
	}
	if exitAudits[0].Before == nil || exitAudits[0].After != nil {
		t.Fatal("DELETE exit snapshots wrong")
	}
	assertSnapshotNumber(t, exitAudits[0].Before, "quantity", "3")
	entryAudits := h.audits(EntityEntry)
	if len(entryAudits) != 1 || entryAudits[0].Action != core.AuditActionUpdate {
		t.Fatalf("entry audits = %+v", entryAudits)
	}
	assertSnapshotString(t, entryAudits[0].Before, "status", "PARTIALLY_CLOSED")
	assertSnapshotNumber(t, entryAudits[0].Before, "remaining_quantity", "3")
	assertSnapshotString(t, entryAudits[0].After, "status", "PARTIALLY_CLOSED")
	assertSnapshotNumber(t, entryAudits[0].After, "remaining_quantity", "6")
	assertDirty(t, h, tr.ID, "2026-12-16")
	if len(h.triggerCalls) != 1 || h.triggerCalls[0] != tr.ID {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	if _, err := h.svc.GetExit(h.ctx, ex2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetExit deleted = %v, want ErrNotFound", err)
	}
	if err := h.svc.DeleteExit(h.ctx, ex2.ID, core.ActorUI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteExit twice = %v, want ErrNotFound", err)
	}
	detail, err := h.svc.GetEntry(h.ctx, e.ID)
	if err != nil {
		t.Fatalf("GetEntry: %v", err)
	}
	if len(detail.Exits) != 1 || detail.Exits[0].ID != ex1.ID {
		t.Fatalf("active exits after delete = %+v", detail.Exits)
	}
}

func TestDeleteExitReallocatesOtherExitCommissionAndStatus(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	in := baseEntryInput(t, "AAPL", core.SideLong, "3", "100", "90", "110", tEntry)
	in.Commission = mustDec(t, "1")
	e := h.createEntry(tr.ID, in)
	var created []core.Exit
	for _, at := range []time.Time{tExit1, tExit2, tExit3} {
		created = append(created, h.createExit(tr.ID, CreateExitInput{
			ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "100"), ExecutedAt: at},
			EntryID:   e.ID,
		})[0])
	}
	// Setup: q1 share 0.333333, q2 share 0.333333, q3 share 0.333334.
	assertDecEqual(t, "q1 pnl", h.store.ExitByID(created[0].ID).RealizedPnL, "-0.333333")
	assertDecEqual(t, "q2 pnl", h.store.ExitByID(created[1].ID).RealizedPnL, "-0.333333")
	assertDecEqual(t, "q3 pnl", h.store.ExitByID(created[2].ID).RealizedPnL, "-0.333334")
	if got := h.store.EntryByID(e.ID); got.Status != core.EntryStatusClosed {
		t.Fatalf("setup entry status = %s", got.Status)
	}
	h.reset(tr.ID)

	if err := h.svc.DeleteExit(h.ctx, created[2].ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteExit last: %v", err)
	}
	gotEntry := h.store.EntryByID(e.ID)
	assertDecEqual(t, "remaining", gotEntry.RemainingQuantity, "1")
	if gotEntry.Status != core.EntryStatusPartiallyClosed {
		t.Fatalf("status = %s, want PARTIALLY_CLOSED", gotEntry.Status)
	}
	q1 := h.store.ExitByID(created[0].ID)
	q2 := h.store.ExitByID(created[1].ID)
	assertDecEqual(t, "q1 pnl unchanged", q1.RealizedPnL, "-0.333333")
	assertDecEqual(t, "q2 pnl reallocated", q2.RealizedPnL, "-0.333334")

	exitAudits := h.audits(EntityExit)
	var delAudit, updAudit *core.AuditLog
	for i := range exitAudits {
		switch exitAudits[i].Action {
		case core.AuditActionDelete:
			delAudit = &exitAudits[i]
		case core.AuditActionUpdate:
			updAudit = &exitAudits[i]
		}
	}
	if delAudit == nil || delAudit.EntityID != created[2].ID {
		t.Fatalf("delete audit = %+v", delAudit)
	}
	if updAudit == nil || updAudit.EntityID != created[1].ID {
		t.Fatalf("realloc update audit = %+v", updAudit)
	}
	assertSnapshotNumber(t, updAudit.Before, "realized_pnl", "-0.333333")
	assertSnapshotNumber(t, updAudit.After, "realized_pnl", "-0.333334")
	entryAudits := h.audits(EntityEntry)
	if len(entryAudits) != 1 {
		t.Fatalf("entry audits = %d", len(entryAudits))
	}
	assertSnapshotString(t, entryAudits[0].Before, "status", "CLOSED")
	assertSnapshotNumber(t, entryAudits[0].Before, "remaining_quantity", "0")
	assertSnapshotString(t, entryAudits[0].After, "status", "PARTIALLY_CLOSED")
	assertSnapshotNumber(t, entryAudits[0].After, "remaining_quantity", "1")
	assertDirty(t, h, tr.ID, "2026-12-17")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
}

// --- cash flow tests ---

func TestCreateCashFlowSignsReplayAuditDirty(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	t1 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)

	cf, created, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "100"), OccurredAt: t1},
		ExternalID:    ptr("cf-1"),
		Note:          ptr("seed"),
	}, core.ActorUI)
	if err != nil || !created {
		t.Fatalf("CreateCashFlow deposit: %v created=%v", err, created)
	}
	assertDecEqual(t, "deposit amount", cf.Amount, "100")
	if !cf.IsExternal() || cf.Type != core.CashFlowDeposit {
		t.Fatalf("deposit = %+v", cf)
	}
	if cf.Note == nil || *cf.Note != "seed" || cf.ExternalID == nil || *cf.ExternalID != "cf-1" {
		t.Fatalf("deposit metadata = %+v", cf)
	}
	audits := h.audits(EntityCashFlow)
	if len(audits) != 1 || audits[0].Action != core.AuditActionCreate || audits[0].Actor != core.ActorUI || audits[0].Before != nil {
		t.Fatalf("audit = %+v", audits)
	}
	assertSnapshotString(t, audits[0].After, "type", "DEPOSIT")
	assertSnapshotNumber(t, audits[0].After, "amount", "100")
	assertSnapshotString(t, audits[0].After, "occurred_at", rfc3339Time(t1))
	assertSnapshotString(t, audits[0].After, "external_id", "cf-1")
	if v, _ := snapshotField(t, audits[0].After, "external").(bool); !v {
		t.Fatal("deposit snapshot external = false, want true")
	}
	assertDirty(t, h, tr.ID, "2026-12-08")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// Sign validation matrix leaves nothing behind.
	badCases := []struct {
		name  string
		in    core.CashFlowInput
		field string
	}{
		{"negative deposit", core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "-5"), OccurredAt: t1}, "amount"},
		{"zero deposit", core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "0"), OccurredAt: t1}, "amount"},
		{"negative dividend", core.CashFlowInput{Type: core.CashFlowDividend, Amount: mustDec(t, "-5"), OccurredAt: t1}, "amount"},
		{"zero withdrawal", core.CashFlowInput{Type: core.CashFlowWithdrawal, Amount: mustDec(t, "0"), OccurredAt: t1}, "amount"},
		{"zero adjustment", core.CashFlowInput{Type: core.CashFlowAdjustment, Amount: mustDec(t, "0"), OccurredAt: t1}, "amount"},
		{"bad type", core.CashFlowInput{Type: core.CashFlowType("BOGUS"), Amount: mustDec(t, "5"), OccurredAt: t1}, "type"},
		{"future occurred_at", core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "5"), OccurredAt: h.now.Add(48 * time.Hour)}, "occurred_at"},
	}
	h.reset(tr.ID)
	for _, tc := range badCases {
		_, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{CashFlowInput: tc.in}, core.ActorUI)
		requireValidationError(t, err, tc.field)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("invalid cash flow wrote audit")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("invalid cash flow triggered: %v", h.triggerCalls)
	}

	// WITHDRAWAL accepts either sign and stores negative.
	wd, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowWithdrawal, Amount: mustDec(t, "50"), OccurredAt: t1},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("withdrawal: %v", err)
	}
	assertDecEqual(t, "withdrawal positive input", wd.Amount, "-50")
	if !wd.IsExternal() {
		t.Fatal("withdrawal should be external")
	}
	wdAudit := h.audits(EntityCashFlow)
	if len(wdAudit) != 1 || wdAudit[0].Action != core.AuditActionCreate {
		t.Fatalf("withdrawal audits = %+v", wdAudit)
	}
	assertSnapshotNumber(t, wdAudit[0].After, "amount", "-50")
	assertDirty(t, h, tr.ID, "2026-12-08")

	wd2, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowWithdrawal, Amount: mustDec(t, "-25"), OccurredAt: t1},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("negative withdrawal: %v", err)
	}
	assertDecEqual(t, "withdrawal negative input", wd2.Amount, "-25")

	// DIVIDEND positive-only, symbol normalized, not external; earlier date
	// moves dirty marker earlier (LEAST).
	div, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDividend, Amount: mustDec(t, "12.5"), OccurredAt: t2},
		Symbol:        ptr(" aapl "),
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("dividend: %v", err)
	}
	assertDecEqual(t, "dividend amount", div.Amount, "12.5")
	if div.IsExternal() {
		t.Fatal("dividend should not be external")
	}
	if div.Symbol == nil || *div.Symbol != "AAPL" {
		t.Fatalf("dividend symbol = %v", div.Symbol)
	}
	if got := h.audits(EntityCashFlow); len(got) != 3 {
		t.Fatalf("audits = %d, want 3", len(got))
	}
	divAudit := h.audits(EntityCashFlow)[2]
	assertSnapshotString(t, divAudit.After, "type", "DIVIDEND")
	assertSnapshotString(t, divAudit.After, "symbol", "AAPL")
	if v, _ := snapshotField(t, divAudit.After, "external").(bool); v {
		t.Fatal("dividend snapshot external = true, want false")
	}
	assertDirty(t, h, tr.ID, "2026-12-06")

	// Later event does not overwrite an earlier dirty marker.
	adj, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowAdjustment, Amount: mustDec(t, "-25"), OccurredAt: t3},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("adjustment: %v", err)
	}
	assertDecEqual(t, "adjustment", adj.Amount, "-25")
	assertDirty(t, h, tr.ID, "2026-12-06")

	// External replay: active existing -> created=false, fingerprint mismatch -> 409.
	replayIn := CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "100"), OccurredAt: t1},
		ExternalID:    ptr("cf-replay"),
		Note:          ptr("first"),
	}
	first, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, replayIn, core.ActorUI)
	if err != nil {
		t.Fatalf("create replay source: %v", err)
	}
	h.reset(tr.ID)
	replay := replayIn
	replay.Note = ptr("retry")
	got, created, err := h.svc.CreateCashFlow(h.ctx, tr.ID, replay, core.ActorFramework)
	if err != nil || created {
		t.Fatalf("replay: err=%v created=%v", err, created)
	}
	if got.ID != first.ID {
		t.Fatalf("replay id = %s, want %s", got.ID, first.ID)
	}
	if len(h.audits("")) != 0 {
		t.Fatalf("replay wrote audits: %d", len(h.audits("")))
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("replay triggered: %v", h.triggerCalls)
	}
	mismatch := replayIn
	mismatch.Amount = mustDec(t, "90")
	_, _, err = h.svc.CreateCashFlow(h.ctx, tr.ID, mismatch, core.ActorFramework)
	requireErrIs(t, err, ErrFingerprintMismatch)
	if len(h.audits("")) != 0 {
		t.Fatal("mismatch wrote audit")
	}

	// Dividend symbol participates in the fingerprint.
	divIn := CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDividend, Amount: mustDec(t, "5"), OccurredAt: t1},
		Symbol:        ptr("AAPL"),
		ExternalID:    ptr("cf-div"),
	}
	if _, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, divIn, core.ActorUI); err != nil {
		t.Fatalf("dividend create: %v", err)
	}
	divMismatch := divIn
	divMismatch.Symbol = ptr("MSFT")
	_, _, err = h.svc.CreateCashFlow(h.ctx, tr.ID, divMismatch, core.ActorUI)
	requireErrIs(t, err, ErrFingerprintMismatch)

	// Deleted external_id -> deleted-record conflict.
	h.reset(tr.ID)
	if err := h.svc.DeleteCashFlow(h.ctx, first.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteCashFlow: %v", err)
	}
	h.reset(tr.ID)
	_, _, err = h.svc.CreateCashFlow(h.ctx, tr.ID, replayIn, core.ActorFramework)
	var dre *DeletedRecordError
	if !errors.As(err, &dre) {
		t.Fatalf("deleted replay error = %v, want *DeletedRecordError", err)
	}
	if dre.ExternalID != "cf-replay" || dre.Entity != EntityCashFlow {
		t.Fatalf("DeletedRecordError = %+v", dre)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("deleted conflict wrote audit")
	}
}

func TestPatchCashFlowValidationDirtyMinAudit(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	t1 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	cf, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "100"), OccurredAt: t1},
		Note:          ptr("orig"),
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("setup cash flow: %v", err)
	}
	h.reset(tr.ID)

	// Changing type to WITHDRAWAL re-normalizes the stored positive amount to negative.
	updated, err := h.svc.PatchCashFlow(h.ctx, cf.ID, CashFlowPatch{Type: Some(core.CashFlowWithdrawal)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchCashFlow type: %v", err)
	}
	if updated.Type != core.CashFlowWithdrawal {
		t.Fatalf("type = %s", updated.Type)
	}
	assertDecEqual(t, "normalized amount", updated.Amount, "-100")
	audits := h.audits(EntityCashFlow)
	if len(audits) != 1 || audits[0].Action != core.AuditActionUpdate || audits[0].Actor != core.ActorUI {
		t.Fatalf("audits = %+v", audits)
	}
	assertSnapshotString(t, audits[0].Before, "type", "DEPOSIT")
	assertSnapshotNumber(t, audits[0].Before, "amount", "100")
	assertSnapshotString(t, audits[0].After, "type", "WITHDRAWAL")
	assertSnapshotNumber(t, audits[0].After, "amount", "-100")
	assertDirty(t, h, tr.ID, "2026-12-08")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}

	// Moving occurred_at earlier sets dirty to min(old, new).
	h.reset(tr.ID)
	updated, err = h.svc.PatchCashFlow(h.ctx, cf.ID, CashFlowPatch{OccurredAt: Some(t2)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchCashFlow occurred_at: %v", err)
	}
	if !updated.OccurredAt.Equal(t2) {
		t.Fatalf("OccurredAt = %s, want %s", updated.OccurredAt, t2)
	}
	assertDirty(t, h, tr.ID, "2026-12-05")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	if got := len(h.audits(EntityCashFlow)); got != 1 {
		t.Fatalf("audits = %d, want 1", got)
	}

	// Combined validation failure inside tx: DEPOSIT with negative amount.
	h.reset(tr.ID)
	_, err = h.svc.PatchCashFlow(h.ctx, cf.ID, CashFlowPatch{Type: Some(core.CashFlowDeposit)}, core.ActorUI)
	requireValidationError(t, err, "amount")
	after := h.store.CashFlowByID(cf.ID)
	if after.Type != core.CashFlowWithdrawal || !after.Amount.Equal(mustDec(t, "-100")) || !after.OccurredAt.Equal(t2) {
		t.Fatalf("cash flow mutated on validation failure: %+v", after)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("validation failure wrote audit")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("validation failure triggered: %v", h.triggerCalls)
	}

	// Fix amount and type together: valid deposit.
	updated, err = h.svc.PatchCashFlow(h.ctx, cf.ID, CashFlowPatch{
		Type:   Some(core.CashFlowDeposit),
		Amount: Some(mustDec(t, "50")),
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchCashFlow type+amount: %v", err)
	}
	if updated.Type != core.CashFlowDeposit {
		t.Fatalf("type = %s", updated.Type)
	}
	assertDecEqual(t, "amount", updated.Amount, "50")
	assertDirty(t, h, tr.ID, "2026-12-05")
	if len(h.audits(EntityCashFlow)) != 1 {
		t.Fatalf("audits = %d", len(h.audits(EntityCashFlow)))
	}

	// DIVIDEND symbol normalization and clearing via explicit nil.
	div, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDividend, Amount: mustDec(t, "3"), OccurredAt: t1},
		Symbol:        ptr("aapl"),
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("dividend create: %v", err)
	}
	if div.Symbol == nil || *div.Symbol != "AAPL" {
		t.Fatalf("dividend symbol = %v", div.Symbol)
	}
	h.reset(tr.ID)
	updated, err = h.svc.PatchCashFlow(h.ctx, div.ID, CashFlowPatch{Symbol: Some[*string](nil)}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchCashFlow clear symbol: %v", err)
	}
	if updated.Symbol != nil {
		t.Fatalf("symbol = %v, want nil", *updated.Symbol)
	}
	da := h.audits(EntityCashFlow)
	if len(da) != 1 {
		t.Fatalf("audits = %d", len(da))
	}
	assertSnapshotString(t, da[0].Before, "symbol", "AAPL")
	assertSnapshotNull(t, da[0].After, "symbol")
	assertDirty(t, h, tr.ID, "2026-12-08")

	// Note-only edit audited + dirty from effective occurred date.
	h.reset(tr.ID)
	updated, err = h.svc.PatchCashFlow(h.ctx, div.ID, CashFlowPatch{Note: Some(ptr("note"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchCashFlow note: %v", err)
	}
	if updated.Note == nil || *updated.Note != "note" {
		t.Fatalf("note = %v", updated.Note)
	}
	if len(h.audits(EntityCashFlow)) != 1 {
		t.Fatalf("note edit audits = %d", len(h.audits(EntityCashFlow)))
	}
	assertDirty(t, h, tr.ID, "2026-12-08")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("note edit trigger calls = %v", h.triggerCalls)
	}

	// No-op patch writes nothing.
	h.reset(tr.ID)
	if _, err := h.svc.PatchCashFlow(h.ctx, div.ID, CashFlowPatch{Note: Some(ptr("note"))}, core.ActorUI); err != nil {
		t.Fatalf("no-op patch: %v", err)
	}
	if len(h.audits("")) != 0 {
		t.Fatal("no-op patch wrote audit")
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("no-op patch triggered: %v", h.triggerCalls)
	}

	// Unknown / deleted -> ErrNotFound.
	_, err = h.svc.PatchCashFlow(h.ctx, "missing", CashFlowPatch{Note: Some(ptr("x"))}, core.ActorUI)
	requireErrIs(t, err, ErrNotFound)
	if err := h.svc.DeleteCashFlow(h.ctx, div.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteCashFlow: %v", err)
	}
	_, err = h.svc.PatchCashFlow(h.ctx, div.ID, CashFlowPatch{Note: Some(ptr("x"))}, core.ActorUI)
	requireErrIs(t, err, ErrNotFound)
}

func TestDeleteCashFlowSoftDeleteAuditDirtyNotFound(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	t1 := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	cf, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "75"), OccurredAt: t1},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("setup cash flow: %v", err)
	}
	h.reset(tr.ID)

	if err := h.svc.DeleteCashFlow(h.ctx, cf.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteCashFlow: %v", err)
	}
	if h.store.CashFlowByID(cf.ID).DeletedAt == nil {
		t.Fatal("cash flow not soft-deleted")
	}
	audits := h.audits(EntityCashFlow)
	if len(audits) != 1 || audits[0].Action != core.AuditActionDelete || audits[0].Actor != core.ActorUI {
		t.Fatalf("audits = %+v", audits)
	}
	if audits[0].Before == nil || audits[0].After != nil {
		t.Fatal("DELETE snapshots wrong")
	}
	assertSnapshotNumber(t, audits[0].Before, "amount", "75")
	assertDirty(t, h, tr.ID, "2026-12-07")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	if _, err := h.svc.GetCashFlow(h.ctx, cf.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetCashFlow deleted = %v, want ErrNotFound", err)
	}
	if err := h.svc.DeleteCashFlow(h.ctx, cf.ID, core.ActorUI); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteCashFlow twice = %v, want ErrNotFound", err)
	}
	flows, err := h.svc.ListCashFlows(h.ctx, tr.ID, nil, nil)
	if err != nil {
		t.Fatalf("ListCashFlows: %v", err)
	}
	if len(flows) != 0 {
		t.Fatalf("deleted cash flow listed: %+v", flows)
	}
	if _, err := h.svc.GetExit(h.ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetExit missing = %v, want ErrNotFound", err)
	}
	if _, err := h.svc.GetTracker(h.ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTracker missing = %v, want ErrNotFound", err)
	}
}

// --- list/read helper tests ---

func TestListEntriesTrackersCashFlowsFilters(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	eAAPL := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry))
	eMSFT := h.createEntry(tr.ID, baseEntryInput(t, "MSFT", core.SideLong, "5", "50", "45", "60", tEntry2))
	h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "4"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   eAAPL.ID,
	})
	h.reset(tr.ID)

	// Status filter.
	got, err := h.svc.ListEntries(h.ctx, tr.ID, EntryFilter{Statuses: []core.EntryStatus{core.EntryStatusPartiallyClosed}})
	if err != nil {
		t.Fatalf("ListEntries status: %v", err)
	}
	if len(got) != 1 || got[0].ID != eAAPL.ID {
		t.Fatalf("status filter = %+v", got)
	}
	got, err = h.svc.ListEntries(h.ctx, tr.ID, EntryFilter{Statuses: []core.EntryStatus{core.EntryStatusOpen}})
	if err != nil || len(got) != 1 || got[0].ID != eMSFT.ID {
		t.Fatalf("open filter = %+v err=%v", got, err)
	}
	// Symbol filter normalized by the store query.
	got, err = h.svc.ListEntries(h.ctx, tr.ID, EntryFilter{Symbol: " aapl "})
	if err != nil || len(got) != 1 || got[0].ID != eAAPL.ID {
		t.Fatalf("symbol filter = %+v err=%v", got, err)
	}
	// Time range filter inclusive.
	from := tEntry2
	to := tEntry2
	got, err = h.svc.ListEntries(h.ctx, tr.ID, EntryFilter{From: &from, To: &to})
	if err != nil || len(got) != 1 || got[0].ID != eMSFT.ID {
		t.Fatalf("time filter = %+v err=%v", got, err)
	}
	// ListEntries returns active only.
	if err := h.svc.DeleteEntry(h.ctx, eMSFT.ID, core.ActorUI); err != nil {
		t.Fatalf("DeleteEntry: %v", err)
	}
	got, err = h.svc.ListEntries(h.ctx, tr.ID, EntryFilter{})
	if err != nil || len(got) != 1 || got[0].ID != eAAPL.ID {
		t.Fatalf("active filter = %+v err=%v", got, err)
	}
	if _, err := h.svc.ListEntries(h.ctx, "missing", EntryFilter{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListEntries missing tracker = %v", err)
	}

	// Cash flows with range filters.
	tA := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	tB := time.Date(2026, 12, 10, 15, 0, 0, 0, time.UTC)
	cfA, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "10"), OccurredAt: tA},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("create cf A: %v", err)
	}
	cfB, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "20"), OccurredAt: tB},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("create cf B: %v", err)
	}
	flows, err := h.svc.ListCashFlows(h.ctx, tr.ID, nil, nil)
	if err != nil || len(flows) != 2 || flows[0].ID != cfA.ID || flows[1].ID != cfB.ID {
		t.Fatalf("ListCashFlows = %+v err=%v", flows, err)
	}
	fromCF := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	flows, err = h.svc.ListCashFlows(h.ctx, tr.ID, &fromCF, nil)
	if err != nil || len(flows) != 1 || flows[0].ID != cfB.ID {
		t.Fatalf("ListCashFlows from = %+v err=%v", flows, err)
	}
	toCF := time.Date(2026, 12, 8, 23, 0, 0, 0, time.UTC)
	flows, err = h.svc.ListCashFlows(h.ctx, tr.ID, nil, &toCF)
	if err != nil || len(flows) != 1 || flows[0].ID != cfA.ID {
		t.Fatalf("ListCashFlows to = %+v err=%v", flows, err)
	}
	if _, err := h.svc.ListCashFlows(h.ctx, "missing", nil, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ListCashFlows missing tracker = %v", err)
	}

	// ListTrackers filters and user-field patch no-op.
	all, err := h.svc.ListTrackers(h.ctx, TrackerFilter{})
	if err != nil || len(all) != 1 {
		t.Fatalf("ListTrackers = %+v err=%v", all, err)
	}
	live := core.ModeLive
	archived := true
	if _, err := h.svc.PatchTracker(h.ctx, tr.ID, TrackerPatch{Archived: Some(true)}, core.ActorUI); err != nil {
		t.Fatalf("archive: %v", err)
	}
	listed, err := h.svc.ListTrackers(h.ctx, TrackerFilter{Mode: &live, Archived: &archived})
	if err != nil || len(listed) != 1 || listed[0].ID != tr.ID {
		t.Fatalf("ListTrackers filter = %+v err=%v", listed, err)
	}
	bt := core.ModeBacktest
	listed, err = h.svc.ListTrackers(h.ctx, TrackerFilter{Mode: &bt})
	if err != nil || len(listed) != 0 {
		t.Fatalf("ListTrackers backtest = %+v err=%v", listed, err)
	}
	h.store.ResetSetup(true, tr.ID)
	beforeAudits := len(h.audits(EntityTracker))
	if _, err := h.svc.PatchTracker(h.ctx, tr.ID, TrackerPatch{Archived: Some(true)}, core.ActorUI); err != nil {
		t.Fatalf("no-op patch tracker: %v", err)
	}
	if len(h.audits(EntityTracker)) != beforeAudits {
		t.Fatal("no-op PatchTracker wrote audit")
	}
}

// --- atomicity, recompute hook, effective date seam ---

func TestTransactionRollbackMidTxLeavesNothing(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e1 := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "2", "100", "90", "110", tEntry))
	e2 := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "2", "101", "90", "110", tEntry2))
	h.reset(tr.ID)

	boom := errors.New("injected mid-tx failure")
	auditCount := 0
	h.store.AfterOp = func(op string) error {
		if op == "audit.insert" {
			auditCount++
			if auditCount == 2 {
				return boom
			}
		}
		return nil
	}
	_, _, err := h.svc.CreateExit(h.ctx, tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "3"), Price: mustDec(t, "108"), ExecutedAt: tExit1},
		Symbol:    "AAPL",
	}, core.ActorUI)
	h.store.AfterOp = nil
	if !errors.Is(err, boom) {
		t.Fatalf("CreateExit error = %v, want injected error", err)
	}
	// First exit insert + first audit happened before the failure; rollback
	// must remove both allocations, both audit rows, dirty marker and entry changes.
	if h.store.ActiveExitCount() != 0 {
		t.Fatalf("active exits after rollback = %d, want 0", h.store.ActiveExitCount())
	}
	for _, id := range []string{e1.ID, e2.ID} {
		got := h.store.EntryByID(id)
		assertDecEqual(t, "remaining unchanged", got.RemainingQuantity, "2")
		if got.Status != core.EntryStatusOpen {
			t.Fatalf("status = %s, want OPEN", got.Status)
		}
	}
	if len(h.audits("")) != 0 {
		t.Fatalf("audits after rollback = %d, want 0", len(h.audits("")))
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("trigger called after rollback: %v", h.triggerCalls)
	}

	// Failure after dirty marker was written also rolls the marker back.
	tCF := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	cf, _, err := h.svc.CreateCashFlow(h.ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "50"), OccurredAt: tCF},
	}, core.ActorUI)
	if err != nil {
		t.Fatalf("setup cash flow: %v", err)
	}
	h.reset(tr.ID)
	h.store.AfterOp = func(op string) error {
		if op == "tracker.set_dirty" {
			return boom
		}
		return nil
	}
	err = h.svc.DeleteCashFlow(h.ctx, cf.ID, core.ActorUI)
	h.store.AfterOp = nil
	if !errors.Is(err, boom) {
		t.Fatalf("DeleteCashFlow error = %v, want injected error", err)
	}
	if h.store.CashFlowByID(cf.ID).DeletedAt != nil {
		t.Fatal("soft delete survived rollback")
	}
	if len(h.audits("")) != 0 {
		t.Fatalf("audits after dirty rollback = %d, want 0", len(h.audits("")))
	}
	assertDirty(t, h, tr.ID, "")
	if len(h.triggerCalls) != 0 {
		t.Fatalf("trigger called after rollback: %v", h.triggerCalls)
	}
}

func TestRecomputeHookPostCommitAndFailureDoesNotFailWrite(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	var logBuf bytes.Buffer
	h.svc.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	boom := errors.New("market data unavailable")
	h.triggerErr = boom
	var hookedEntries int
	var hookedDirty *core.Date
	h.triggerHook = func(trackerID string) {
		// The transaction has committed and its lock is released: reads succeed
		// and see the mutation plus the dirty marker.
		entries, err := h.store.ListEntriesByTracker(h.ctx, trackerID, EntryFilter{})
		if err != nil {
			t.Errorf("hook read entries: %v", err)
			return
		}
		hookedEntries = len(entries)
		hookedDirty = h.store.DirtyFrom(trackerID)
	}

	entryIn := baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry)
	entryIn.ExternalID = ptr("e-replay")
	e, _, created, err := h.svc.CreateEntry(h.ctx, tr.ID, entryIn, core.ActorUI)
	if err != nil || !created {
		t.Fatalf("CreateEntry with failing trigger: err=%v created=%v", err, created)
	}
	if hookedEntries != 1 {
		t.Fatalf("hook saw %d entries, want 1 committed entry", hookedEntries)
	}
	if hookedDirty == nil || *hookedDirty != "2026-12-10" {
		t.Fatalf("hook saw dirty = %v, want 2026-12-10", hookedDirty)
	}
	if len(h.triggerCalls) != 1 || h.triggerCalls[0] != tr.ID {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
	// The committed write survives the recompute failure; dirty remains set.
	if _, err := h.svc.GetEntry(h.ctx, e.ID); err != nil {
		t.Fatalf("entry not persisted: %v", err)
	}
	if len(h.audits(EntityEntry)) != 1 {
		t.Fatalf("audits = %d, want 1", len(h.audits(EntityEntry)))
	}
	assertDirty(t, h, tr.ID, "2026-12-10")
	if !bytes.Contains(logBuf.Bytes(), []byte("recompute failed")) {
		t.Fatalf("expected failure log, got %q", logBuf.String())
	}

	// Replay and notes-only entry patch do not trigger recompute.
	h.triggerCalls = nil
	h.triggerHook = nil
	if _, _, _, err := h.svc.CreateEntry(h.ctx, tr.ID, entryIn, core.ActorUI); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(h.triggerCalls) != 0 {
		t.Fatalf("replay triggered: %v", h.triggerCalls)
	}
	h.store.ResetSetup(false, tr.ID)
	if _, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{Notes: Some(ptr("n"))}, core.ActorUI); err != nil {
		t.Fatalf("notes patch: %v", err)
	}
	if len(h.triggerCalls) != 0 {
		t.Fatalf("notes patch triggered: %v", h.triggerCalls)
	}
	assertDirty(t, h, tr.ID, "")
}

func TestEffectiveDateSeamDefaultAndInjected(t *testing.T) {
	winter := time.Date(2026, 12, 10, 3, 30, 0, 0, time.UTC)
	if got := DefaultEffectiveDate(winter); got != "2026-12-09" {
		t.Fatalf("winter effective date = %s, want 2026-12-09 (NY EST)", got)
	}
	summer := time.Date(2026, 7, 10, 3, 30, 0, 0, time.UTC)
	if got := DefaultEffectiveDate(summer); got != "2026-07-09" {
		t.Fatalf("summer effective date = %s, want 2026-07-09 (NY EDT)", got)
	}
	daytime := time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	if got := DefaultEffectiveDate(daytime); got != "2026-12-10" {
		t.Fatalf("daytime effective date = %s, want 2026-12-10", got)
	}

	// Injected EffectiveDate seam controls every dirty marker.
	f := memstore.New(func() time.Time { return tImmediate })
	svc := NewLedgerService(f, Config{
		Now:           func() time.Time { return tImmediate },
		EffectiveDate: func(time.Time) core.Date { return "2030-01-02" },
		Logger:        discardLogger(),
	})
	ctx := context.Background()
	tr, _, err := svc.UpsertTracker(ctx, "seam-key", TrackerInput{Mode: core.ModeLive, Name: "Seam", StartedAt: tStarted}, core.ActorAPI)
	if err != nil {
		t.Fatalf("upsert tracker: %v", err)
	}
	if tr.ValuationDirtyFrom == nil || *tr.ValuationDirtyFrom != "2030-01-02" {
		t.Fatalf("tracker dirty = %v, want 2030-01-02", tr.ValuationDirtyFrom)
	}
	f.ResetSetup(true, tr.ID)
	e, _, _, err := svc.CreateEntry(ctx, tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "1", "100", "90", "110", tEntry), core.ActorAPI)
	if err != nil {
		t.Fatalf("create entry: %v", err)
	}
	if d := f.DirtyFrom(tr.ID); d == nil || *d != "2030-01-02" {
		t.Fatalf("entry dirty = %v, want 2030-01-02", d)
	}
	f.ResetSetup(false, tr.ID)
	if _, _, err := svc.CreateCashFlow(ctx, tr.ID, CreateCashFlowInput{
		CashFlowInput: core.CashFlowInput{Type: core.CashFlowDeposit, Amount: mustDec(t, "10"), OccurredAt: tExit2},
	}, core.ActorAPI); err != nil {
		t.Fatalf("create cash flow: %v", err)
	}
	if d := f.DirtyFrom(tr.ID); d == nil || *d != "2030-01-02" {
		t.Fatalf("cash flow dirty = %v, want 2030-01-02", d)
	}
	_ = e
}

func TestGeneratedIDsAreUniqueMonotonicULIDs(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	var ids []string
	for i := 0; i < 5; i++ {
		e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "1", "100", "90", "110", tEntry))
		ids = append(ids, e.ID)
	}
	for i, id := range ids {
		if len(id) != 26 {
			t.Fatalf("id %d = %q, want 26 chars", i, id)
		}
		if _, err := ulid.ParseStrict(id); err != nil {
			t.Fatalf("id %d = %q: %v", i, id, err)
		}
		if i > 0 && id <= ids[i-1] {
			t.Fatalf("ids not strictly increasing: %s then %s", ids[i-1], id)
		}
	}
	// Audit ids are also ULIDs.
	for _, a := range h.audits(EntityEntry) {
		if _, err := ulid.ParseStrict(a.ID); err != nil {
			t.Fatalf("audit id %q: %v", a.ID, err)
		}
	}
}

func TestPatchExitCommissionRecalculatesPnLAndR(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	in := baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry)
	in.Commission = mustDec(t, "1")
	e := h.createEntry(tr.ID, in)
	ex := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "4"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   e.ID,
	})[0]
	assertDecEqual(t, "setup pnl", ex.RealizedPnL, "39.6")
	assertDecPtrEqual(t, "setup r", ex.RealizedR, "0.99")
	h.reset(tr.ID)

	updated, err := h.svc.PatchExit(h.ctx, ex.ID, ExitPatch{Commission: Some(mustDec(t, "1.5"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchExit commission: %v", err)
	}
	assertDecEqual(t, "exit commission", updated.Commission, "1.5")
	assertDecEqual(t, "pnl after commission", updated.RealizedPnL, "38.1")
	assertDecPtrEqual(t, "r after commission", updated.RealizedR, "0.9525")
	audits := h.audits(EntityExit)
	if len(audits) != 1 || audits[0].Action != core.AuditActionUpdate || audits[0].EntityID != ex.ID {
		t.Fatalf("audits = %+v", audits)
	}
	assertSnapshotNumber(t, audits[0].Before, "commission", "0")
	assertSnapshotNumber(t, audits[0].Before, "realized_pnl", "39.6")
	assertSnapshotNumber(t, audits[0].After, "commission", "1.5")
	assertSnapshotNumber(t, audits[0].After, "realized_pnl", "38.1")
	if got := len(h.audits(EntityEntry)); got != 0 {
		t.Fatalf("entry audits = %d, want 0 (quantity unchanged)", got)
	}
	assertDirty(t, h, tr.ID, "2026-12-15")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("trigger calls = %v", h.triggerCalls)
	}
}

func TestPatchEntryPriceAndSymbolRecalculations(t *testing.T) {
	h := newTestHarness(t)
	tr := h.seedTracker()
	e := h.createEntry(tr.ID, baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry))
	ex := h.createExit(tr.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "3"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   e.ID,
	})[0]
	assertDecEqual(t, "setup pnl", ex.RealizedPnL, "30")
	assertDecPtrEqual(t, "setup r", ex.RealizedR, "1")
	h.reset(tr.ID)

	// Symbol correction is economic (audited + dirty) but does not change PnL/R.
	updated, _, err := h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{Symbol: Some(" msft ")}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry symbol: %v", err)
	}
	if updated.Symbol != "MSFT" {
		t.Fatalf("symbol = %q, want MSFT", updated.Symbol)
	}
	if !h.store.ExitByID(ex.ID).RealizedPnL.Equal(mustDec(t, "30")) {
		t.Fatal("symbol edit changed exit PnL")
	}
	if len(h.audits(EntityEntry)) != 1 || len(h.audits(EntityExit)) != 0 {
		t.Fatalf("symbol edit audits entry=%d exit=%d", len(h.audits(EntityEntry)), len(h.audits(EntityExit)))
	}
	assertDirty(t, h, tr.ID, "2026-12-10")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("symbol edit trigger calls = %v", h.triggerCalls)
	}

	// Price correction recalculates exit PnL/R without re-inferring the reason.
	h.reset(tr.ID)
	updated, _, err = h.svc.PatchEntry(h.ctx, e.ID, EntryPatch{Price: Some(mustDec(t, "105"))}, core.ActorUI)
	if err != nil {
		t.Fatalf("PatchEntry price: %v", err)
	}
	assertDecEqual(t, "entry price", updated.EntryPrice, "105")
	changedEx := h.store.ExitByID(ex.ID)
	assertDecEqual(t, "exit pnl", changedEx.RealizedPnL, "15")
	assertDecPtrEqual(t, "exit r", changedEx.RealizedR, "0.333333333333")
	if changedEx.Reason != core.ExitReasonTP || changedEx.ReasonSource != core.ReasonSourceInferred {
		t.Fatalf("price edit re-inferred reason: %s/%s", changedEx.Reason, changedEx.ReasonSource)
	}
	ea := h.audits(EntityExit)
	if len(ea) != 1 || ea[0].Action != core.AuditActionUpdate {
		t.Fatalf("exit audits = %+v", ea)
	}
	assertSnapshotNumber(t, ea[0].Before, "realized_pnl", "30")
	assertSnapshotNumber(t, ea[0].After, "realized_pnl", "15")
	assertDirty(t, h, tr.ID, "2026-12-10")
	if len(h.triggerCalls) != 1 {
		t.Fatalf("price edit trigger calls = %v", h.triggerCalls)
	}
}

func TestCreateSourceDefaultsByActorAndTrackerMode(t *testing.T) {
	h := newTestHarness(t)
	live := h.seedTracker() // mode live

	createEntry := func(trackerID string, actor core.Actor, source core.Source) *core.Entry {
		t.Helper()
		in := baseEntryInput(t, "AAPL", core.SideLong, "10", "100", "90", "110", tEntry)
		in.Source = source
		e, _, created, err := h.svc.CreateEntry(h.ctx, trackerID, in, actor)
		if err != nil {
			t.Fatalf("CreateEntry(%s, source=%q): %v", actor, source, err)
		}
		if !created {
			t.Fatalf("CreateEntry(%s, source=%q): created=false", actor, source)
		}
		return e
	}
	createExit := func(trackerID, entryID string, actor core.Actor, source core.Source) core.Exit {
		t.Helper()
		exits, created, err := h.svc.CreateExit(h.ctx, trackerID, CreateExitInput{
			ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
			EntryID:   entryID,
			Source:    source,
		}, actor)
		if err != nil {
			t.Fatalf("CreateExit(%s, source=%q): %v", actor, source, err)
		}
		if !created || len(exits) != 1 {
			t.Fatalf("CreateExit(%s, source=%q): created=%v len=%d", actor, source, created, len(exits))
		}
		return exits[0]
	}

	// Live tracker entries.
	eFW := createEntry(live.ID, core.ActorFramework, "")
	if eFW.Source != core.SourceLive {
		t.Fatalf("framework entry source on live tracker = %q, want live", eFW.Source)
	}
	eUI := createEntry(live.ID, core.ActorUI, "")
	if eUI.Source != core.SourceManual {
		t.Fatalf("ui entry source = %q, want manual", eUI.Source)
	}
	eAPI := createEntry(live.ID, core.ActorAPI, "")
	if eAPI.Source != core.SourceManual {
		t.Fatalf("api entry source = %q, want manual", eAPI.Source)
	}
	eFWManual := createEntry(live.ID, core.ActorFramework, core.SourceManual)
	if eFWManual.Source != core.SourceManual {
		t.Fatalf("framework explicit manual entry source = %q, want manual", eFWManual.Source)
	}
	eUILive := createEntry(live.ID, core.ActorUI, core.SourceLive)
	if eUILive.Source != core.SourceLive {
		t.Fatalf("ui explicit live entry source = %q, want live", eUILive.Source)
	}
	// Invalid explicit source is rejected for any actor.
	invalidIn := baseEntryInput(t, "AAPL", core.SideLong, "1", "100", "90", "110", tEntry)
	invalidIn.Source = core.Source("broker")
	_, _, _, err := h.svc.CreateEntry(h.ctx, live.ID, invalidIn, core.ActorFramework)
	requireValidationError(t, err, "source")

	// Live tracker exits.
	if got := createExit(live.ID, eFW.ID, core.ActorFramework, ""); got.Source != core.SourceLive {
		t.Fatalf("framework exit source on live tracker = %q, want live", got.Source)
	}
	if got := createExit(live.ID, eUI.ID, core.ActorUI, ""); got.Source != core.SourceManual {
		t.Fatalf("ui exit source = %q, want manual", got.Source)
	}
	if got := createExit(live.ID, eAPI.ID, core.ActorAPI, ""); got.Source != core.SourceManual {
		t.Fatalf("api exit source = %q, want manual", got.Source)
	}
	if got := createExit(live.ID, eFWManual.ID, core.ActorFramework, core.SourceManual); got.Source != core.SourceManual {
		t.Fatalf("framework explicit manual exit source = %q, want manual", got.Source)
	}
	if got := createExit(live.ID, eUILive.ID, core.ActorUI, core.SourceLive); got.Source != core.SourceLive {
		t.Fatalf("ui explicit live exit source = %q, want live", got.Source)
	}
	_, _, err = h.svc.CreateExit(h.ctx, live.ID, CreateExitInput{
		ExitInput: core.ExitInput{Quantity: mustDec(t, "1"), Price: mustDec(t, "110"), ExecutedAt: tExit1},
		EntryID:   eFW.ID,
		Source:    core.Source("broker"),
	}, core.ActorFramework)
	requireValidationError(t, err, "source")

	// Backtest tracker: framework inherits backtest; others default manual;
	// explicit source is preserved.
	bt, _, err := h.svc.UpsertTracker(h.ctx, "bt-key", TrackerInput{
		Mode: core.ModeBacktest, Name: "Backtest", StartedAt: tStarted,
	}, core.ActorFramework)
	if err != nil {
		t.Fatalf("create backtest tracker: %v", err)
	}
	btFWEntry := createEntry(bt.ID, core.ActorFramework, "")
	if btFWEntry.Source != core.SourceBacktest {
		t.Fatalf("framework entry source on backtest tracker = %q, want backtest", btFWEntry.Source)
	}
	btUIEntry := createEntry(bt.ID, core.ActorUI, "")
	if btUIEntry.Source != core.SourceManual {
		t.Fatalf("ui entry source on backtest tracker = %q, want manual", btUIEntry.Source)
	}
	if got := createExit(bt.ID, btFWEntry.ID, core.ActorFramework, ""); got.Source != core.SourceBacktest {
		t.Fatalf("framework exit source on backtest tracker = %q, want backtest", got.Source)
	}
	if got := createExit(bt.ID, btUIEntry.ID, core.ActorUI, ""); got.Source != core.SourceManual {
		t.Fatalf("ui exit source on backtest tracker = %q, want manual", got.Source)
	}
	if got := createExit(bt.ID, btFWEntry.ID, core.ActorFramework, core.SourceLive); got.Source != core.SourceLive {
		t.Fatalf("framework explicit live exit on backtest tracker = %q, want live", got.Source)
	}
}
