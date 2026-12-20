package services

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
)

// fakeStore is an in-memory Store with transaction semantics: a global mutex
// serializes transactions and reads, mutations run against the live maps, and
// a deep snapshot is restored on any error or panic (rollback). A test hook
// (afterOp) can inject failures after a named operation inside a transaction.
type fakeStore struct {
	mu        sync.Mutex
	now       func() time.Time
	trackers  map[string]core.Tracker
	entries   map[string]core.Entry
	histories map[string][]core.EntrySLTPHistory
	exits     map[string]core.Exit
	cashFlows map[string]core.CashFlow
	audits    []core.AuditLog

	afterOp func(op string) error
}

func newFakeStore(now func() time.Time) *fakeStore {
	if now == nil {
		now = time.Now
	}
	return &fakeStore{
		now:       now,
		trackers:  make(map[string]core.Tracker),
		entries:   make(map[string]core.Entry),
		histories: make(map[string][]core.EntrySLTPHistory),
		exits:     make(map[string]core.Exit),
		cashFlows: make(map[string]core.CashFlow),
	}
}

type fakeState struct {
	trackers  map[string]core.Tracker
	entries   map[string]core.Entry
	histories map[string][]core.EntrySLTPHistory
	exits     map[string]core.Exit
	cashFlows map[string]core.CashFlow
	audits    []core.AuditLog
}

func cloneAudit(a core.AuditLog) core.AuditLog {
	if a.Before != nil {
		a.Before = append(json.RawMessage(nil), a.Before...)
	}
	if a.After != nil {
		a.After = append(json.RawMessage(nil), a.After...)
	}
	return a
}

func (f *fakeStore) snapshot() fakeState {
	s := fakeState{
		trackers:  make(map[string]core.Tracker, len(f.trackers)),
		entries:   make(map[string]core.Entry, len(f.entries)),
		histories: make(map[string][]core.EntrySLTPHistory, len(f.histories)),
		exits:     make(map[string]core.Exit, len(f.exits)),
		cashFlows: make(map[string]core.CashFlow, len(f.cashFlows)),
		audits:    make([]core.AuditLog, len(f.audits)),
	}
	for k, v := range f.trackers {
		s.trackers[k] = cloneTracker(v)
	}
	for k, v := range f.entries {
		s.entries[k] = cloneEntry(v)
	}
	for k, v := range f.histories {
		rows := make([]core.EntrySLTPHistory, len(v))
		for i := range v {
			rows[i] = cloneHistory(v[i])
		}
		s.histories[k] = rows
	}
	for k, v := range f.exits {
		s.exits[k] = cloneExit(v)
	}
	for k, v := range f.cashFlows {
		s.cashFlows[k] = cloneCashFlow(v)
	}
	for i := range f.audits {
		s.audits[i] = cloneAudit(f.audits[i])
	}
	return s
}

func (f *fakeStore) restore(s fakeState) {
	f.trackers = s.trackers
	f.entries = s.entries
	f.histories = s.histories
	f.exits = s.exits
	f.cashFlows = s.cashFlows
	f.audits = s.audits
}

func (f *fakeStore) runHook(op string) error {
	if f.afterOp == nil {
		return nil
	}
	return f.afterOp(op)
}

func (f *fakeStore) WithTx(ctx context.Context, fn func(tx Tx) error) (err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	snap := f.snapshot()
	defer func() {
		if p := recover(); p != nil {
			f.restore(snap)
			panic(p)
		}
		if err != nil {
			f.restore(snap)
		}
	}()
	return fn(&fakeTx{f: f})
}

func (f *fakeStore) WithTrackerTx(ctx context.Context, trackerID string, fn func(tx Tx, tracker *core.Tracker) error) (err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tr, ok := f.trackers[trackerID]
	if !ok {
		return ErrNotFound
	}
	snap := f.snapshot()
	defer func() {
		if p := recover(); p != nil {
			f.restore(snap)
			panic(p)
		}
		if err != nil {
			f.restore(snap)
		}
	}()
	cp := cloneTracker(tr)
	return fn(&fakeTx{f: f}, &cp)
}

// --- read methods (lock the store and return clones) ---

func (f *fakeStore) GetTrackerByID(ctx context.Context, id string) (*core.Tracker, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tr, ok := f.trackers[id]
	if !ok {
		return nil, ErrNotFound
	}
	cp := cloneTracker(tr)
	return &cp, nil
}

func (f *fakeStore) GetTrackerByKey(ctx context.Context, key string) (*core.Tracker, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, tr := range f.trackers {
		if tr.Key == key {
			cp := cloneTracker(tr)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (f *fakeStore) ListTrackers(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.Tracker, 0)
	for _, tr := range f.trackers {
		if filter.Mode != nil && tr.Mode != *filter.Mode {
			continue
		}
		if filter.Archived != nil && tr.Archived != *filter.Archived {
			continue
		}
		out = append(out, cloneTracker(tr))
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (f *fakeStore) GetEntryActiveByID(ctx context.Context, id string) (*core.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.entries[id]
	if !ok || e.DeletedAt != nil {
		return nil, ErrNotFound
	}
	cp := cloneEntry(e)
	return &cp, nil
}

func (f *fakeStore) ListEntriesByTracker(ctx context.Context, trackerID string, filter EntryFilter) ([]core.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return filterEntries(f.entries, trackerID, filter), nil
}

func filterEntries(entries map[string]core.Entry, trackerID string, filter EntryFilter) []core.Entry {
	out := make([]core.Entry, 0)
	symbol := strings.ToUpper(strings.TrimSpace(filter.Symbol))
	for _, e := range entries {
		if e.TrackerID != trackerID || e.DeletedAt != nil {
			continue
		}
		if len(filter.Statuses) > 0 {
			match := false
			for _, st := range filter.Statuses {
				if e.Status == st {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		if symbol != "" && e.Symbol != symbol {
			continue
		}
		if filter.From != nil && e.EntryTime.Before(*filter.From) {
			continue
		}
		if filter.To != nil && e.EntryTime.After(*filter.To) {
			continue
		}
		out = append(out, cloneEntry(e))
	}
	sortEntriesFIFO(out)
	return out
}

func sortEntriesFIFO(entries []core.Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if !a.EntryTime.Equal(b.EntryTime) {
			return a.EntryTime.Before(b.EntryTime)
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
}

func (f *fakeStore) ListHistoryByEntry(ctx context.Context, entryID string) ([]core.EntrySLTPHistory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneHistories(f.histories[entryID]), nil
}

func cloneHistories(rows []core.EntrySLTPHistory) []core.EntrySLTPHistory {
	out := make([]core.EntrySLTPHistory, len(rows))
	for i := range rows {
		out[i] = cloneHistory(rows[i])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].ChangedAt.Equal(out[j].ChangedAt) {
			return out[i].ChangedAt.Before(out[j].ChangedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (f *fakeStore) ListActiveExitsByEntry(ctx context.Context, entryID string) ([]core.Exit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return listExitsFor(f.exits, entryID, false), nil
}

func listExitsFor(exits map[string]core.Exit, entryID string, includeDeleted bool) []core.Exit {
	out := make([]core.Exit, 0)
	for _, ex := range exits {
		if ex.EntryID != entryID {
			continue
		}
		if !includeDeleted && ex.DeletedAt != nil {
			continue
		}
		out = append(out, cloneExit(ex))
	}
	sortExitsCanonical(out)
	return out
}

func sortExitsCanonical(exits []core.Exit) {
	sort.SliceStable(exits, func(i, j int) bool {
		a, b := exits[i], exits[j]
		if !a.ExitTime.Equal(b.ExitTime) {
			return a.ExitTime.Before(b.ExitTime)
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
}

func (f *fakeStore) GetExitActiveByID(ctx context.Context, id string) (*core.Exit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ex, ok := f.exits[id]
	if !ok || ex.DeletedAt != nil {
		return nil, ErrNotFound
	}
	cp := cloneExit(ex)
	return &cp, nil
}

func (f *fakeStore) GetCashFlowActiveByID(ctx context.Context, id string) (*core.CashFlow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cf, ok := f.cashFlows[id]
	if !ok || cf.DeletedAt != nil {
		return nil, ErrNotFound
	}
	cp := cloneCashFlow(cf)
	return &cp, nil
}

func (f *fakeStore) ListCashFlowsByTracker(ctx context.Context, trackerID string, from, to *time.Time) ([]core.CashFlow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.CashFlow, 0)
	for _, cf := range f.cashFlows {
		if cf.TrackerID != trackerID || cf.DeletedAt != nil {
			continue
		}
		if from != nil && cf.OccurredAt.Before(*from) {
			continue
		}
		if to != nil && cf.OccurredAt.After(*to) {
			continue
		}
		out = append(out, cloneCashFlow(cf))
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.OccurredAt.Equal(b.OccurredAt) {
			return a.OccurredAt.Before(b.OccurredAt)
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
	return out, nil
}

func (f *fakeStore) ListAudit(ctx context.Context, filter AuditFilter) ([]core.AuditLog, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.AuditLog, 0)
	for _, a := range f.audits {
		if filter.TrackerID != "" && a.TrackerID != filter.TrackerID {
			continue
		}
		if filter.EntityType != "" && a.EntityType != filter.EntityType {
			continue
		}
		if filter.EntityID != "" && a.EntityID != filter.EntityID {
			continue
		}
		out = append(out, cloneAudit(a))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// --- test helpers to inspect/reset fake state ---

func (f *fakeStore) countAudits(entityType string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, a := range f.audits {
		if entityType == "" || a.EntityType == entityType {
			n++
		}
	}
	return n
}

func (f *fakeStore) allAudits() []core.AuditLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.AuditLog, len(f.audits))
	for i := range f.audits {
		out[i] = cloneAudit(f.audits[i])
	}
	return out
}

func (f *fakeStore) resetSetup(audits bool, trackerIDs ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if audits {
		f.audits = nil
	}
	for _, id := range trackerIDs {
		if tr, ok := f.trackers[id]; ok {
			tr.ValuationDirtyFrom = nil
			f.trackers[id] = tr
		}
	}
}

func (f *fakeStore) dirtyFrom(trackerID string) *core.Date {
	f.mu.Lock()
	defer f.mu.Unlock()
	tr, ok := f.trackers[trackerID]
	if !ok || tr.ValuationDirtyFrom == nil {
		return nil
	}
	d := *tr.ValuationDirtyFrom
	return &d
}

func (f *fakeStore) historyCount(entryID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.histories[entryID])
}

func (f *fakeStore) historyRows(entryID string) []core.EntrySLTPHistory {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneHistories(f.histories[entryID])
}

func (f *fakeStore) activeExitCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, ex := range f.exits {
		if ex.DeletedAt == nil {
			n++
		}
	}
	return n
}

func (f *fakeStore) allExits() []core.Exit {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.Exit, 0, len(f.exits))
	for _, ex := range f.exits {
		out = append(out, cloneExit(ex))
	}
	sortExitsCanonical(out)
	return out
}

func (f *fakeStore) exitByID(id string) core.Exit {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneExit(f.exits[id])
}

func (f *fakeStore) entryByID(id string) core.Entry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneEntry(f.entries[id])
}

func (f *fakeStore) trackerByID(id string) core.Tracker {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneTracker(f.trackers[id])
}

// --- fakeTx: runs inside WithTx/WithTrackerTx while f.mu is held ---

type fakeTx struct {
	f *fakeStore
}

func (t *fakeTx) nowOr(tm time.Time) time.Time {
	if !tm.IsZero() {
		return tm
	}
	return t.f.now()
}

func (t *fakeTx) GetTrackerByKey(ctx context.Context, key string) (*core.Tracker, error) {
	for _, tr := range t.f.trackers {
		if tr.Key == key {
			cp := cloneTracker(tr)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (t *fakeTx) UpsertTracker(ctx context.Context, tr core.Tracker) (*core.Tracker, error) {
	var existingID string
	for id, cur := range t.f.trackers {
		if cur.Key == tr.Key {
			existingID = id
			break
		}
	}
	if existingID != "" {
		cur := t.f.trackers[existingID]
		cur.Mode = tr.Mode
		cur.Name = tr.Name
		cur.StrategyName = cloneStringPtr(tr.StrategyName)
		cur.RunID = cloneStringPtr(tr.RunID)
		cur.BrokerAccount = cloneStringPtr(tr.BrokerAccount)
		if tr.BaseCurrency != "" {
			cur.BaseCurrency = tr.BaseCurrency
		}
		cur.StartedAt = tr.StartedAt
		cur.EndedAt = cloneTimePtr(tr.EndedAt)
		cur.Meta = append(json.RawMessage(nil), tr.Meta...)
		if !tr.LastSeenAt.IsZero() {
			cur.LastSeenAt = tr.LastSeenAt
		}
		cur.UpdatedAt = t.nowOr(tr.UpdatedAt)
		t.f.trackers[existingID] = cur
		if err := t.f.runHook("tracker.upsert"); err != nil {
			return nil, err
		}
		cp := cloneTracker(cur)
		return &cp, nil
	}
	if _, exists := t.f.trackers[tr.ID]; exists {
		return nil, fmt.Errorf("fake: duplicate tracker id %s", tr.ID)
	}
	if tr.BaseCurrency == "" {
		tr.BaseCurrency = "USD"
	}
	if tr.CreatedAt.IsZero() {
		tr.CreatedAt = t.f.now()
	}
	if tr.UpdatedAt.IsZero() {
		tr.UpdatedAt = tr.CreatedAt
	}
	if tr.LastSeenAt.IsZero() {
		tr.LastSeenAt = tr.CreatedAt
	}
	stored := cloneTracker(tr)
	t.f.trackers[stored.ID] = stored
	if err := t.f.runHook("tracker.upsert"); err != nil {
		return nil, err
	}
	cp := cloneTracker(stored)
	return &cp, nil
}

func (t *fakeTx) UpdateTrackerUserFields(ctx context.Context, id string, notes *string, tags []string, archived bool) error {
	tr, ok := t.f.trackers[id]
	if !ok {
		return ErrNotFound
	}
	tr.Notes = cloneStringPtr(notes)
	tr.Tags = normalizeTags(tags)
	tr.Archived = archived
	tr.UpdatedAt = t.f.now()
	t.f.trackers[id] = tr
	return t.f.runHook("tracker.update")
}

func (t *fakeTx) SetDirtyFrom(ctx context.Context, id string, date core.Date) error {
	if !date.Valid() {
		return fmt.Errorf("fake: invalid date %q", date)
	}
	tr, ok := t.f.trackers[id]
	if !ok {
		return ErrNotFound
	}
	if tr.ValuationDirtyFrom == nil || date < *tr.ValuationDirtyFrom {
		d := date
		tr.ValuationDirtyFrom = &d
	}
	tr.UpdatedAt = t.f.now()
	t.f.trackers[id] = tr
	return t.f.runHook("tracker.set_dirty")
}

func (t *fakeTx) GetEntryActiveByID(ctx context.Context, id string) (*core.Entry, error) {
	e, ok := t.f.entries[id]
	if !ok || e.DeletedAt != nil {
		return nil, ErrNotFound
	}
	cp := cloneEntry(e)
	return &cp, nil
}

func (t *fakeTx) GetEntryByExternalID(ctx context.Context, trackerID, externalID string) (*core.Entry, error) {
	for _, e := range t.f.entries {
		if e.TrackerID == trackerID && e.ExternalID != nil && *e.ExternalID == externalID {
			cp := cloneEntry(e)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (t *fakeTx) ListOpenEntriesByTracker(ctx context.Context, trackerID string) ([]core.Entry, error) {
	out := make([]core.Entry, 0)
	for _, e := range t.f.entries {
		if e.TrackerID == trackerID && e.DeletedAt == nil && e.RemainingQuantity.IsPositive() {
			out = append(out, cloneEntry(e))
		}
	}
	sortEntriesFIFO(out)
	return out, nil
}

func (t *fakeTx) InsertEntry(ctx context.Context, e core.Entry) error {
	if _, exists := t.f.entries[e.ID]; exists {
		return fmt.Errorf("fake: duplicate entry id %s", e.ID)
	}
	if e.ExternalID != nil {
		for _, other := range t.f.entries {
			if other.TrackerID == e.TrackerID && other.ExternalID != nil && *other.ExternalID == *e.ExternalID {
				return fmt.Errorf("fake: duplicate entry external_id %s", *e.ExternalID)
			}
		}
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = t.f.now()
	}
	if e.UpdatedAt.IsZero() {
		e.UpdatedAt = e.CreatedAt
	}
	t.f.entries[e.ID] = cloneEntry(e)
	return t.f.runHook("entry.insert")
}

func (t *fakeTx) UpdateEntry(ctx context.Context, e core.Entry) error {
	cur, ok := t.f.entries[e.ID]
	if !ok || cur.DeletedAt != nil {
		return nil // mimics UPDATE ... WHERE deleted_at IS NULL affecting 0 rows
	}
	cur.Symbol = e.Symbol
	cur.Side = e.Side
	cur.Quantity = e.Quantity
	cur.RemainingQuantity = e.RemainingQuantity
	cur.EntryPrice = e.EntryPrice
	cur.EntryTime = e.EntryTime
	cur.Commission = e.Commission
	cur.InitialSL = cloneDecPtr(e.InitialSL)
	cur.InitialTP = cloneDecPtr(e.InitialTP)
	cur.CurrentSL = cloneDecPtr(e.CurrentSL)
	cur.CurrentTP = cloneDecPtr(e.CurrentTP)
	cur.Status = e.Status
	cur.Notes = cloneStringPtr(e.Notes)
	cur.Tags = normalizeTags(e.Tags)
	cur.UpdatedAt = t.nowOr(e.UpdatedAt)
	t.f.entries[e.ID] = cur
	return t.f.runHook("entry.update")
}

func (t *fakeTx) UpdateEntryRemaining(ctx context.Context, id string, remaining decimal.Decimal, status core.EntryStatus) error {
	cur, ok := t.f.entries[id]
	if !ok || cur.DeletedAt != nil {
		return nil
	}
	cur.RemainingQuantity = remaining
	cur.Status = status
	cur.UpdatedAt = t.f.now()
	t.f.entries[id] = cur
	return t.f.runHook("entry.update_remaining")
}

func (t *fakeTx) SoftDeleteEntry(ctx context.Context, id string, deletedAt time.Time) error {
	cur, ok := t.f.entries[id]
	if !ok || cur.DeletedAt != nil {
		return ErrNotFound
	}
	d := deletedAt
	cur.DeletedAt = &d
	t.f.entries[id] = cur
	return t.f.runHook("entry.delete")
}

func (t *fakeTx) InsertHistory(ctx context.Context, h core.EntrySLTPHistory) error {
	if _, ok := t.f.entries[h.EntryID]; !ok {
		return fmt.Errorf("fake: history for unknown entry %s", h.EntryID)
	}
	t.f.histories[h.EntryID] = append(t.f.histories[h.EntryID], cloneHistory(h))
	return t.f.runHook("history.insert")
}

func (t *fakeTx) ListHistoryByEntries(ctx context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error) {
	out := make([]core.EntrySLTPHistory, 0)
	for _, id := range entryIDs {
		out = append(out, cloneHistories(t.f.histories[id])...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].ChangedAt.Equal(out[j].ChangedAt) {
			return out[i].ChangedAt.Before(out[j].ChangedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func (t *fakeTx) GetExitActiveByID(ctx context.Context, id string) (*core.Exit, error) {
	ex, ok := t.f.exits[id]
	if !ok || ex.DeletedAt != nil {
		return nil, ErrNotFound
	}
	cp := cloneExit(ex)
	return &cp, nil
}

func (t *fakeTx) ListExitsByEntry(ctx context.Context, entryID string, includeDeleted bool) ([]core.Exit, error) {
	return listExitsFor(t.f.exits, entryID, includeDeleted), nil
}

func (t *fakeTx) ListExitsByExternalID(ctx context.Context, trackerID, externalID string) ([]core.Exit, error) {
	out := make([]core.Exit, 0)
	for _, ex := range t.f.exits {
		if ex.TrackerID == trackerID && ex.ExternalID != nil && *ex.ExternalID == externalID {
			out = append(out, cloneExit(ex))
		}
	}
	sortExitsCanonical(out)
	return out, nil
}

func (t *fakeTx) InsertExit(ctx context.Context, e core.Exit) error {
	if _, exists := t.f.exits[e.ID]; exists {
		return fmt.Errorf("fake: duplicate exit id %s", e.ID)
	}
	if e.ExternalID != nil {
		for _, other := range t.f.exits {
			if other.TrackerID == e.TrackerID && other.EntryID == e.EntryID &&
				other.ExternalID != nil && *other.ExternalID == *e.ExternalID {
				return fmt.Errorf("fake: duplicate exit external_id %s for entry %s", *e.ExternalID, e.EntryID)
			}
		}
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = t.f.now()
	}
	if e.UpdatedAt.IsZero() {
		e.UpdatedAt = e.CreatedAt
	}
	t.f.exits[e.ID] = cloneExit(e)
	return t.f.runHook("exit.insert")
}

func (t *fakeTx) UpdateExit(ctx context.Context, e core.Exit) error {
	cur, ok := t.f.exits[e.ID]
	if !ok || cur.DeletedAt != nil {
		return nil
	}
	cur.Quantity = e.Quantity
	cur.Price = e.Price
	cur.Commission = e.Commission
	cur.ExitTime = e.ExitTime
	cur.Reason = e.Reason
	cur.ReasonSource = e.ReasonSource
	cur.RealizedPnL = e.RealizedPnL
	cur.RealizedR = cloneDecPtr(e.RealizedR)
	cur.Notes = cloneStringPtr(e.Notes)
	cur.UpdatedAt = t.nowOr(e.UpdatedAt)
	t.f.exits[e.ID] = cur
	return t.f.runHook("exit.update")
}

func (t *fakeTx) SoftDeleteExit(ctx context.Context, id string, deletedAt time.Time) error {
	cur, ok := t.f.exits[id]
	if !ok || cur.DeletedAt != nil {
		return ErrNotFound
	}
	d := deletedAt
	cur.DeletedAt = &d
	t.f.exits[id] = cur
	return t.f.runHook("exit.delete")
}

func (t *fakeTx) GetCashFlowActiveByID(ctx context.Context, id string) (*core.CashFlow, error) {
	cf, ok := t.f.cashFlows[id]
	if !ok || cf.DeletedAt != nil {
		return nil, ErrNotFound
	}
	cp := cloneCashFlow(cf)
	return &cp, nil
}

func (t *fakeTx) FindCashFlowByExternalID(ctx context.Context, trackerID, externalID string) (*core.CashFlow, error) {
	for _, cf := range t.f.cashFlows {
		if cf.TrackerID == trackerID && cf.ExternalID != nil && *cf.ExternalID == externalID {
			cp := cloneCashFlow(cf)
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (t *fakeTx) InsertCashFlow(ctx context.Context, cf core.CashFlow) error {
	if _, exists := t.f.cashFlows[cf.ID]; exists {
		return fmt.Errorf("fake: duplicate cash flow id %s", cf.ID)
	}
	if cf.ExternalID != nil {
		for _, other := range t.f.cashFlows {
			if other.TrackerID == cf.TrackerID && other.ExternalID != nil && *other.ExternalID == *cf.ExternalID {
				return fmt.Errorf("fake: duplicate cash flow external_id %s", *cf.ExternalID)
			}
		}
	}
	if cf.CreatedAt.IsZero() {
		cf.CreatedAt = t.f.now()
	}
	if cf.UpdatedAt.IsZero() {
		cf.UpdatedAt = cf.CreatedAt
	}
	t.f.cashFlows[cf.ID] = cloneCashFlow(cf)
	return t.f.runHook("cash_flow.insert")
}

func (t *fakeTx) UpdateCashFlow(ctx context.Context, cf core.CashFlow) error {
	cur, ok := t.f.cashFlows[cf.ID]
	if !ok || cur.DeletedAt != nil {
		return nil
	}
	cur.Type = cf.Type
	cur.Amount = cf.Amount
	cur.OccurredAt = cf.OccurredAt
	cur.Symbol = cloneStringPtr(cf.Symbol)
	cur.Note = cloneStringPtr(cf.Note)
	cur.UpdatedAt = t.nowOr(cf.UpdatedAt)
	t.f.cashFlows[cf.ID] = cur
	return t.f.runHook("cash_flow.update")
}

func (t *fakeTx) SoftDeleteCashFlow(ctx context.Context, id string, deletedAt time.Time) error {
	cur, ok := t.f.cashFlows[id]
	if !ok || cur.DeletedAt != nil {
		return ErrNotFound
	}
	d := deletedAt
	cur.DeletedAt = &d
	t.f.cashFlows[id] = cur
	return t.f.runHook("cash_flow.delete")
}

func (t *fakeTx) InsertAudit(ctx context.Context, a core.AuditLog) error {
	t.f.audits = append(t.f.audits, cloneAudit(a))
	return t.f.runHook("audit.insert")
}

var _ Store = (*fakeStore)(nil)
var _ Tx = (*fakeTx)(nil)
