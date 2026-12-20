package tests

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database"
	"github.com/marcuspeh/trade_recorder/backend/app/database/repositories"
	"github.com/marcuspeh/trade_recorder/backend/app/services"
)

// TestIntegrationAcceptanceBracketLifecycle covers PRD §12 item 1 over HTTP
// against real MySQL: framework bracket entry, partial exits, final exit,
// lot/partials/realized PnL and R, closed trade, audit rows and summary.
func TestIntegrationAcceptanceBracketLifecycle(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()

	// /readyz pings the real MySQL pool.
	rec := env.do(http.MethodGet, "/readyz", nil)
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "status", "ready")

	rec = env.do(http.MethodPut, "/api/v1/trackers/live-run-1", map[string]any{
		"mode":           "live",
		"name":           "Live Run",
		"strategy_name":  "breakout",
		"run_id":         "run-1",
		"broker_account": "DU123",
		"base_currency":  "usd",
		"started_at":     fmtTime(tStarted),
		"meta":           map[string]any{"param": 1},
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	tracker := decodeObject(t, rec)
	trackerID := assertStringField(t, tracker, "id")
	assertString(t, tracker, "base_currency", "USD")
	assertString(t, tracker, "started_at", fmtTime(tStarted))
	assertBool(t, tracker, "recompute_pending", true)
	assertDirtyFrom(t, env.db, trackerID, "2026-12-01")

	// Framework bracket entry fill.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "aapl",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
		"order_ref":   "ord-1",
		"external_id": "exec-e1",
		"notes":       "bracket",
		"tags":        []string{"a"},
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryObj := decodeObject(t, rec)
	entryID := assertStringField(t, entryObj, "id")
	assertString(t, entryObj, "symbol", "AAPL")
	assertString(t, entryObj, "status", "OPEN")
	assertString(t, entryObj, "source", "live")
	assertNum(t, entryObj, "quantity", "10")
	assertNum(t, entryObj, "remaining_quantity", "10")

	// The lot is persisted in MySQL with exact values.
	entryRepo := repositories.NewEntryRepo(env.db)
	storedEntry, err := entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry: %v", err)
	}
	if storedEntry.Symbol != "AAPL" || storedEntry.Side != core.SideLong ||
		storedEntry.Status != core.EntryStatusOpen || storedEntry.Source != core.SourceLive {
		t.Errorf("stored entry = symbol:%s side:%s status:%s source:%s",
			storedEntry.Symbol, storedEntry.Side, storedEntry.Status, storedEntry.Source)
	}
	if storedEntry.Quantity.String() != "10" || storedEntry.RemainingQuantity.String() != "10" ||
		storedEntry.EntryPrice.String() != "100" {
		t.Errorf("stored entry quantities = qty:%s rem:%s price:%s",
			storedEntry.Quantity, storedEntry.RemainingQuantity, storedEntry.EntryPrice)
	}
	if storedEntry.ExternalID == nil || *storedEntry.ExternalID != "exec-e1" {
		t.Errorf("stored entry external_id = %v, want exec-e1", storedEntry.ExternalID)
	}
	if !storedEntry.EntryTime.Equal(tEntryTime) {
		t.Errorf("stored entry_time = %v, want %v", storedEntry.EntryTime, tEntryTime)
	}

	exitRepo := repositories.NewExitRepo(env.db)

	// Partial exit 1: TP at 110, qty 4, fill commission 2, matched by order_ref.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    4,
		"price":       110,
		"executed_at": fmtTime(tExit1),
		"commission":  2,
		"order_ref":   "ord-1",
		"external_id": "exec-x1",
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	created := decodeObject(t, rec)
	assertBool(t, created, "created", true)
	allocs := asSlice(t, created["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	ex1 := asMap(t, allocs[0], "allocation[0]")
	ex1ID := assertStringField(t, ex1, "id")
	assertString(t, ex1, "reason", "TP")
	assertString(t, ex1, "reason_source", "INFERRED")
	assertNum(t, ex1, "realized_pnl", "38") // 4*(110-100) - 2
	assertNum(t, ex1, "realized_r", "1.9")  // 38 / (5*4)

	storedEntry, err = entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after exit 1: %v", err)
	}
	if storedEntry.RemainingQuantity.String() != "6" || storedEntry.Status != core.EntryStatusPartiallyClosed {
		t.Errorf("entry after exit 1 = remaining:%s status:%s", storedEntry.RemainingQuantity, storedEntry.Status)
	}
	storedExit, err := exitRepo.GetActiveByID(ctx, ex1ID)
	if err != nil {
		t.Fatalf("GetActiveByID exit 1: %v", err)
	}
	if storedExit.Reason != core.ExitReasonTP || storedExit.ReasonSource != core.ReasonSourceInferred ||
		storedExit.Quantity.String() != "4" || storedExit.Price.String() != "110" ||
		storedExit.Commission.String() != "2" || storedExit.RealizedPnL.String() != "38" ||
		storedExit.RealizedR == nil || storedExit.RealizedR.String() != "1.9" {
		t.Errorf("stored exit 1 = reason:%s/%s qty:%s price:%s comm:%s pnl:%s r:%v",
			storedExit.Reason, storedExit.ReasonSource, storedExit.Quantity, storedExit.Price,
			storedExit.Commission, storedExit.RealizedPnL, storedExit.RealizedR)
	}
	if storedExit.ExternalID == nil || *storedExit.ExternalID != "exec-x1" || storedExit.Source != core.SourceLive {
		t.Errorf("stored exit 1 provenance = external_id:%v source:%s", storedExit.ExternalID, storedExit.Source)
	}
	if !storedExit.ExitTime.Equal(tExit1) {
		t.Errorf("stored exit_time = %v, want %v", storedExit.ExitTime, tExit1)
	}

	// Partial exit 2: SL at 95, qty 3, matched by symbol FIFO.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    3,
		"price":       95,
		"executed_at": fmtTime(tExit2),
		"symbol":      "aapl",
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	allocs = asSlice(t, decodeObject(t, rec)["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	ex2 := asMap(t, allocs[0], "allocation[0]")
	assertString(t, ex2, "reason", "SL")
	assertNum(t, ex2, "realized_pnl", "-15")
	assertNum(t, ex2, "realized_r", "-1")
	storedEntry, err = entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after exit 2: %v", err)
	}
	if storedEntry.RemainingQuantity.String() != "3" || storedEntry.Status != core.EntryStatusPartiallyClosed {
		t.Errorf("entry after exit 2 = remaining:%s status:%s", storedEntry.RemainingQuantity, storedEntry.Status)
	}

	// Final exit 3: UNKNOWN (price between levels), qty 3, commission 1.5.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    3,
		"price":       105,
		"executed_at": fmtTime(tExit3),
		"commission":  1.5,
		"entry_id":    entryID,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	allocs = asSlice(t, decodeObject(t, rec)["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	ex3 := asMap(t, allocs[0], "allocation[0]")
	assertString(t, ex3, "reason", "UNKNOWN")
	assertNum(t, ex3, "realized_pnl", "13.5") // 3*(105-100) - 1.5
	assertNum(t, ex3, "realized_r", "0.9")

	// Entry is closed in MySQL with three active exit rows and three CREATE audits.
	storedEntry, err = entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after exit 3: %v", err)
	}
	if storedEntry.Status != core.EntryStatusClosed || !storedEntry.RemainingQuantity.IsZero() {
		t.Errorf("entry after close = remaining:%s status:%s", storedEntry.RemainingQuantity, storedEntry.Status)
	}
	if n := queryInt(t, env.db, "SELECT COUNT(*) FROM exits WHERE tracker_id = ? AND deleted_at IS NULL", trackerID); n != 3 {
		t.Errorf("active exits in DB = %d, want 3", n)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM audit_log WHERE tracker_id = ? AND entity_type = 'exit' AND action = 'CREATE'",
		trackerID); n != 3 {
		t.Errorf("exit CREATE audits in DB = %d, want 3", n)
	}

	// Entry detail: closed, 3 exits, realized totals and trade R.
	rec = env.do(http.MethodGet, "/api/v1/entries/"+entryID, nil)
	assertStatus(t, rec, http.StatusOK)
	detail := decodeObject(t, rec)
	entryObj = asMap(t, detail["entry"], "entry")
	assertString(t, entryObj, "status", "CLOSED")
	assertNum(t, entryObj, "remaining_quantity", "0")
	if exits := asSlice(t, detail["exits"], "exits"); len(exits) != 3 {
		t.Fatalf("exits len = %d, want 3", len(exits))
	}
	assertNum(t, detail, "realized_pnl", "36.5")
	assertNum(t, detail, "realized_r", "0.73")

	// Tracker summary aggregates from MySQL (no tracker_daily rows yet).
	rec = env.do(http.MethodGet, "/api/v1/trackers", nil)
	assertStatus(t, rec, http.StatusOK)
	trackers := asSlice(t, decodeObject(t, rec)["trackers"], "trackers")
	if len(trackers) != 1 {
		t.Fatalf("trackers len = %d, want 1", len(trackers))
	}
	summary := asMap(t, trackers[0], "tracker summary")
	assertString(t, summary, "id", trackerID)
	assertNum(t, summary, "open_lots", "0")
	assertNum(t, summary, "realized_pnl", "36.5")
	assertNull(t, summary, "equity")
	assertBool(t, summary, "recompute_pending", true)
}

// TestIntegrationAcceptanceReasonsAndAudit covers PRD §12 item 2 over HTTP
// against real MySQL: reason inference matrix, manual correction, no-op audit
// suppression, and before/after JSON rows in audit_log.
func TestIntegrationAcceptanceReasonsAndAudit(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()

	trackerID := env.createTracker("reasons")
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "MSFT",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	makeExit := func(qty any, price any, at time.Time, reason, wantReason, wantSource string) string {
		t.Helper()
		body := map[string]any{
			"quantity":    qty,
			"price":       price,
			"executed_at": fmtTime(at),
			"symbol":      "MSFT",
		}
		if reason != "" {
			body["reason"] = reason
		}
		rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", body, withActor("framework"))
		assertStatus(t, rec, http.StatusCreated)
		allocs := asSlice(t, decodeObject(t, rec)["allocations"], "allocations")
		if len(allocs) != 1 {
			t.Fatalf("allocations len = %d, want 1", len(allocs))
		}
		ex := asMap(t, allocs[0], "allocation")
		assertString(t, ex, "reason", wantReason)
		assertString(t, ex, "reason_source", wantSource)
		return assertStringField(t, ex, "id")
	}

	slExitID := makeExit(1, 94, tExit1, "", "SL", "INFERRED")
	tpExitID := makeExit(1, 111, tExit1.Add(time.Minute), "", "TP", "INFERRED")
	unknownExitID := makeExit(1, 102, tExit1.Add(2*time.Minute), "", "UNKNOWN", "INFERRED")
	manualExitID := makeExit(1, 105, tExit1.Add(3*time.Minute), "MANUAL", "MANUAL", "EXPLICIT")

	exitRepo := repositories.NewExitRepo(env.db)
	for _, want := range []struct {
		id, reason, source string
	}{
		{slExitID, "SL", "INFERRED"},
		{tpExitID, "TP", "INFERRED"},
		{unknownExitID, "UNKNOWN", "INFERRED"},
		{manualExitID, "MANUAL", "EXPLICIT"},
	} {
		ex, err := exitRepo.GetActiveByID(ctx, want.id)
		if err != nil {
			t.Fatalf("GetActiveByID exit %s: %v", want.id, err)
		}
		if string(ex.Reason) != want.reason || string(ex.ReasonSource) != want.source {
			t.Errorf("stored exit %s = %s/%s, want %s/%s",
				want.id, ex.Reason, ex.ReasonSource, want.reason, want.source)
		}
	}

	// User corrects UNKNOWN -> TP: reason_source becomes MANUAL, audited.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+unknownExitID, map[string]any{
		"reason": "TP",
		"notes":  "was a take profit",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertString(t, patched, "reason", "TP")
	assertString(t, patched, "reason_source", "MANUAL")
	assertString(t, patched, "notes", "was a take profit")

	corrected, err := exitRepo.GetActiveByID(ctx, unknownExitID)
	if err != nil {
		t.Fatalf("GetActiveByID corrected exit: %v", err)
	}
	if corrected.Reason != core.ExitReasonTP || corrected.ReasonSource != core.ReasonSourceManual ||
		corrected.Notes == nil || *corrected.Notes != "was a take profit" {
		t.Errorf("corrected exit in DB = reason:%s/%s notes:%v",
			corrected.Reason, corrected.ReasonSource, corrected.Notes)
	}

	// Repeating the same reason correction is a no-op: no new audit row in DB.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+unknownExitID, map[string]any{"reason": "TP"}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM audit_log WHERE entity_type = 'exit' AND entity_id = ?", unknownExitID); n != 2 {
		t.Fatalf("audits for corrected exit after no-op patch = %d, want 2", n)
	}

	// Invalid reason is rejected without touching the row.
	rec = env.do(http.MethodPatch, "/api/v1/exits/"+unknownExitID, map[string]any{"reason": "FOO"}, withActor("ui"))
	requireValidationError(t, rec, "reason")
	corrected, err = exitRepo.GetActiveByID(ctx, unknownExitID)
	if err != nil {
		t.Fatalf("GetActiveByID after invalid patch: %v", err)
	}
	if corrected.Reason != core.ExitReasonTP {
		t.Errorf("reason after invalid patch = %s, want TP", corrected.Reason)
	}

	// Audit rows read straight from MySQL: CREATE (framework, before NULL)
	// then UPDATE (ui, before/after JSON snapshots).
	rows, err := env.db.QueryContext(ctx,
		"SELECT action, actor, `before`, `after` FROM audit_log "+
			"WHERE entity_type = 'exit' AND entity_id = ? ORDER BY at ASC, id ASC",
		unknownExitID)
	if err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	type auditRow struct {
		action, actor string
		before, after []byte
	}
	var auditRows []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.action, &r.actor, &r.before, &r.after); err != nil {
			rows.Close()
			t.Fatalf("scan audit row: %v", err)
		}
		auditRows = append(auditRows, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate audit rows: %v", err)
	}
	rows.Close()
	if len(auditRows) != 2 {
		t.Fatalf("audit rows in DB = %d, want 2", len(auditRows))
	}
	if auditRows[0].action != "CREATE" || auditRows[0].actor != "framework" {
		t.Errorf("audit[0] = %s/%s, want CREATE/framework", auditRows[0].action, auditRows[0].actor)
	}
	if len(auditRows[0].before) != 0 {
		t.Errorf("CREATE audit before = %q, want SQL NULL", auditRows[0].before)
	}
	createAfter := decodeRawJSONObject(t, auditRows[0].after, "exit CREATE after")
	assertString(t, createAfter, "reason", "UNKNOWN")
	assertString(t, createAfter, "reason_source", "INFERRED")

	if auditRows[1].action != "UPDATE" || auditRows[1].actor != "ui" {
		t.Errorf("audit[1] = %s/%s, want UPDATE/ui", auditRows[1].action, auditRows[1].actor)
	}
	updateBefore := decodeRawJSONObject(t, auditRows[1].before, "exit UPDATE before")
	updateAfter := decodeRawJSONObject(t, auditRows[1].after, "exit UPDATE after")
	assertString(t, updateBefore, "reason", "UNKNOWN")
	assertString(t, updateBefore, "reason_source", "INFERRED")
	assertString(t, updateAfter, "reason", "TP")
	assertString(t, updateAfter, "reason_source", "MANUAL")
	assertString(t, updateAfter, "notes", "was a take profit")

	// Existing INFERRED reasons are not rewritten by later level edits.
	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{
		"stop_loss":  50,
		"initial_sl": 50,
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	slExit, err := exitRepo.GetActiveByID(ctx, slExitID)
	if err != nil {
		t.Fatalf("GetActiveByID SL exit: %v", err)
	}
	if slExit.Reason != core.ExitReasonSL || slExit.ReasonSource != core.ReasonSourceInferred {
		t.Errorf("SL exit after level edit = %s/%s, want SL/INFERRED", slExit.Reason, slExit.ReasonSource)
	}
	tpExit, err := exitRepo.GetActiveByID(ctx, tpExitID)
	if err != nil {
		t.Fatalf("GetActiveByID TP exit: %v", err)
	}
	if tpExit.Reason != core.ExitReasonTP || tpExit.ReasonSource != core.ReasonSourceInferred {
		t.Errorf("TP exit after level edit = %s/%s, want TP/INFERRED", tpExit.Reason, tpExit.ReasonSource)
	}
	corrected, err = exitRepo.GetActiveByID(ctx, unknownExitID)
	if err != nil {
		t.Fatalf("GetActiveByID corrected exit after level edit: %v", err)
	}
	if corrected.Reason != core.ExitReasonTP || corrected.ReasonSource != core.ReasonSourceManual {
		t.Errorf("corrected exit after level edit = %s/%s, want TP/MANUAL", corrected.Reason, corrected.ReasonSource)
	}
}

// TestIntegrationAcceptanceCashFlowsAndAudit covers cash flow signs, CRUD,
// audit rows in MySQL, and the dirty marker being set for a cash-flow mutation.
func TestIntegrationAcceptanceCashFlowsAndAudit(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()

	trackerID := env.createTracker("cash-ledger")
	clearDirtyFrom(t, env.db, trackerID)
	assertDirtyFromNull(t, env.db, trackerID)

	t1 := tEntryTime
	t2 := tEntryTime.Add(time.Hour)
	t3 := tEntryTime.Add(2 * time.Hour)
	t4 := tEntryTime.Add(3 * time.Hour)
	t5 := tEntryTime.Add(4 * time.Hour)

	cashFlowRepo := repositories.NewCashFlowRepo(env.db)

	// Deposit with external_id.
	depositBody := map[string]any{
		"type":        "DEPOSIT",
		"amount":      "1000",
		"occurred_at": fmtTime(t1),
		"note":        "seed",
		"external_id": "cf-dep-1",
	}
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", depositBody)
	assertStatus(t, rec, http.StatusCreated)
	deposit := decodeObject(t, rec)
	depositID := assertStringField(t, deposit, "id")
	assertString(t, deposit, "type", "DEPOSIT")
	assertNum(t, deposit, "amount", "1000")
	assertBool(t, deposit, "external", true)
	assertDirtyFrom(t, env.db, trackerID, "2026-12-10")

	storedDeposit, err := cashFlowRepo.GetActiveByID(ctx, depositID)
	if err != nil {
		t.Fatalf("GetActiveByID deposit: %v", err)
	}
	if storedDeposit.Type != core.CashFlowDeposit || !storedDeposit.Amount.Equal(mustDec(t, "1000")) ||
		!storedDeposit.OccurredAt.Equal(t1) || storedDeposit.ExternalID == nil ||
		*storedDeposit.ExternalID != "cf-dep-1" || storedDeposit.Symbol != nil {
		t.Errorf("stored deposit = type:%s amount:%s occurred:%v ext:%v symbol:%v",
			storedDeposit.Type, storedDeposit.Amount, storedDeposit.OccurredAt,
			storedDeposit.ExternalID, storedDeposit.Symbol)
	}

	// Replay same external_id -> 200 same id, no duplicate row.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", depositBody)
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "id", depositID)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM cash_flows WHERE tracker_id = ? AND external_id = 'cf-dep-1'", trackerID); n != 1 {
		t.Fatalf("cash flows with cf-dep-1 = %d, want 1", n)
	}

	// Withdrawals accept either sign and store negative.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "WITHDRAWAL", "amount": -200, "occurred_at": fmtTime(t2),
	})
	assertStatus(t, rec, http.StatusCreated)
	w1 := decodeObject(t, rec)
	w1ID := assertStringField(t, w1, "id")
	assertNum(t, w1, "amount", "-200")
	assertBool(t, w1, "external", true)
	w1Stored, err := cashFlowRepo.GetActiveByID(ctx, w1ID)
	if err != nil {
		t.Fatalf("GetActiveByID withdrawal 1: %v", err)
	}
	if !w1Stored.Amount.Equal(mustDec(t, "-200")) {
		t.Errorf("stored withdrawal 1 amount = %s, want -200", w1Stored.Amount)
	}

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "WITHDRAWAL", "amount": 300, "occurred_at": fmtTime(t3),
	})
	assertStatus(t, rec, http.StatusCreated)
	w2 := decodeObject(t, rec)
	w2ID := assertStringField(t, w2, "id")
	assertNum(t, w2, "amount", "-300")

	// Dividend: positive only, symbol normalized, not an external flow.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "DIVIDEND", "amount": 50, "occurred_at": fmtTime(t4), "symbol": "aapl",
	})
	assertStatus(t, rec, http.StatusCreated)
	div := decodeObject(t, rec)
	assertNum(t, div, "amount", "50")
	assertString(t, div, "symbol", "AAPL")
	assertBool(t, div, "external", false)

	// Adjustment may be signed.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
		"type": "ADJUSTMENT", "amount": -10, "occurred_at": fmtTime(t5),
	})
	assertStatus(t, rec, http.StatusCreated)
	adj := decodeObject(t, rec)
	assertNum(t, adj, "amount", "-10")
	assertBool(t, adj, "external", false)

	// List from MySQL: ordered, signed values preserved.
	listed, err := cashFlowRepo.ListByTracker(ctx, trackerID, nil, nil)
	if err != nil {
		t.Fatalf("ListByTracker: %v", err)
	}
	if len(listed) != 5 {
		t.Fatalf("cash flows in DB = %d, want 5", len(listed))
	}
	wantAmounts := []string{"1000", "-200", "-300", "50", "-10"}
	wantTypes := []core.CashFlowType{
		core.CashFlowDeposit, core.CashFlowWithdrawal, core.CashFlowWithdrawal,
		core.CashFlowDividend, core.CashFlowAdjustment,
	}
	for i := range wantAmounts {
		if !listed[i].Amount.Equal(mustDec(t, wantAmounts[i])) {
			t.Errorf("cash flow[%d] amount = %s, want %s", i, listed[i].Amount, wantAmounts[i])
		}
		if listed[i].Type != wantTypes[i] {
			t.Errorf("cash flow[%d] type = %s, want %s", i, listed[i].Type, wantTypes[i])
		}
	}
	if listed[3].Symbol == nil || *listed[3].Symbol != "AAPL" {
		t.Errorf("dividend symbol = %v, want AAPL", listed[3].Symbol)
	}

	// PATCH edits/validates and audits.
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{
		"amount": 250,
		"note":   "fixed",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertNum(t, patched, "amount", "-250")
	assertString(t, patched, "note", "fixed")

	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"type": "DEPOSIT"}, withActor("ui"))
	requireValidationError(t, rec, "amount")
	storedW2, err := cashFlowRepo.GetActiveByID(ctx, w2ID)
	if err != nil {
		t.Fatalf("GetActiveByID withdrawal 2: %v", err)
	}
	if storedW2.Type != core.CashFlowWithdrawal || !storedW2.Amount.Equal(mustDec(t, "-250")) {
		t.Errorf("withdrawal 2 after rejected patch = %s/%s, want WITHDRAWAL/-250", storedW2.Type, storedW2.Amount)
	}

	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"note": nil}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	storedW2, err = cashFlowRepo.GetActiveByID(ctx, w2ID)
	if err != nil {
		t.Fatalf("GetActiveByID withdrawal 2 after note clear: %v", err)
	}
	if storedW2.Note != nil {
		t.Errorf("withdrawal 2 note = %q, want NULL", *storedW2.Note)
	}

	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"bogus": 1}, withActor("ui"))
	requireValidationError(t, rec, "bogus")

	// DELETE soft-deletes in MySQL; active reads/list exclude it.
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+w2ID, nil, withActor("ui"))
	assertStatus(t, rec, http.StatusNoContent)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM cash_flows WHERE id = ? AND deleted_at IS NOT NULL", w2ID); n != 1 {
		t.Fatalf("soft-deleted cash flow rows = %d, want 1", n)
	}
	if _, err := cashFlowRepo.GetActiveByID(ctx, w2ID); !errors.Is(err, repositories.ErrNotFound) {
		t.Errorf("GetActiveByID deleted cash flow error = %v, want ErrNotFound", err)
	}
	deletedW2, err := cashFlowRepo.GetByID(ctx, w2ID)
	if err != nil {
		t.Fatalf("GetByID deleted cash flow: %v", err)
	}
	if deletedW2.DeletedAt == nil {
		t.Error("deleted cash flow deleted_at = NULL")
	}
	rec = env.do(http.MethodGet, "/api/v1/trackers/"+trackerID+"/cash-flows", nil)
	assertStatus(t, rec, http.StatusOK)
	if flows := asSlice(t, decodeObject(t, rec)["cash_flows"], "cash_flows"); len(flows) != 4 {
		t.Fatalf("cash flows after delete = %d, want 4", len(flows))
	}
	rec = env.do(http.MethodPatch, "/api/v1/cash-flows/"+w2ID, map[string]any{"note": "x"}, withActor("ui"))
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+w2ID, nil, withActor("ui"))
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")

	// Audit rows in MySQL for w2ID: CREATE, UPDATE, UPDATE, DELETE.
	rows, err := env.db.QueryContext(ctx,
		"SELECT action, actor, `before`, `after` FROM audit_log "+
			"WHERE entity_type = 'cash_flow' AND entity_id = ? ORDER BY at ASC, id ASC", w2ID)
	if err != nil {
		t.Fatalf("query cash flow audits: %v", err)
	}
	type auditRow struct {
		action, actor string
		before, after []byte
	}
	var audits []auditRow
	for rows.Next() {
		var a auditRow
		if err := rows.Scan(&a.action, &a.actor, &a.before, &a.after); err != nil {
			rows.Close()
			t.Fatalf("scan cash flow audit: %v", err)
		}
		audits = append(audits, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate cash flow audits: %v", err)
	}
	rows.Close()
	if len(audits) != 4 {
		t.Fatalf("cash flow audits = %d, want 4", len(audits))
	}
	wantActions := []string{"CREATE", "UPDATE", "UPDATE", "DELETE"}
	wantActors := []string{"api", "ui", "ui", "ui"}
	for i := range wantActions {
		if audits[i].action != wantActions[i] || audits[i].actor != wantActors[i] {
			t.Errorf("audit[%d] = %s/%s, want %s/%s",
				i, audits[i].action, audits[i].actor, wantActions[i], wantActors[i])
		}
	}
	if len(audits[0].before) != 0 {
		t.Errorf("CREATE before = %q, want NULL", audits[0].before)
	}
	createAfter := decodeRawJSONObject(t, audits[0].after, "cf CREATE after")
	assertString(t, createAfter, "type", "WITHDRAWAL")
	assertNum(t, createAfter, "amount", "-300")
	updateAfter := decodeRawJSONObject(t, audits[1].after, "cf UPDATE after")
	assertNum(t, updateAfter, "amount", "-250")
	assertString(t, updateAfter, "note", "fixed")
	clearAfter := decodeRawJSONObject(t, audits[2].after, "cf note clear after")
	assertNull(t, clearAfter, "note")
	if len(audits[3].after) != 0 {
		t.Errorf("DELETE after = %q, want NULL", audits[3].after)
	}
	deleteBefore := decodeRawJSONObject(t, audits[3].before, "cf DELETE before")
	assertNum(t, deleteBefore, "amount", "-250")

	// Dirty marker earliest date persists across all the cash-flow mutations.
	assertDirtyFrom(t, env.db, trackerID, "2026-12-10")
}

// TestIntegrationAcceptanceIdempotencyRetries covers PRD §12 item 5: retrying
// the same entry/exit/cash-flow via external_id or Idempotency-Key does not
// duplicate rows; mismatches return 409; a failed request releases its key.
func TestIntegrationAcceptanceIdempotencyRetries(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()

	trackerID := env.createTracker("idempotency")

	// --- entry external_id replay ---
	entryBody := map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   90,
		"take_profit": 110,
		"external_id": "ext-entry-1",
	}
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody, withActor("framework"))
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "id", entryID)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND external_id = 'ext-entry-1'", trackerID); n != 1 {
		t.Fatalf("entries with ext-entry-1 = %d, want 1 (no duplicate)", n)
	}

	mismatchEntry := map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    11,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   90,
		"take_profit": 110,
		"external_id": "ext-entry-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", mismatchEntry, withActor("framework"))
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND external_id = 'ext-entry-1'", trackerID); n != 1 {
		t.Fatalf("entries with ext-entry-1 after conflict = %d, want 1", n)
	}

	// --- exit external_id replay (single allocation) ---
	exitBody := map[string]any{
		"quantity":    2,
		"price":       105,
		"executed_at": fmtTime(tExit1),
		"commission":  1,
		"entry_id":    entryID,
		"external_id": "ext-exit-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", exitBody, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	firstCreate := decodeObject(t, rec)
	assertBool(t, firstCreate, "created", true)
	allocs := asSlice(t, firstCreate["allocations"], "allocations")
	if len(allocs) != 1 {
		t.Fatalf("allocations len = %d, want 1", len(allocs))
	}
	exitID := assertStringField(t, asMap(t, allocs[0], "allocation"), "id")

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", exitBody, withActor("framework"))
	assertStatus(t, rec, http.StatusOK)
	replay := decodeObject(t, rec)
	assertBool(t, replay, "created", false)
	replayAllocs := asSlice(t, replay["allocations"], "allocations")
	if len(replayAllocs) != 1 {
		t.Fatalf("replay allocations len = %d, want 1", len(replayAllocs))
	}
	assertString(t, asMap(t, replayAllocs[0], "allocation"), "id", exitID)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE tracker_id = ? AND external_id = 'ext-exit-1' AND deleted_at IS NULL",
		trackerID); n != 1 {
		t.Fatalf("exits with ext-exit-1 = %d, want 1 (no duplicate)", n)
	}

	mismatchExit := map[string]any{
		"quantity":    2,
		"price":       106,
		"executed_at": fmtTime(tExit1),
		"commission":  1,
		"entry_id":    entryID,
		"external_id": "ext-exit-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", mismatchExit, withActor("framework"))
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")

	// --- cash flow external_id replay ---
	cfBody := map[string]any{
		"type":        "DEPOSIT",
		"amount":      500,
		"occurred_at": fmtTime(tEntryTime),
		"external_id": "ext-cf-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", cfBody)
	assertStatus(t, rec, http.StatusCreated)
	cfID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", cfBody)
	assertStatus(t, rec, http.StatusOK)
	assertString(t, decodeObject(t, rec), "id", cfID)
	mismatchCF := map[string]any{
		"type":        "DEPOSIT",
		"amount":      501,
		"occurred_at": fmtTime(tEntryTime),
		"external_id": "ext-cf-1",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", mismatchCF)
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM cash_flows WHERE tracker_id = ? AND external_id = 'ext-cf-1'", trackerID); n != 1 {
		t.Fatalf("cash flows with ext-cf-1 = %d, want 1", n)
	}

	// --- Idempotency-Key replay/conflict through the real router + MySQL ---
	keyEntryBody := map[string]any{
		"symbol":      "TSLA",
		"side":        "LONG",
		"quantity":    3,
		"price":       250,
		"executed_at": fmtTime(tEntryTime),
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", keyEntryBody,
		withActor("framework"), withIdemKey("key-entry-1"))
	assertStatus(t, rec, http.StatusCreated)
	keyEntryID := assertStringField(t, decodeObject(t, rec), "id")

	idemRepo := repositories.NewIdempotencyRepo(env.db)
	storedKey, err := idemRepo.Get(ctx, "key-entry-1")
	if err != nil {
		t.Fatalf("Get stored idempotency key: %v", err)
	}
	if storedKey.Method != http.MethodPost || storedKey.Path != "/api/v1/trackers/"+trackerID+"/entries" ||
		storedKey.StatusCode != http.StatusCreated {
		t.Errorf("stored idempotency record = method:%s path:%s status:%d",
			storedKey.Method, storedKey.Path, storedKey.StatusCode)
	}
	if len(storedKey.ResponseBody) == 0 {
		t.Fatal("stored idempotency response_body is empty")
	}
	storedBody := decodeRawJSONObject(t, storedKey.ResponseBody, "idempotency response_body")
	assertString(t, storedBody, "id", keyEntryID)
	if storedKey.CreatedAt.IsZero() || storedKey.CreatedAt.Location() != time.UTC {
		t.Errorf("stored idempotency created_at = %v, want non-zero UTC", storedKey.CreatedAt)
	}

	// Middleware replays the stored status code and body (201 from the create).
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", keyEntryBody,
		withActor("framework"), withIdemKey("key-entry-1"))
	assertStatus(t, rec, http.StatusCreated)
	assertString(t, decodeObject(t, rec), "id", keyEntryID)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND symbol = 'TSLA'", trackerID); n != 1 {
		t.Fatalf("TSLA entries = %d, want 1 (Idempotency-Key replay must not duplicate)", n)
	}

	// Reusing the key with a different body is a conflict.
	changedBody := map[string]any{
		"symbol":      "TSLA",
		"side":        "LONG",
		"quantity":    4,
		"price":       250,
		"executed_at": fmtTime(tEntryTime),
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", changedBody,
		withActor("framework"), withIdemKey("key-entry-1"))
	conflict := requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")
	conflictDetails := requireDetails(t, conflict)
	assertString(t, conflictDetails, "key", "key-entry-1")
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND symbol = 'TSLA'", trackerID); n != 1 {
		t.Fatalf("TSLA entries after conflict = %d, want 1", n)
	}

	// PUT tracker replay through Idempotency-Key too.
	putBody := trackerUpsertBody("backtest", "Replay Tracker")
	rec = env.do(http.MethodPut, "/api/v1/trackers/replay-tracker", putBody, withIdemKey("key-tracker-1"))
	assertStatus(t, rec, http.StatusCreated)
	putID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPut, "/api/v1/trackers/replay-tracker", putBody, withIdemKey("key-tracker-1"))
	assertStatus(t, rec, http.StatusCreated)
	assertString(t, decodeObject(t, rec), "id", putID)

	// A failed (400) request releases its reservation in MySQL, so the key can
	// be retried; the ownership-token DATETIME(3) comparison must round-trip.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries",
		map[string]any{"symbol": "AMD"}, withIdemKey("key-retry-1"))
	requireValidationError(t, rec, "side")
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM idempotency_keys WHERE `key` = 'key-retry-1'"); n != 0 {
		t.Fatalf("idempotency_keys rows after 400 = %d, want 0 (released)", n)
	}
	retryBody := map[string]any{
		"symbol":      "AMD",
		"side":        "LONG",
		"quantity":    1,
		"price":       150,
		"executed_at": fmtTime(tEntryTime),
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", retryBody, withIdemKey("key-retry-1"))
	assertStatus(t, rec, http.StatusCreated)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM idempotency_keys WHERE `key` = 'key-retry-1' AND status_code = 201"); n != 1 {
		t.Fatalf("completed idempotency_keys rows for key-retry-1 = %d, want 1", n)
	}

	// Same key on a different path conflicts with the stored record.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows",
		map[string]any{"type": "DEPOSIT", "amount": 1, "occurred_at": fmtTime(tEntryTime)},
		withIdemKey("key-entry-1"))
	requireErrorEnvelope(t, rec, http.StatusConflict, "idempotency_conflict")
}

// TestIntegrationAcceptanceSoftDeletesAndDeletedExternalIDs covers soft delete
// semantics persisted in MySQL and the 409 external_id_deleted conflicts for
// entries, exits and cash flows.
func TestIntegrationAcceptanceSoftDeletesAndDeletedExternalIDs(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()

	trackerID := env.createTracker("soft-deletes")

	// Entry soft delete + deleted external_id 409.
	entryBody := map[string]any{
		"symbol":      "MSFT",
		"side":        "LONG",
		"quantity":    1,
		"price":       200,
		"executed_at": fmtTime(tEntryTime),
		"external_id": "ext-entry-del",
	}
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody)
	assertStatus(t, rec, http.StatusCreated)
	delEntryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+delEntryID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE id = ? AND deleted_at IS NOT NULL", delEntryID); n != 1 {
		t.Fatalf("soft-deleted entry rows = %d, want 1", n)
	}
	rec = env.do(http.MethodGet, "/api/v1/entries/"+delEntryID, nil)
	requireErrorEnvelope(t, rec, http.StatusNotFound, "not_found")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", entryBody)
	errEnv := requireErrorEnvelope(t, rec, http.StatusConflict, "external_id_deleted")
	if errEnv["message"] != "external_id belongs to a deleted record" {
		t.Fatalf("message = %v, want external_id belongs to a deleted record", errEnv["message"])
	}
	details := requireDetails(t, errEnv)
	assertString(t, details, "entity", "entry")
	assertString(t, details, "external_id", "ext-entry-del")
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND external_id = 'ext-entry-del'", trackerID); n != 1 {
		t.Fatalf("entries with deleted external_id = %d, want 1 (no resurrect/duplicate)", n)
	}

	// Entry that will carry an exit.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "MSFT",
		"side":        "LONG",
		"quantity":    5,
		"price":       200,
		"executed_at": fmtTime(tEntryTime),
	})
	assertStatus(t, rec, http.StatusCreated)
	secondEntryID := assertStringField(t, decodeObject(t, rec), "id")

	// Exit soft delete + external_id 409; remaining quantity restored in MySQL.
	delExitBody := map[string]any{
		"quantity":    1,
		"price":       210,
		"executed_at": fmtTime(tExit1),
		"entry_id":    secondEntryID,
		"external_id": "ext-exit-del",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", delExitBody)
	assertStatus(t, rec, http.StatusCreated)
	delExitID := assertStringField(t,
		asMap(t, asSlice(t, decodeObject(t, rec)["allocations"], "allocations")[0], "allocation"), "id")
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+delExitID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE id = ? AND deleted_at IS NOT NULL", delExitID); n != 1 {
		t.Fatalf("soft-deleted exit rows = %d, want 1", n)
	}
	entryRepo := repositories.NewEntryRepo(env.db)
	restored, err := entryRepo.GetActiveByID(ctx, secondEntryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after exit delete: %v", err)
	}
	if restored.RemainingQuantity.String() != "5" || restored.Status != core.EntryStatusOpen {
		t.Errorf("entry after exit delete = remaining:%s status:%s, want 5/OPEN",
			restored.RemainingQuantity, restored.Status)
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", delExitBody)
	errEnv = requireErrorEnvelope(t, rec, http.StatusConflict, "external_id_deleted")
	details = requireDetails(t, errEnv)
	assertString(t, details, "entity", "exit")
	assertString(t, details, "external_id", "ext-exit-del")
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE tracker_id = ? AND external_id = 'ext-exit-del'", trackerID); n != 1 {
		t.Fatalf("exits with deleted external_id = %d, want 1", n)
	}

	// Cash flow soft delete + external_id 409.
	delCFBody := map[string]any{
		"type":        "DEPOSIT",
		"amount":      99,
		"occurred_at": fmtTime(tEntryTime),
		"external_id": "ext-cf-del",
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", delCFBody)
	assertStatus(t, rec, http.StatusCreated)
	delCFID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodDelete, "/api/v1/cash-flows/"+delCFID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM cash_flows WHERE id = ? AND deleted_at IS NOT NULL", delCFID); n != 1 {
		t.Fatalf("soft-deleted cash flow rows = %d, want 1", n)
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", delCFBody)
	errEnv = requireErrorEnvelope(t, rec, http.StatusConflict, "external_id_deleted")
	details = requireDetails(t, errEnv)
	assertString(t, details, "entity", "cash_flow")
	assertString(t, details, "external_id", "ext-cf-del")
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM cash_flows WHERE tracker_id = ? AND external_id = 'ext-cf-del'", trackerID); n != 1 {
		t.Fatalf("cash flows with deleted external_id = %d, want 1", n)
	}

	// Entry with an active exit cannot be deleted; after deleting the exit it can.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "NVDA",
		"side":        "LONG",
		"quantity":    2,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
	})
	assertStatus(t, rec, http.StatusCreated)
	thirdEntryID := assertStringField(t, decodeObject(t, rec), "id")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    1,
		"price":       110,
		"executed_at": fmtTime(tExit2),
		"entry_id":    thirdEntryID,
	})
	assertStatus(t, rec, http.StatusCreated)
	thirdExitID := assertStringField(t,
		asMap(t, asSlice(t, decodeObject(t, rec)["allocations"], "allocations")[0], "allocation"), "id")
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+thirdEntryID, nil)
	envMap := requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "entry_has_exits")
	assertString(t, requireDetails(t, envMap), "entry_id", thirdEntryID)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE id = ? AND deleted_at IS NULL", thirdEntryID); n != 1 {
		t.Fatalf("entry rows after rejected delete = %d, want 1 active", n)
	}
	rec = env.do(http.MethodDelete, "/api/v1/exits/"+thirdExitID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	restored, err = entryRepo.GetActiveByID(ctx, thirdEntryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after exit delete: %v", err)
	}
	if restored.RemainingQuantity.String() != "2" || restored.Status != core.EntryStatusOpen {
		t.Errorf("entry after exit delete = remaining:%s status:%s, want 2/OPEN",
			restored.RemainingQuantity, restored.Status)
	}
	rec = env.do(http.MethodDelete, "/api/v1/entries/"+thirdEntryID, nil)
	assertStatus(t, rec, http.StatusNoContent)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE id = ? AND deleted_at IS NOT NULL", thirdEntryID); n != 1 {
		t.Fatalf("soft-deleted third entry rows = %d, want 1", n)
	}
}

// TestIntegrationAcceptanceOverCloseRollback verifies an over-close returns
// 422 and rolls back the entire MySQL transaction with no partial allocation,
// exit row or audit row.
func TestIntegrationAcceptanceOverCloseRollback(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()

	trackerID := env.createTracker("overclose")
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    5,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   90,
		"take_profit": 110,
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    6,
		"price":       100,
		"executed_at": fmtTime(tExit1),
		"symbol":      "AAPL",
	}, withActor("framework"))
	errEnv := requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "over_closing")
	if errEnv["message"] != "over-closing: requested 6, available 5" {
		t.Fatalf("message = %v, want over-closing: requested 6, available 5", errEnv["message"])
	}
	details := requireDetails(t, errEnv)
	assertString(t, details, "requested_quantity", "6")
	assertString(t, details, "available_quantity", "5")
	entries := asSlice(t, details["entries"], "details.entries")
	if len(entries) != 1 {
		t.Fatalf("details.entries len = %d, want 1", len(entries))
	}
	offender := asMap(t, entries[0], "details.entries[0]")
	assertString(t, offender, "id", entryID)
	assertNum(t, offender, "remaining_quantity", "5")
	assertString(t, offender, "status", "OPEN")

	// Rolled back in MySQL: no exits, no exit audits, entry untouched.
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE tracker_id = ?", trackerID); n != 0 {
		t.Fatalf("exits after over-close = %d, want 0", n)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM audit_log WHERE tracker_id = ? AND entity_type = 'exit'", trackerID); n != 0 {
		t.Fatalf("exit audits after over-close = %d, want 0", n)
	}
	entryRepo := repositories.NewEntryRepo(env.db)
	entry, err := entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after over-close: %v", err)
	}
	if entry.RemainingQuantity.String() != "5" || entry.Status != core.EntryStatusOpen {
		t.Errorf("entry after over-close = remaining:%s status:%s, want 5/OPEN",
			entry.RemainingQuantity, entry.Status)
	}

	// Close the entry exactly, then another exit has 0 available.
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    5,
		"price":       100,
		"executed_at": fmtTime(tExit1),
		"symbol":      "AAPL",
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE tracker_id = ? AND deleted_at IS NULL", trackerID); n != 1 {
		t.Fatalf("exits after closing = %d, want 1", n)
	}
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
		"quantity":    1,
		"price":       100,
		"executed_at": fmtTime(tExit2),
		"symbol":      "AAPL",
	}, withActor("framework"))
	errEnv = requireErrorEnvelope(t, rec, http.StatusUnprocessableEntity, "over_closing")
	details = requireDetails(t, errEnv)
	assertString(t, details, "available_quantity", "0")
	if list, ok := details["entries"].([]any); !ok || len(list) != 0 {
		t.Fatalf("details.entries = %#v, want []", details["entries"])
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE tracker_id = ? AND deleted_at IS NULL", trackerID); n != 1 {
		t.Fatalf("exits after rejected closed-entry exit = %d, want 1", n)
	}
}

// TestIntegrationEntryPatchHistoryAndAuditJSON verifies the initial-level
// correction rule, entry_sl_tp_history rows, and before/after audit JSON
// snapshots persisted in real MySQL.
func TestIntegrationEntryPatchHistoryAndAuditJSON(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()

	trackerID := env.createTracker("entry-patch")
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
		"stop_loss":   95,
		"take_profit": 110,
		"external_id": "entry-patch-ext",
	}, withActor("ui"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"stop_loss": 97}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched := decodeObject(t, rec)
	assertNum(t, patched, "current_sl", "97")
	assertNum(t, patched, "initial_sl", "95")

	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"initial_sl": 94}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNum(t, patched, "initial_sl", "94")
	assertNum(t, patched, "current_sl", "97")

	rec = env.do(http.MethodPatch, "/api/v1/entries/"+entryID, map[string]any{"initial_tp": 112}, withActor("ui"))
	assertStatus(t, rec, http.StatusOK)
	patched = decodeObject(t, rec)
	assertNum(t, patched, "initial_tp", "112")
	assertNum(t, patched, "current_tp", "112")

	// entry_sl_tp_history rows in MySQL, ordered by (changed_at, id).
	entryRepo := repositories.NewEntryRepo(env.db)
	hist, err := entryRepo.ListHistoryByEntry(ctx, entryID)
	if err != nil {
		t.Fatalf("ListHistoryByEntry: %v", err)
	}
	if len(hist) != 4 {
		t.Fatalf("history rows = %d, want 4", len(hist))
	}
	type wantHistory struct {
		field, oldPrice, newPrice string
	}
	wantHist := []wantHistory{
		{"SL", "95", "97"},   // current SL 95 -> 97
		{"SL", "95", "94"},   // initial SL 95 -> 94
		{"TP", "110", "112"}, // initial TP 110 -> 112
		{"TP", "110", "112"}, // current TP 110 -> 112 (moved with initial)
	}
	for i, want := range wantHist {
		h := hist[i]
		if string(h.Field) != want.field || h.Source != core.SLTPHistorySourceUser {
			t.Errorf("history[%d] field/source = %s/%s, want %s/user", i, h.Field, h.Source, want.field)
		}
		if h.OldPrice == nil || h.OldPrice.String() != want.oldPrice ||
			h.NewPrice == nil || h.NewPrice.String() != want.newPrice {
			t.Errorf("history[%d] old/new = %v/%v, want %s/%s",
				i, h.OldPrice, h.NewPrice, want.oldPrice, want.newPrice)
		}
		if !h.ChangedAt.Equal(tNow) {
			t.Errorf("history[%d] changed_at = %v, want %v", i, h.ChangedAt, tNow)
		}
	}

	// Audit JSON snapshots in MySQL: CREATE then three UPDATEs.
	rows, err := env.db.QueryContext(ctx,
		"SELECT action, actor, `before`, `after` FROM audit_log "+
			"WHERE entity_type = 'entry' AND entity_id = ? ORDER BY at ASC, id ASC", entryID)
	if err != nil {
		t.Fatalf("query entry audit_log: %v", err)
	}
	type auditRow struct {
		action, actor string
		before, after []byte
	}
	var audits []auditRow
	for rows.Next() {
		var a auditRow
		if err := rows.Scan(&a.action, &a.actor, &a.before, &a.after); err != nil {
			rows.Close()
			t.Fatalf("scan entry audit row: %v", err)
		}
		audits = append(audits, a)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate entry audit rows: %v", err)
	}
	rows.Close()
	if len(audits) != 4 {
		t.Fatalf("entry audit rows = %d, want 4", len(audits))
	}
	if audits[0].action != "CREATE" || audits[0].actor != "ui" || len(audits[0].before) != 0 {
		t.Errorf("audit[0] = %s/%s before=%q, want CREATE/ui with NULL before",
			audits[0].action, audits[0].actor, audits[0].before)
	}
	createAfter := decodeRawJSONObject(t, audits[0].after, "entry CREATE after")
	assertString(t, createAfter, "id", entryID)
	assertNum(t, createAfter, "current_sl", "95")
	assertNum(t, createAfter, "initial_sl", "95")
	assertNum(t, createAfter, "current_tp", "110")

	// Update 1: stop_loss 95 -> 97.
	if audits[1].action != "UPDATE" || audits[1].actor != "ui" {
		t.Errorf("audit[1] = %s/%s, want UPDATE/ui", audits[1].action, audits[1].actor)
	}
	u1Before := decodeRawJSONObject(t, audits[1].before, "entry UPDATE#1 before")
	u1After := decodeRawJSONObject(t, audits[1].after, "entry UPDATE#1 after")
	assertNum(t, u1Before, "current_sl", "95")
	assertNum(t, u1Before, "initial_sl", "95")
	assertNum(t, u1After, "current_sl", "97")
	assertNum(t, u1After, "initial_sl", "95")

	// Update 2: initial_sl 95 -> 94, current_sl stays 97.
	u2Before := decodeRawJSONObject(t, audits[2].before, "entry UPDATE#2 before")
	u2After := decodeRawJSONObject(t, audits[2].after, "entry UPDATE#2 after")
	assertNum(t, u2Before, "initial_sl", "95")
	assertNum(t, u2Before, "current_sl", "97")
	assertNum(t, u2After, "initial_sl", "94")
	assertNum(t, u2After, "current_sl", "97")

	// Update 3: initial_tp 110 -> 112 moves untouched current_tp too.
	u3Before := decodeRawJSONObject(t, audits[3].before, "entry UPDATE#3 before")
	u3After := decodeRawJSONObject(t, audits[3].after, "entry UPDATE#3 after")
	assertNum(t, u3Before, "initial_tp", "110")
	assertNum(t, u3Before, "current_tp", "110")
	assertNum(t, u3After, "initial_tp", "112")
	assertNum(t, u3After, "current_tp", "112")
}

// TestIntegrationConcurrentExitsSerialize verifies SELECT ... FOR UPDATE
// serializes concurrent exit POSTs against the same tracker/lot: together they
// would over-close, so one succeeds and the other gets 422; accepted quantity
// never exceeds available and remaining_quantity never goes negative.
func TestIntegrationConcurrentExitsSerialize(t *testing.T) {
	env := newMySQLEnv(t)
	ctx := context.Background()
	entryRepo := repositories.NewEntryRepo(env.db)

	// --- pair of concurrent exits (qty 6 + 6 against a lot of 10) ---
	trackerID := env.createTracker("concurrent-pair")
	rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
		"symbol":      "AAPL",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	entryID := assertStringField(t, decodeObject(t, rec), "id")

	type result struct {
		rec *httptest.ResponseRecorder
		err error
	}
	results := make([]result, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			rec, err := env.doNoFatal(http.MethodPost, "/api/v1/trackers/"+trackerID+"/exits", map[string]any{
				"quantity":    6,
				"price":       110,
				"executed_at": fmtTime(tExit2),
				"symbol":      "AAPL",
			}, withActor("framework"))
			results[i] = result{rec: rec, err: err}
		}(i)
	}
	close(start)
	wg.Wait()

	created, overClosed := 0, 0
	for i, res := range results {
		if res.err != nil {
			t.Fatalf("concurrent request %d: %v", i, res.err)
		}
		switch res.rec.Code {
		case http.StatusCreated:
			created++
			body := decodeObject(t, res.rec)
			allocs := asSlice(t, body["allocations"], "allocations")
			if len(allocs) != 1 {
				t.Fatalf("request %d allocations len = %d, want 1", i, len(allocs))
			}
			assertNum(t, asMap(t, allocs[0], "allocation"), "quantity", "6")
		case http.StatusUnprocessableEntity:
			overClosed++
			errEnv := requireErrorEnvelope(t, res.rec, http.StatusUnprocessableEntity, "over_closing")
			details := requireDetails(t, errEnv)
			assertString(t, details, "requested_quantity", "6")
			assertString(t, details, "available_quantity", "4")
		default:
			t.Fatalf("request %d unexpected status %d: %s", i, res.rec.Code, res.rec.Body.String())
		}
	}
	if created != 1 || overClosed != 1 {
		t.Fatalf("concurrent exits = %d created, %d over-closed; want 1 and 1", created, overClosed)
	}

	entry, err := entryRepo.GetActiveByID(ctx, entryID)
	if err != nil {
		t.Fatalf("GetActiveByID entry after concurrent exits: %v", err)
	}
	if entry.RemainingQuantity.String() != "4" || entry.Status != core.EntryStatusPartiallyClosed {
		t.Errorf("entry after concurrent exits = remaining:%s status:%s, want 4/PARTIALLY_CLOSED",
			entry.RemainingQuantity, entry.Status)
	}
	if entry.RemainingQuantity.IsNegative() {
		t.Errorf("remaining_quantity went negative: %s", entry.RemainingQuantity)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE tracker_id = ? AND deleted_at IS NULL", trackerID); n != 1 {
		t.Errorf("active exits after concurrent pair = %d, want 1", n)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM audit_log WHERE tracker_id = ? AND entity_type = 'exit' AND action = 'CREATE'",
		trackerID); n != 1 {
		t.Errorf("exit CREATE audits after concurrent pair = %d, want 1", n)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND remaining_quantity < 0", trackerID); n != 0 {
		t.Errorf("entries with negative remaining_quantity = %d, want 0", n)
	}

	// --- four concurrent exits of qty 3 against a lot of 10: exactly 3 win ---
	fanoutTrackerID := env.createTracker("concurrent-fanout")
	rec = env.do(http.MethodPost, "/api/v1/trackers/"+fanoutTrackerID+"/entries", map[string]any{
		"symbol":      "MSFT",
		"side":        "LONG",
		"quantity":    10,
		"price":       100,
		"executed_at": fmtTime(tEntryTime),
	}, withActor("framework"))
	assertStatus(t, rec, http.StatusCreated)
	fanoutEntryID := assertStringField(t, decodeObject(t, rec), "id")

	fanResults := make([]result, 4)
	fanStart := make(chan struct{})
	var fanWG sync.WaitGroup
	for i := range fanResults {
		fanWG.Add(1)
		go func(i int) {
			defer fanWG.Done()
			<-fanStart
			rec, err := env.doNoFatal(http.MethodPost, "/api/v1/trackers/"+fanoutTrackerID+"/exits", map[string]any{
				"quantity":    3,
				"price":       105,
				"executed_at": fmtTime(tExit2),
				"symbol":      "MSFT",
			}, withActor("framework"))
			fanResults[i] = result{rec: rec, err: err}
		}(i)
	}
	close(fanStart)
	fanWG.Wait()

	created, overClosed = 0, 0
	for i, res := range fanResults {
		if res.err != nil {
			t.Fatalf("fanout request %d: %v", i, res.err)
		}
		switch res.rec.Code {
		case http.StatusCreated:
			created++
		case http.StatusUnprocessableEntity:
			overClosed++
			errEnv := requireErrorEnvelope(t, res.rec, http.StatusUnprocessableEntity, "over_closing")
			details := requireDetails(t, errEnv)
			assertString(t, details, "requested_quantity", "3")
			assertString(t, details, "available_quantity", "1")
		default:
			t.Fatalf("fanout request %d unexpected status %d: %s", i, res.rec.Code, res.rec.Body.String())
		}
	}
	if created != 3 || overClosed != 1 {
		t.Fatalf("fanout exits = %d created, %d over-closed; want 3 and 1", created, overClosed)
	}
	fanEntry, err := entryRepo.GetActiveByID(ctx, fanoutEntryID)
	if err != nil {
		t.Fatalf("GetActiveByID fanout entry: %v", err)
	}
	if fanEntry.RemainingQuantity.String() != "1" || fanEntry.Status != core.EntryStatusPartiallyClosed {
		t.Errorf("fanout entry = remaining:%s status:%s, want 1/PARTIALLY_CLOSED",
			fanEntry.RemainingQuantity, fanEntry.Status)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM exits WHERE tracker_id = ? AND deleted_at IS NULL", fanoutTrackerID); n != 3 {
		t.Errorf("fanout active exits = %d, want 3", n)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM audit_log WHERE tracker_id = ? AND entity_type = 'exit' AND action = 'CREATE'",
		fanoutTrackerID); n != 3 {
		t.Errorf("fanout exit CREATE audits = %d, want 3", n)
	}
	if n := queryInt(t, env.db,
		"SELECT COUNT(*) FROM entries WHERE tracker_id = ? AND remaining_quantity < 0", fanoutTrackerID); n != 0 {
		t.Errorf("fanout entries with negative remaining_quantity = %d, want 0", n)
	}
}

// TestIntegrationDirtyMarkerLeastAndCrashRecovery verifies the crash-safe
// dirty marker: LEAST(COALESCE(current, date), date) picks the earliest date
// across mutations, persists across a reopen, and stays set regardless of
// whether the post-commit valuation trigger returns nil or an error. In M1
// there is no startup recompute/backfill yet (M2-04), so a reopened database
// still shows the marker waiting for valuation.
func TestIntegrationDirtyMarkerLeastAndCrashRecovery(t *testing.T) {
	t.Run("least_and_restart", func(t *testing.T) {
		env := newMySQLEnv(t)

		trackerID := env.createTracker("dirty-least")
		// Tracker creation starts the dirty range at started_at's NY date.
		assertDirtyFrom(t, env.db, trackerID, "2026-12-01")
		clearDirtyFrom(t, env.db, trackerID)
		assertDirtyFromNull(t, env.db, trackerID)

		// Entry on 2026-12-10 sets the marker.
		rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
			"symbol":      "AAPL",
			"side":        "LONG",
			"quantity":    1,
			"price":       100,
			"executed_at": fmtTime(tEntryTime),
		}, withActor("framework"))
		assertStatus(t, rec, http.StatusCreated)
		assertDirtyFrom(t, env.db, trackerID, "2026-12-10")

		// An earlier cash flow (2026-12-08) moves the marker back via LEAST.
		dec8 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
		rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
			"type": "DEPOSIT", "amount": 100, "occurred_at": fmtTime(dec8),
		})
		assertStatus(t, rec, http.StatusCreated)
		assertDirtyFrom(t, env.db, trackerID, "2026-12-08")

		// A later entry (2026-12-12) does not move the marker forward.
		dec12 := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
		rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
			"symbol":      "AAPL",
			"side":        "LONG",
			"quantity":    1,
			"price":       101,
			"executed_at": fmtTime(dec12),
		}, withActor("framework"))
		assertStatus(t, rec, http.StatusCreated)
		assertDirtyFrom(t, env.db, trackerID, "2026-12-08")

		// An even earlier cash flow (2026-12-05) moves the marker to the earliest.
		dec5 := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
		rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
			"type": "DEPOSIT", "amount": 50, "occurred_at": fmtTime(dec5),
		})
		assertStatus(t, rec, http.StatusCreated)
		assertDirtyFrom(t, env.db, trackerID, "2026-12-05")

		// Simulated process restart: a fresh database.Open + pool sees the
		// persisted marker. M1 has no startup recompute/backfill yet, so the
		// marker remains and no tracker_daily rows exist for M2-04 to rebuild.
		restarted, err := database.Open(context.Background(), env.settings)
		if err != nil {
			t.Fatalf("restart database.Open: %v", err)
		}
		defer restarted.Close()
		assertDirtyFrom(t, restarted, trackerID, "2026-12-05")
		if n := queryInt(t, restarted,
			"SELECT COUNT(*) FROM tracker_daily WHERE tracker_id = ?", trackerID); n != 0 {
			t.Errorf("tracker_daily rows after restart in M1 = %d, want 0", n)
		}
	})

	t.Run("trigger_failure_and_nil_leave_marker", func(t *testing.T) {
		var calls int32
		var fail atomic.Bool
		fail.Store(true)
		trigger := services.ValuationTriggerFunc(func(_ context.Context, _ string) error {
			atomic.AddInt32(&calls, 1)
			if fail.Load() {
				return errors.New("valuation unavailable")
			}
			return nil
		})
		env := newMySQLEnv(t, withMySQLTrigger(trigger))

		trackerID := env.createTracker("dirty-trigger")
		if got := atomic.LoadInt32(&calls); got != 1 {
			t.Fatalf("trigger calls after tracker create = %d, want 1", got)
		}
		// Tracker create committed; trigger failed; marker is still set in MySQL.
		assertDirtyFrom(t, env.db, trackerID, "2026-12-01")
		clearDirtyFrom(t, env.db, trackerID)

		// Mutation whose post-commit trigger returns an error: the write
		// succeeds and the dirty marker remains for retry/startup backfill.
		rec := env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/entries", map[string]any{
			"symbol":      "AAPL",
			"side":        "LONG",
			"quantity":    1,
			"price":       100,
			"executed_at": fmtTime(tEntryTime),
		}, withActor("framework"))
		assertStatus(t, rec, http.StatusCreated)
		if got := atomic.LoadInt32(&calls); got != 2 {
			t.Fatalf("trigger calls after entry create = %d, want 2", got)
		}
		assertDirtyFrom(t, env.db, trackerID, "2026-12-10")

		// Mutation whose post-commit trigger returns nil: in M1 the trigger is
		// still a stub (M2-04's Recompute clears the marker in its own tx), so
		// the marker remains set and moves earlier via LEAST.
		fail.Store(false)
		dec8 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
		rec = env.do(http.MethodPost, "/api/v1/trackers/"+trackerID+"/cash-flows", map[string]any{
			"type": "DEPOSIT", "amount": 100, "occurred_at": fmtTime(dec8),
		})
		assertStatus(t, rec, http.StatusCreated)
		if got := atomic.LoadInt32(&calls); got != 3 {
			t.Fatalf("trigger calls after cash flow create = %d, want 3", got)
		}
		assertDirtyFrom(t, env.db, trackerID, "2026-12-08")
	})
}
