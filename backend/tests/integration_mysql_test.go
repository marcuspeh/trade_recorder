package tests

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database"
	"github.com/marcuspeh/trade_recorder/backend/app/database/migrations"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
)

// TestIntegrationMigrationsFromEmptySchema runs the embedded migration runner
// against an empty database: all migrations apply in order, checksums are
// recorded exactly, a re-run is a no-op, and a tampered checksum is refused by
// both migrations.Run and database.Open.
func TestIntegrationMigrationsFromEmptySchema(t *testing.T) {
	settings := testMySQLSettings(t)
	probeOrSkip(t, settings)
	ctx := context.Background()

	raw, err := sql.Open("mysql", settings.DSN())
	if err != nil {
		t.Fatalf("open raw test database: %v", err)
	}
	// Cleanups run LIFO: restore first (raw still open), then close raw.
	t.Cleanup(func() { _ = raw.Close() })
	t.Cleanup(func() {
		if err := dropAllTables(ctx, raw); err != nil {
			t.Errorf("restore test schema: %v", err)
			return
		}
		restored, err := database.Open(ctx, settings)
		if err != nil {
			t.Errorf("restore test schema: migrate: %v", err)
			return
		}
		if err := restored.Close(); err != nil {
			t.Errorf("restore test schema: close: %v", err)
		}
	})
	if err := dropAllTables(ctx, raw); err != nil {
		t.Fatalf("drop all tables: %v", err)
	}

	db, err := database.Open(ctx, settings)
	if err != nil {
		t.Fatalf("database.Open from empty schema: %v", err)
	}
	defer db.Close()

	// All 10 schema tables plus schema_migrations are present.
	rows, err := db.QueryContext(ctx,
		"SELECT table_name FROM information_schema.tables WHERE table_schema = DATABASE()")
	if err != nil {
		t.Fatalf("query tables: %v", err)
	}
	gotTables := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatalf("scan table name: %v", err)
		}
		gotTables[name] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate tables: %v", err)
	}
	rows.Close()
	for _, table := range allTables {
		if !gotTables[table] {
			t.Errorf("table %q missing after migrations; present: %v", table, gotTables)
		}
	}

	// schema_migrations records one row per embedded SQL file with the exact
	// SHA-256 of the file.
	files, err := filepath.Glob(filepath.Join("..", "app", "database", "migrations", "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("glob migration files: %v (files=%v)", err, files)
	}
	type expectedMigration struct {
		version  int
		checksum string
	}
	expected := make([]expectedMigration, 0, len(files))
	for _, path := range files {
		base := filepath.Base(path)
		idx := strings.IndexByte(base, '_')
		if idx <= 0 {
			t.Fatalf("unexpected migration filename %q", base)
		}
		version, err := strconv.Atoi(base[:idx])
		if err != nil {
			t.Fatalf("parse migration version from %q: %v", base, err)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read migration %q: %v", path, err)
		}
		sum := sha256.Sum256(content)
		expected = append(expected, expectedMigration{
			version:  version,
			checksum: hex.EncodeToString(sum[:]),
		})
	}

	applied := make(map[int]string)
	migRows, err := db.QueryContext(ctx, "SELECT version, checksum FROM schema_migrations")
	if err != nil {
		t.Fatalf("query schema_migrations: %v", err)
	}
	for migRows.Next() {
		var version int
		var checksum string
		if err := migRows.Scan(&version, &checksum); err != nil {
			migRows.Close()
			t.Fatalf("scan schema_migrations: %v", err)
		}
		applied[version] = checksum
	}
	if err := migRows.Err(); err != nil {
		migRows.Close()
		t.Fatalf("iterate schema_migrations: %v", err)
	}
	migRows.Close()
	if len(applied) != len(expected) {
		t.Fatalf("schema_migrations rows = %d, want %d", len(applied), len(expected))
	}
	for _, m := range expected {
		if got, ok := applied[m.version]; !ok {
			t.Errorf("migration version %03d not recorded", m.version)
		} else if got != m.checksum {
			t.Errorf("migration version %03d checksum = %s, want %s", m.version, got, m.checksum)
		}
	}

	// Re-running the migrations is a no-op.
	beforeCount := queryInt(t, db, "SELECT COUNT(*) FROM schema_migrations")
	if err := migrations.Run(ctx, db); err != nil {
		t.Fatalf("re-run migrations: %v", err)
	}
	if afterCount := queryInt(t, db, "SELECT COUNT(*) FROM schema_migrations"); afterCount != beforeCount {
		t.Fatalf("schema_migrations rows after re-run = %d, want %d", afterCount, beforeCount)
	}

	// A tampered checksum is refused, both by migrations.Run and by the
	// startup path database.Open.
	tamperedVersion := expected[0].version
	if _, err := db.ExecContext(ctx,
		"UPDATE schema_migrations SET checksum = ? WHERE version = ?",
		strings.Repeat("0", 64), tamperedVersion,
	); err != nil {
		t.Fatalf("tamper checksum: %v", err)
	}
	err = migrations.Run(ctx, db)
	if err == nil {
		t.Fatal("migrations.Run succeeded with tampered checksum, want checksum mismatch error")
	}
	if !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("migrations.Run tampered error = %v, want checksum mismatch", err)
	}
	opened, openErr := database.Open(ctx, settings)
	if opened != nil {
		_ = opened.Close()
	}
	if openErr == nil {
		t.Fatal("database.Open succeeded with tampered checksum, want refusal")
	}
	if !strings.Contains(openErr.Error(), "checksum mismatch") {
		t.Fatalf("database.Open tampered error = %v, want checksum mismatch", openErr)
	}
}

// TestIntegrationSchemaConstraintsAndUpsert verifies MySQL 8-specific SQL and
// constraints that sqlmock cannot validate: row-alias upsert, DATE/DECIMAL
// round-trips, NULL uniqueness semantics for external_id, duplicate rejection
// at the DB level, and the exit (tracker, external_id, entry) unique key.
func TestIntegrationSchemaConstraintsAndUpsert(t *testing.T) {
	_, db := openMySQLTestDB(t)
	ctx := context.Background()

	trackerRepo := repositories.NewTrackerRepo(db)
	trackerID := testID(1)
	created, err := trackerRepo.Upsert(ctx, core.Tracker{
		ID: trackerID, Key: "row-alias", Mode: core.ModeLive, Name: "First",
		StartedAt: tStarted, LastSeenAt: tStarted,
	})
	if err != nil {
		t.Fatalf("tracker upsert insert: %v", err)
	}
	if created.ID != trackerID || created.Name != "First" {
		t.Fatalf("tracker upsert insert = {id:%s name:%s}, want {%s First}", created.ID, created.Name, trackerID)
	}
	// Same key with a different supplied id: ON DUPLICATE KEY UPDATE ... AS new
	// updates framework fields but keeps the stored primary key.
	updated, err := trackerRepo.Upsert(ctx, core.Tracker{
		ID: testID(2), Key: "row-alias", Mode: core.ModeLive, Name: "Second",
		StartedAt: tStarted, LastSeenAt: tStarted,
	})
	if err != nil {
		t.Fatalf("tracker upsert duplicate-key update (row alias SQL): %v", err)
	}
	if updated.ID != trackerID {
		t.Errorf("tracker upsert changed id to %q, want %q", updated.ID, trackerID)
	}
	if updated.Name != "Second" {
		t.Errorf("tracker upsert name = %q, want Second", updated.Name)
	}
	if n := queryInt(t, db, "SELECT COUNT(*) FROM trackers WHERE `key` = ?", "row-alias"); n != 1 {
		t.Errorf("trackers with key row-alias = %d, want 1", n)
	}
	if name := queryString(t, db, "SELECT name FROM trackers WHERE `key` = ?", "row-alias"); name != "Second" {
		t.Errorf("stored tracker name = %q, want Second", name)
	}

	otherTrackerID := testID(3)
	if _, err := trackerRepo.Upsert(ctx, core.Tracker{
		ID: otherTrackerID, Key: "row-alias-2", Mode: core.ModeBacktest, Name: "Other",
		StartedAt: tStarted, LastSeenAt: tStarted,
	}); err != nil {
		t.Fatalf("tracker upsert second tracker: %v", err)
	}

	entryRepo := repositories.NewEntryRepo(db)
	entryBase := func(id, trID string, externalID *string) core.Entry {
		return core.Entry{
			ID:                id,
			TrackerID:         trID,
			ExternalID:        externalID,
			Symbol:            "AAPL",
			Side:              core.SideLong,
			Quantity:          mustDec(t, "1"),
			RemainingQuantity: mustDec(t, "1"),
			EntryPrice:        mustDec(t, "100"),
			EntryTime:         tEntryTime,
			Commission:        mustDec(t, "0"),
			Status:            core.EntryStatusOpen,
			Source:            core.SourceManual,
		}
	}
	// Multiple NULL external_ids for the same tracker are allowed by the
	// MySQL unique index.
	if err := entryRepo.Insert(ctx, entryBase(testID(10), trackerID, nil)); err != nil {
		t.Fatalf("insert entry with NULL external_id #1: %v", err)
	}
	if err := entryRepo.Insert(ctx, entryBase(testID(11), trackerID, nil)); err != nil {
		t.Fatalf("insert entry with NULL external_id #2: %v", err)
	}
	if n := queryInt(t, db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND external_id IS NULL", trackerID); n != 2 {
		t.Fatalf("entries with NULL external_id = %d, want 2", n)
	}
	// Duplicate active (tracker_id, external_id) is rejected by MySQL (1062).
	dupExt := "dup-ext"
	if err := entryRepo.Insert(ctx, entryBase(testID(12), trackerID, &dupExt)); err != nil {
		t.Fatalf("insert entry with external_id: %v", err)
	}
	err = entryRepo.Insert(ctx, entryBase(testID(13), trackerID, &dupExt))
	if err == nil || !isMySQLDuplicate(err) {
		t.Fatalf("duplicate active entry external_id error = %v, want MySQL 1062", err)
	}
	// The unique key is scoped per tracker.
	if err := entryRepo.Insert(ctx, entryBase(testID(14), otherTrackerID, &dupExt)); err != nil {
		t.Fatalf("same external_id on another tracker: %v", err)
	}

	cashFlowRepo := repositories.NewCashFlowRepo(db)
	cfBase := func(id string, externalID *string) core.CashFlow {
		return core.CashFlow{
			ID: id, TrackerID: trackerID, Type: core.CashFlowDeposit,
			Amount: mustDec(t, "100"), OccurredAt: tEntryTime, ExternalID: externalID,
		}
	}
	if err := cashFlowRepo.Insert(ctx, cfBase(testID(20), nil)); err != nil {
		t.Fatalf("insert cash flow with NULL external_id #1: %v", err)
	}
	if err := cashFlowRepo.Insert(ctx, cfBase(testID(21), nil)); err != nil {
		t.Fatalf("insert cash flow with NULL external_id #2: %v", err)
	}
	cfDupExt := "cf-dup-ext"
	if err := cashFlowRepo.Insert(ctx, cfBase(testID(22), &cfDupExt)); err != nil {
		t.Fatalf("insert cash flow with external_id: %v", err)
	}
	err = cashFlowRepo.Insert(ctx, cfBase(testID(23), &cfDupExt))
	if err == nil || !isMySQLDuplicate(err) {
		t.Fatalf("duplicate active cash flow external_id error = %v, want MySQL 1062", err)
	}

	// Exits are unique per (tracker_id, external_id, entry_id): a fill spanning
	// two lots may share external_id, but the same entry cannot repeat it.
	exitRepo := repositories.NewExitRepo(db)
	exitExt := "exit-dup-ext"
	makeExit := func(id, entryID string, externalID *string) core.Exit {
		return core.Exit{
			ID: id, TrackerID: trackerID, EntryID: entryID, ExternalID: externalID,
			Quantity: mustDec(t, "0.5"), Price: mustDec(t, "110"),
			ExitTime: tExit1, Commission: mustDec(t, "0"),
			Reason: core.ExitReasonTP, ReasonSource: core.ReasonSourceInferred,
			Source: core.SourceManual, RealizedPnL: mustDec(t, "5"),
		}
	}
	if err := exitRepo.Insert(ctx, makeExit(testID(30), testID(12), &exitExt)); err != nil {
		t.Fatalf("insert exit with external_id: %v", err)
	}
	err = exitRepo.Insert(ctx, makeExit(testID(31), testID(12), &exitExt))
	if err == nil || !isMySQLDuplicate(err) {
		t.Fatalf("duplicate (tracker, external_id, entry_id) error = %v, want MySQL 1062", err)
	}
	if err := exitRepo.Insert(ctx, makeExit(testID(32), testID(11), &exitExt)); err != nil {
		t.Fatalf("same exit external_id on a different entry: %v", err)
	}
	// NULL external_ids are not deduplicated by MySQL either.
	if err := exitRepo.Insert(ctx, makeExit(testID(33), testID(12), nil)); err != nil {
		t.Fatalf("insert exit with NULL external_id #1: %v", err)
	}
	if err := exitRepo.Insert(ctx, makeExit(testID(34), testID(12), nil)); err != nil {
		t.Fatalf("insert exit with NULL external_id #2: %v", err)
	}

	// DATE and DECIMAL(20,6)/(20,12) round-trip through the row-alias
	// tracker_daily upsert.
	dailyRepo := repositories.NewDailyRepo(db)
	row := core.DailyRow{
		TrackerID:      trackerID,
		TradeDate:      core.Date("2026-12-15"),
		Cash:           mustDec(t, "1000.123456"),
		PositionsValue: mustDec(t, "2000.654321"),
		Equity:         mustDec(t, "3000.777777"),
		ExternalFlow:   mustDec(t, "0.000001"),
		DailyReturn:    mustDec(t, "0.123456789012"),
		Flags:          []string{"MISSING_MARK:AAPL"},
	}
	if err := dailyRepo.UpsertBatch(ctx, []core.DailyRow{row}); err != nil {
		t.Fatalf("upsert daily row: %v", err)
	}
	last, err := dailyRepo.GetLastDate(ctx, trackerID)
	if err != nil {
		t.Fatalf("GetLastDate: %v", err)
	}
	if last == nil || *last != core.Date("2026-12-15") {
		t.Fatalf("GetLastDate = %v, want 2026-12-15", last)
	}
	rows, err := dailyRepo.List(ctx, trackerID, nil, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("List daily rows = %d, err=%v; want 1 row", len(rows), err)
	}
	got := rows[0]
	if got.TradeDate != core.Date("2026-12-15") {
		t.Errorf("trade_date = %s, want 2026-12-15", got.TradeDate)
	}
	if got.Cash.String() != "1000.123456" ||
		got.PositionsValue.String() != "2000.654321" ||
		got.Equity.String() != "3000.777777" ||
		got.ExternalFlow.String() != "0.000001" ||
		got.DailyReturn.String() != "0.123456789012" {
		t.Errorf("daily decimals round-trip = cash:%s positions:%s equity:%s flow:%s ret:%s",
			got.Cash, got.PositionsValue, got.Equity, got.ExternalFlow, got.DailyReturn)
	}
	if len(got.Flags) != 1 || got.Flags[0] != "MISSING_MARK:AAPL" {
		t.Errorf("daily flags = %v, want [MISSING_MARK:AAPL]", got.Flags)
	}
	// Upsert the same (tracker_id, trade_date) again via the row alias.
	row.Equity = mustDec(t, "3000.888888")
	row.Flags = nil
	if err := dailyRepo.UpsertBatch(ctx, []core.DailyRow{row}); err != nil {
		t.Fatalf("upsert daily row update: %v", err)
	}
	rows, err = dailyRepo.List(ctx, trackerID, nil, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("List daily rows after upsert = %d, err=%v; want 1 row", len(rows), err)
	}
	if rows[0].Equity.String() != "3000.888888" {
		t.Errorf("daily equity after upsert = %s, want 3000.888888", rows[0].Equity)
	}
	if len(rows[0].Flags) != 0 {
		t.Errorf("daily flags after upsert = %v, want empty", rows[0].Flags)
	}
}

// TestIntegrationRepositoryRoundTrips verifies real MySQL scans and writes that
// sqlmock could not cover: decimal precision, DATETIME(3) UTC, JSON columns,
// update/soft-delete semantics, GetActiveByID, and audit before/after JSON.
func TestIntegrationRepositoryRoundTrips(t *testing.T) {
	_, db := openMySQLTestDB(t)
	ctx := context.Background()

	ts := time.Date(2026, 12, 10, 15, 30, 45, 123_000_000, time.UTC)
	ended := ts.Add(24 * time.Hour)
	trackerID := testID(100)
	trackerRepo := repositories.NewTrackerRepo(db)
	if _, err := trackerRepo.Upsert(ctx, core.Tracker{
		ID:            trackerID,
		Key:           "repo-roundtrip",
		Mode:          core.ModeLive,
		Name:          "Repo Roundtrip",
		StrategyName:  ptrTo("strat"),
		RunID:         ptrTo("run-1"),
		BrokerAccount: ptrTo("DU1"),
		BaseCurrency:  "USD",
		StartedAt:     ts,
		EndedAt:       &ended,
		Meta:          json.RawMessage(`{"b":2,"a":["x"]}`),
		Notes:         ptrTo("tracker note"),
		Tags:          []string{"one", "two"},
		Archived:      true,
		LastSeenAt:    ts,
	}); err != nil {
		t.Fatalf("upsert tracker: %v", err)
	}
	tracker, err := trackerRepo.GetByID(ctx, trackerID)
	if err != nil {
		t.Fatalf("GetByID tracker: %v", err)
	}
	if !tracker.StartedAt.Equal(ts) || !tracker.StartedAt.Equal(ts.Truncate(time.Millisecond)) {
		t.Errorf("tracker started_at = %v, want %v", tracker.StartedAt, ts)
	}
	if tracker.StartedAt.Location() != time.UTC {
		t.Errorf("tracker started_at location = %v, want UTC", tracker.StartedAt.Location())
	}
	if tracker.EndedAt == nil || !tracker.EndedAt.Equal(ended) {
		t.Errorf("tracker ended_at = %v, want %v", tracker.EndedAt, ended)
	}
	if tracker.Mode != core.ModeLive || tracker.BaseCurrency != "USD" || !tracker.Archived {
		t.Errorf("tracker scalar fields = mode:%s currency:%s archived:%v", tracker.Mode, tracker.BaseCurrency, tracker.Archived)
	}
	if tracker.Notes == nil || *tracker.Notes != "tracker note" {
		t.Errorf("tracker notes = %v, want tracker note", tracker.Notes)
	}
	if len(tracker.Tags) != 2 || tracker.Tags[0] != "one" || tracker.Tags[1] != "two" {
		t.Errorf("tracker tags = %v, want [one two]", tracker.Tags)
	}
	if tracker.ValuationDirtyFrom != nil {
		t.Errorf("tracker dirty = %v, want nil", *tracker.ValuationDirtyFrom)
	}
	meta := decodeRawJSONObject(t, tracker.Meta, "trackers.meta")
	if n, ok := meta["b"].(json.Number); !ok || n.String() != "2" {
		t.Errorf("meta.b = %#v, want number 2", meta["b"])
	}

	// Entries: DECIMAL(20,6), DATETIME(3), JSON tags, nullable pointers.
	entryRepo := repositories.NewEntryRepo(db)
	entryID := testID(101)
	entryTime := time.Date(2026, 12, 10, 15, 30, 45, 123_000_000, time.UTC)
	qty := mustDec(t, "12345678901234.123456")
	price := mustDec(t, "123.456789")
	commission := mustDec(t, "0.000001")
	sl := mustDec(t, "100.000001")
	tp := mustDec(t, "200.000002")
	if err := entryRepo.Insert(ctx, core.Entry{
		ID:                entryID,
		TrackerID:         trackerID,
		ExternalID:        ptrTo("entry-ext-1"),
		OrderRef:          ptrTo("ord-1"),
		Symbol:            "AAPL",
		Side:              core.SideLong,
		Quantity:          qty,
		RemainingQuantity: qty,
		EntryPrice:        price,
		EntryTime:         entryTime,
		Commission:        commission,
		InitialSL:         &sl,
		InitialTP:         &tp,
		CurrentSL:         &sl,
		CurrentTP:         &tp,
		Status:            core.EntryStatusOpen,
		Source:            core.SourceLive,
		Notes:             ptrTo("entry note"),
		Tags:              []string{"tag-a", "tag-b"},
	}); err != nil {
		t.Fatalf("insert entry: %v", err)
	}
	entry, err := entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry: %v", err)
	}
	if entry.Quantity.String() != "12345678901234.123456" ||
		entry.RemainingQuantity.String() != "12345678901234.123456" ||
		entry.EntryPrice.String() != "123.456789" ||
		entry.Commission.String() != "0.000001" {
		t.Errorf("entry decimals = qty:%s rem:%s price:%s comm:%s",
			entry.Quantity, entry.RemainingQuantity, entry.EntryPrice, entry.Commission)
	}
	if entry.InitialSL == nil || entry.InitialSL.String() != "100.000001" ||
		entry.InitialTP == nil || entry.InitialTP.String() != "200.000002" {
		t.Errorf("entry levels = sl:%v tp:%v", entry.InitialSL, entry.InitialTP)
	}
	if !entry.EntryTime.Equal(entryTime) || entry.EntryTime.Location() != time.UTC {
		t.Errorf("entry_time = %v (%v), want %v UTC", entry.EntryTime, entry.EntryTime.Location(), entryTime)
	}
	if entry.EntryTime.Nanosecond() != 123_000_000 {
		t.Errorf("entry_time nanoseconds = %d, want 123000000", entry.EntryTime.Nanosecond())
	}
	if entry.CreatedAt.IsZero() || entry.CreatedAt.Location() != time.UTC {
		t.Errorf("entry created_at = %v (%v), want non-zero UTC", entry.CreatedAt, entry.CreatedAt.Location())
	}
	if entry.ExternalID == nil || *entry.ExternalID != "entry-ext-1" {
		t.Errorf("entry external_id = %v, want entry-ext-1", entry.ExternalID)
	}
	if len(entry.Tags) != 2 || entry.Tags[0] != "tag-a" || entry.Tags[1] != "tag-b" {
		t.Errorf("entry tags = %v, want [tag-a tag-b]", entry.Tags)
	}
	if entry.Status != core.EntryStatusOpen || entry.Source != core.SourceLive {
		t.Errorf("entry status/source = %s/%s", entry.Status, entry.Source)
	}
	if _, err := entryRepo.GetActiveByID(ctx, testID(999)); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("GetActiveByID missing error = %v, want ErrNotFound", err)
	}

	// Update entry mutable columns.
	entry.Notes = ptrTo("updated entry")
	entry.Tags = []string{"tag-c"}
	if err := entryRepo.Update(ctx, *entry); err != nil {
		t.Fatalf("Update entry: %v", err)
	}
	entry, err = entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after update: %v", err)
	}
	if entry.Notes == nil || *entry.Notes != "updated entry" ||
		len(entry.Tags) != 1 || entry.Tags[0] != "tag-c" {
		t.Errorf("entry after update notes=%v tags=%v", entry.Notes, entry.Tags)
	}
	if entry.ExternalID == nil || *entry.ExternalID != "entry-ext-1" {
		t.Errorf("Update overwrote immutable external_id: %v", entry.ExternalID)
	}

	// Exit: DECIMAL(20,12) realized_r, DATETIME(3), update, soft delete,
	// GetActiveByID vs GetByID.
	secondEntryID := testID(102)
	if err := entryRepo.Insert(ctx, core.Entry{
		ID: secondEntryID, TrackerID: trackerID, Symbol: "MSFT", Side: core.SideShort,
		Quantity: mustDec(t, "1"), RemainingQuantity: mustDec(t, "1"),
		EntryPrice: mustDec(t, "50"), EntryTime: ts, Commission: mustDec(t, "0"),
		Status: core.EntryStatusOpen, Source: core.SourceManual,
	}); err != nil {
		t.Fatalf("insert second entry: %v", err)
	}

	exitRepo := repositories.NewExitRepo(db)
	exitID := testID(110)
	exitTime := time.Date(2026, 12, 15, 16, 0, 0, 456_000_000, time.UTC)
	realizedR := mustDec(t, "0.123456789012")
	if err := exitRepo.Insert(ctx, core.Exit{
		ID:           exitID,
		TrackerID:    trackerID,
		EntryID:      entryID,
		ExternalID:   ptrTo("exit-ext-1"),
		Quantity:     mustDec(t, "0.123456"),
		Price:        mustDec(t, "110.654321"),
		ExitTime:     exitTime,
		Commission:   mustDec(t, "0.000002"),
		Reason:       core.ExitReasonTP,
		ReasonSource: core.ReasonSourceInferred,
		Source:       core.SourceLive,
		RealizedPnL:  mustDec(t, "-123.450001"),
		RealizedR:    &realizedR,
		Notes:        ptrTo("first note"),
	}); err != nil {
		t.Fatalf("insert exit: %v", err)
	}
	exit, err := exitRepo.GetActiveByID(ctx, exitID)
	if err != nil {
		t.Fatalf("GetActiveByID exit: %v", err)
	}
	if exit.Quantity.String() != "0.123456" ||
		exit.Price.String() != "110.654321" ||
		exit.Commission.String() != "0.000002" ||
		exit.RealizedPnL.String() != "-123.450001" {
		t.Errorf("exit decimals = qty:%s price:%s comm:%s pnl:%s",
			exit.Quantity, exit.Price, exit.Commission, exit.RealizedPnL)
	}
	if exit.RealizedR == nil || exit.RealizedR.String() != "0.123456789012" {
		t.Errorf("exit realized_r = %v, want 0.123456789012", exit.RealizedR)
	}
	if !exit.ExitTime.Equal(exitTime) || exit.ExitTime.Nanosecond() != 456_000_000 {
		t.Errorf("exit_time = %v (ns=%d), want %v", exit.ExitTime, exit.ExitTime.Nanosecond(), exitTime)
	}
	if exit.Reason != core.ExitReasonTP || exit.ReasonSource != core.ReasonSourceInferred {
		t.Errorf("exit reason = %s/%s", exit.Reason, exit.ReasonSource)
	}
	exit.Price = mustDec(t, "111.111111")
	exit.RealizedPnL = mustDec(t, "1.000001")
	exit.RealizedR = ptrTo(mustDec(t, "0.500000000001"))
	exit.Notes = ptrTo("updated note")
	if err := exitRepo.Update(ctx, *exit); err != nil {
		t.Fatalf("Update exit: %v", err)
	}
	exit, err = exitRepo.GetActiveByID(ctx, exitID)
	if err != nil {
		t.Fatalf("GetActiveByID exit after update: %v", err)
	}
	if exit.Price.String() != "111.111111" || exit.RealizedPnL.String() != "1.000001" ||
		exit.RealizedR == nil || exit.RealizedR.String() != "0.500000000001" ||
		exit.Notes == nil || *exit.Notes != "updated note" {
		t.Errorf("exit after update = price:%s pnl:%s r:%v notes:%v",
			exit.Price, exit.RealizedPnL, exit.RealizedR, exit.Notes)
	}
	if exit.Source != core.SourceLive {
		t.Errorf("Update overwrote immutable source: %s", exit.Source)
	}
	if err := exitRepo.SoftDelete(ctx, exitID, tNow); err != nil {
		t.Fatalf("SoftDelete exit: %v", err)
	}
	if _, err := exitRepo.GetActiveByID(ctx, exitID); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("GetActiveByID soft-deleted exit error = %v, want ErrNotFound", err)
	}
	deletedExit, err := exitRepo.GetByID(ctx, exitID)
	if err != nil {
		t.Fatalf("GetByID soft-deleted exit: %v", err)
	}
	if deletedExit.DeletedAt == nil || !deletedExit.DeletedAt.Equal(tNow) {
		t.Errorf("exit deleted_at = %v, want %v", deletedExit.DeletedAt, tNow)
	}
	if err := exitRepo.SoftDelete(ctx, exitID, tNow); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("second SoftDelete exit error = %v, want ErrNotFound", err)
	}

	// Entry history persists and outlives entry soft delete.
	oldSL := mustDec(t, "95")
	newSL := mustDec(t, "97")
	histID := testID(120)
	if err := entryRepo.InsertHistory(ctx, core.EntrySLTPHistory{
		ID: histID, EntryID: entryID, Field: core.SLTPFieldSL,
		OldPrice: &oldSL, NewPrice: &newSL, ChangedAt: ts,
		Source: core.SLTPHistorySourceUser,
	}); err != nil {
		t.Fatalf("InsertHistory: %v", err)
	}
	hist, err := entryRepo.ListHistoryByEntry(ctx, entryID)
	if err != nil || len(hist) != 1 {
		t.Fatalf("ListHistoryByEntry = %d rows, err=%v; want 1", len(hist), err)
	}
	if hist[0].ID != histID || hist[0].Field != core.SLTPFieldSL ||
		hist[0].OldPrice == nil || hist[0].OldPrice.String() != "95" ||
		hist[0].NewPrice == nil || hist[0].NewPrice.String() != "97" {
		t.Errorf("history row = %+v", hist[0])
	}
	if err := entryRepo.SoftDelete(ctx, entryID, tNow); err != nil {
		t.Fatalf("SoftDelete entry: %v", err)
	}
	if _, err := entryRepo.GetActiveByID(ctx, entryID); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("GetActiveByID soft-deleted entry error = %v, want ErrNotFound", err)
	}
	deletedEntry, err := entryRepo.GetByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetByID soft-deleted entry: %v", err)
	}
	if deletedEntry.DeletedAt == nil || !deletedEntry.DeletedAt.Equal(tNow) {
		t.Errorf("entry deleted_at = %v, want %v", deletedEntry.DeletedAt, tNow)
	}
	if err := entryRepo.SoftDelete(ctx, entryID, tNow); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("second SoftDelete entry error = %v, want ErrNotFound", err)
	}
	if hist, err := entryRepo.ListHistoryByEntry(ctx, entryID); err != nil || len(hist) != 1 {
		t.Errorf("history after entry soft delete = %d rows, err=%v; want 1", len(hist), err)
	}

	// Cash flow: decimal precision, update, soft delete, GetActiveByID.
	cashFlowRepo := repositories.NewCashFlowRepo(db)
	cashFlowID := testID(130)
	if err := cashFlowRepo.Insert(ctx, core.CashFlow{
		ID:         cashFlowID,
		TrackerID:  trackerID,
		Type:       core.CashFlowWithdrawal,
		Amount:     mustDec(t, "-1234.567891"),
		OccurredAt: ts,
		Symbol:     ptrTo("AAPL"),
		ExternalID: ptrTo("cf-ext-1"),
		Note:       ptrTo("first"),
	}); err != nil {
		t.Fatalf("insert cash flow: %v", err)
	}
	cf, err := cashFlowRepo.GetActiveByID(ctx, cashFlowID)
	if err != nil {
		t.Fatalf("GetActiveByID cash flow: %v", err)
	}
	if cf.Amount.String() != "-1234.567891" || !cf.OccurredAt.Equal(ts) || !cf.OccurredAt.Equal(ts.Truncate(time.Millisecond)) {
		t.Errorf("cash flow scan = amount:%s occurred:%v", cf.Amount, cf.OccurredAt)
	}
	if cf.Symbol == nil || *cf.Symbol != "AAPL" || cf.ExternalID == nil || *cf.ExternalID != "cf-ext-1" {
		t.Errorf("cash flow pointers = symbol:%v external_id:%v", cf.Symbol, cf.ExternalID)
	}
	cf.Amount = mustDec(t, "-2345.678912")
	cf.Note = ptrTo("updated")
	if err := cashFlowRepo.Update(ctx, *cf); err != nil {
		t.Fatalf("Update cash flow: %v", err)
	}
	cf, err = cashFlowRepo.GetActiveByID(ctx, cashFlowID)
	if err != nil {
		t.Fatalf("GetActiveByID cash flow after update: %v", err)
	}
	if cf.Amount.String() != "-2345.678912" || cf.Note == nil || *cf.Note != "updated" {
		t.Errorf("cash flow after update = amount:%s note:%v", cf.Amount, cf.Note)
	}
	if err := cashFlowRepo.SoftDelete(ctx, cashFlowID, tNow); err != nil {
		t.Fatalf("SoftDelete cash flow: %v", err)
	}
	if _, err := cashFlowRepo.GetActiveByID(ctx, cashFlowID); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("GetActiveByID soft-deleted cash flow error = %v, want ErrNotFound", err)
	}
	deletedCF, err := cashFlowRepo.GetByID(ctx, cashFlowID)
	if err != nil {
		t.Fatalf("GetByID soft-deleted cash flow: %v", err)
	}
	if deletedCF.DeletedAt == nil || !deletedCF.DeletedAt.Equal(tNow) {
		t.Errorf("cash flow deleted_at = %v, want %v", deletedCF.DeletedAt, tNow)
	}
	if err := cashFlowRepo.SoftDelete(ctx, cashFlowID, tNow); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("second SoftDelete cash flow error = %v, want ErrNotFound", err)
	}

	// Audit: before/after JSON stored as MySQL JSON (NULL on CREATE), returned
	// via scan with valid JSON; ordering by (at, id).
	auditRepo := repositories.NewAuditRepo(db)
	updateAuditID := testID(140)
	createAuditID := testID(141)
	beforeJSON := json.RawMessage(`{"reason":"UNKNOWN","qty":"4"}`)
	afterJSON := json.RawMessage(`{"reason":"TP","qty":"4","nested":{"b":2,"a":1}}`)
	if err := auditRepo.Insert(ctx, core.AuditLog{
		ID: updateAuditID, TrackerID: trackerID, EntityType: "exit", EntityID: exitID,
		Action: core.AuditActionUpdate, Before: beforeJSON, After: afterJSON,
		At: ts, Actor: core.ActorUI,
	}); err != nil {
		t.Fatalf("insert UPDATE audit: %v", err)
	}
	if err := auditRepo.Insert(ctx, core.AuditLog{
		ID: createAuditID, TrackerID: trackerID, EntityType: "exit", EntityID: exitID,
		Action: core.AuditActionCreate, Before: nil, After: afterJSON,
		At: ts.Add(time.Second), Actor: core.ActorFramework,
	}); err != nil {
		t.Fatalf("insert CREATE audit: %v", err)
	}
	audits, err := auditRepo.List(ctx, repositories.AuditFilter{TrackerID: trackerID, EntityID: exitID})
	if err != nil || len(audits) != 2 {
		t.Fatalf("List audit = %d rows, err=%v; want 2", len(audits), err)
	}
	if audits[0].ID != updateAuditID || audits[0].Action != core.AuditActionUpdate ||
		audits[0].Actor != core.ActorUI {
		t.Errorf("audit[0] = id:%s action:%s actor:%s", audits[0].ID, audits[0].Action, audits[0].Actor)
	}
	if !json.Valid(audits[0].Before) || !json.Valid(audits[0].After) {
		t.Errorf("audit JSON invalid: before=%q after=%q", audits[0].Before, audits[0].After)
	}
	beforeObj := decodeRawJSONObject(t, audits[0].Before, "audit.before")
	afterObj := decodeRawJSONObject(t, audits[0].After, "audit.after")
	if beforeObj["reason"] != "UNKNOWN" || afterObj["reason"] != "TP" {
		t.Errorf("audit JSON values = before:%v after:%v", beforeObj, afterObj)
	}
	nested := asMap(t, afterObj["nested"], "audit.after.nested")
	if n, ok := nested["b"].(json.Number); !ok || n.String() != "2" {
		t.Errorf("audit nested.b = %#v, want number 2", nested["b"])
	}
	if audits[1].ID != createAuditID || audits[1].Action != core.AuditActionCreate ||
		audits[1].Actor != core.ActorFramework {
		t.Errorf("audit[1] = id:%s action:%s actor:%s", audits[1].ID, audits[1].Action, audits[1].Actor)
	}
	if len(audits[1].Before) != 0 {
		t.Errorf("CREATE audit before = %q, want nil/empty", audits[1].Before)
	}
	if !json.Valid(audits[1].After) {
		t.Errorf("CREATE audit after invalid JSON: %q", audits[1].After)
	}
	if kind := queryString(t, db, "SELECT JSON_TYPE(`before`) FROM audit_log WHERE id = ?", updateAuditID); kind != "OBJECT" {
		t.Errorf("audit before JSON_TYPE = %q, want OBJECT", kind)
	}
	if kind := queryString(t, db, "SELECT JSON_TYPE(`after`) FROM audit_log WHERE id = ?", createAuditID); kind != "OBJECT" {
		t.Errorf("audit after JSON_TYPE = %q, want OBJECT", kind)
	}
}
