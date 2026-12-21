package repositories

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// These tests align the repository SQL constants with 001_initial_schema.sql
// without needing a live MySQL server. They catch column typos and missing
// soft-delete/audit columns at `go test` time; M1-12 exercises the SQL against
// a real MySQL instance.

var createTableRE = regexp.MustCompile(`(?ms)^CREATE TABLE IF NOT EXISTS (\w+) \((.*?)^\) ENGINE=`)

func loadSchemaColumns(t *testing.T) map[string]map[string]bool {
	t.Helper()
	raw, err := os.ReadFile("../migrations/001_initial_schema.sql")
	if err != nil {
		t.Fatalf("read schema: %v", err)
	}
	tables := make(map[string]map[string]bool)
	for _, m := range createTableRE.FindAllStringSubmatch(string(raw), -1) {
		table := m[1]
		cols := make(map[string]bool)
		for _, line := range strings.Split(m[2], "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "--") {
				continue
			}
			upper := strings.ToUpper(line)
			if strings.HasPrefix(upper, "PRIMARY KEY") ||
				strings.HasPrefix(upper, "UNIQUE KEY") ||
				strings.HasPrefix(upper, "KEY ") ||
				strings.HasPrefix(upper, "CONSTRAINT ") {
				continue
			}
			field := strings.Fields(line)[0]
			cols[strings.ToLower(strings.Trim(field, "`"))] = true
		}
		tables[table] = cols
	}
	return tables
}

func parseColumnList(list string) []string {
	var cols []string
	for _, c := range strings.Split(list, ",") {
		c = strings.TrimSpace(c)
		c = strings.Trim(c, "`")
		if c != "" {
			cols = append(cols, strings.ToLower(c))
		}
	}
	return cols
}

func assertColumnsExist(t *testing.T, schema map[string]map[string]bool, table, context string, cols []string) {
	t.Helper()
	tableCols, ok := schema[table]
	if !ok {
		t.Errorf("%s: unknown table %q", context, table)
		return
	}
	for _, col := range cols {
		if !tableCols[col] {
			t.Errorf("%s: column %q does not exist on table %q", context, col, table)
		}
	}
}

func TestSchemaColumnListsMatchSchema(t *testing.T) {
	schema := loadSchemaColumns(t)
	if len(schema) == 0 {
		t.Fatal("parsed no tables from 001_initial_schema.sql")
	}
	for _, table := range []string{
		"trackers", "entries", "entry_sl_tp_history", "exits", "cash_flows",
		"audit_log", "daily_closes", "tracker_daily", "market_days", "idempotency_keys",
	} {
		if _, ok := schema[table]; !ok {
			t.Errorf("schema is missing table %q", table)
		}
	}

	lists := []struct {
		table string
		name  string
		cols  string
	}{
		{"trackers", "trackerColumns", trackerColumns},
		{"entries", "entryColumns", entryColumns},
		{"entry_sl_tp_history", "entryHistoryColumns", entryHistoryColumns},
		{"exits", "exitColumns", exitColumns},
		{"cash_flows", "cashFlowColumns", cashFlowColumns},
		{"audit_log", "auditColumns", auditColumns},
		{"tracker_daily", "dailyColumns", dailyColumns},
		{"daily_closes", "dailyCloseColumns", dailyCloseColumns},
		{"market_days", "marketDayColumns", marketDayColumns},
		{"idempotency_keys", "idempotencyColumns", idempotencyColumns},
	}
	for _, l := range lists {
		assertColumnsExist(t, schema, l.table, l.name, parseColumnList(l.cols))
	}
}

func TestStaticSQLInsertAndUpdateColumnsMatchSchema(t *testing.T) {
	schema := loadSchemaColumns(t)

	inserts := map[string]string{
		"upsertTrackerSQL":      upsertTrackerSQL,
		"insertEntrySQL":        insertEntrySQL,
		"insertEntryHistorySQL": insertEntryHistorySQL,
		"insertExitSQL":         insertExitSQL,
		"insertCashFlowSQL":     insertCashFlowSQL,
		"insertAuditSQL":        insertAuditSQL,
		"insertIdempotencySQL":  insertIdempotencySQL,
		"reserveIdempotencySQL": reserveIdempotencySQL,
	}
	insertRE := regexp.MustCompile(`(?s)^INSERT INTO (\w+) \(([^)]*)\) VALUES`)
	for name, sqlText := range inserts {
		m := insertRE.FindStringSubmatch(sqlText)
		if m == nil {
			t.Errorf("%s: could not parse INSERT column list: %s", name, sqlText)
			continue
		}
		assertColumnsExist(t, schema, m[1], name, parseColumnList(m[2]))
	}

	updates := map[string]string{
		"updateTrackerUserSQL":    updateTrackerUserSQL,
		"setDirtyFromSQL":         setDirtyFromSQL,
		"clearDirtyFromSQL":       clearDirtyFromSQL,
		"updateEntrySQL":          updateEntrySQL,
		"updateEntryRemainingSQL": updateEntryRemainingSQL,
		"softDeleteEntrySQL":      softDeleteEntrySQL,
		"updateExitSQL":           updateExitSQL,
		"softDeleteExitSQL":       softDeleteExitSQL,
		"updateCashFlowSQL":       updateCashFlowSQL,
		"softDeleteCashFlowSQL":   softDeleteCashFlowSQL,
		"completeIdempotencySQL":  completeIdempotencySQL,
	}
	updateRE := regexp.MustCompile(`(?s)^UPDATE (\w+) SET (.*?) WHERE`)
	for name, sqlText := range updates {
		m := updateRE.FindStringSubmatch(sqlText)
		if m == nil {
			t.Errorf("%s: could not parse UPDATE SET clause: %s", name, sqlText)
			continue
		}
		var cols []string
		for _, assign := range splitTopLevelCommas(m[2]) {
			lhs := strings.TrimSpace(strings.SplitN(assign, "=", 2)[0])
			cols = append(cols, strings.ToLower(strings.Trim(lhs, "`")))
		}
		assertColumnsExist(t, schema, m[1], name, cols)
	}
}

func TestStaticSQLSelectColumnsMatchSchema(t *testing.T) {
	schema := loadSchemaColumns(t)

	selects := []struct {
		name string
		sql  string
	}{
		{"selectTrackerByIDSQL", selectTrackerByIDSQL},
		{"selectTrackerByKeySQL", selectTrackerByKeySQL},
		{"lockTrackerForUpdateSQL", lockTrackerForUpdateSQL},
		{"selectEntryByIDSQL", selectEntryByIDSQL},
		{"selectActiveEntryByIDSQL", selectActiveEntryByIDSQL},
		{"selectEntryByExternalIDSQL", selectEntryByExternalIDSQL},
		{"selectExitByIDSQL", selectExitByIDSQL},
		{"selectActiveExitByIDSQL", selectActiveExitByIDSQL},
		{"selectCashFlowByIDSQL", selectCashFlowByIDSQL},
		{"selectCashFlowExternalIDSQL", selectCashFlowExternalIDSQL},
		{"selectIdempotencySQL", selectIdempotencySQL},
	}
	selectRE := regexp.MustCompile(`(?s)^SELECT (.+?) FROM (\w+)`)
	for _, s := range selects {
		m := selectRE.FindStringSubmatch(s.sql)
		if m == nil {
			t.Errorf("%s: could not parse SELECT: %s", s.name, s.sql)
			continue
		}
		assertColumnsExist(t, schema, m[2], s.name, parseColumnList(m[1]))
	}
}

func TestLatestDailyClosesSelectColumnsMatchSchema(t *testing.T) {
	schema := loadSchemaColumns(t)
	const fromMarker = " FROM daily_closes"
	if !strings.HasPrefix(latestDailyClosesSQLPrefix, "SELECT ") || !strings.Contains(latestDailyClosesSQLPrefix, fromMarker) {
		t.Fatalf("unexpected latestDailyClosesSQLPrefix: %s", latestDailyClosesSQLPrefix)
	}
	raw := latestDailyClosesSQLPrefix[len("SELECT "):strings.Index(latestDailyClosesSQLPrefix, fromMarker)]
	var cols []string
	for _, c := range strings.Split(raw, ",") {
		c = strings.TrimSpace(c)
		c = strings.TrimPrefix(c, "dc.")
		c = strings.Trim(c, "`")
		cols = append(cols, strings.ToLower(c))
	}
	assertColumnsExist(t, schema, "daily_closes", "latestDailyClosesSQL", cols)
	assertColumnsExist(t, schema, "daily_closes", "latestDailyClosesSQL subquery",
		[]string{"symbol", "trade_date"})
}

func TestSoftDeleteReadSQLFilters(t *testing.T) {
	// Active-only reads of soft-deletable tables must filter deleted_at IS NULL.
	activeOnly := []struct {
		name string
		sql  string
	}{
		{"selectActiveEntryByIDSQL", selectActiveEntryByIDSQL},
		{"selectActiveExitByIDSQL", selectActiveExitByIDSQL},
	}
	for _, s := range activeOnly {
		if !strings.Contains(s.sql, "deleted_at IS NULL") {
			t.Errorf("%s must filter deleted_at IS NULL: %s", s.name, s.sql)
		}
	}

	// Operations that explicitly include soft-deleted rows must not filter them
	// out in the WHERE clause (the column may still appear in the SELECT list).
	includeDeleted := []struct {
		name string
		sql  string
	}{
		{"selectEntryByIDSQL", selectEntryByIDSQL},
		{"selectEntryByExternalIDSQL", selectEntryByExternalIDSQL},
		{"selectExitByIDSQL", selectExitByIDSQL},
		{"selectCashFlowByIDSQL", selectCashFlowByIDSQL},
		{"selectCashFlowExternalIDSQL", selectCashFlowExternalIDSQL},
	}
	for _, s := range includeDeleted {
		where := ""
		if i := strings.Index(s.sql, "WHERE"); i >= 0 {
			where = s.sql[i:]
		}
		if strings.Contains(where, "deleted_at IS NULL") {
			t.Errorf("%s must include soft-deleted rows, but filters deleted_at: %s", s.name, s.sql)
		}
	}
}

// splitTopLevelCommas splits s on commas that are not inside parentheses.
func splitTopLevelCommas(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func TestStaticSQLDeleteWhereColumnsMatchSchema(t *testing.T) {
	schema := loadSchemaColumns(t)

	deletes := map[string]string{
		"releaseIdempotencySQL":      releaseIdempotencySQL,
		"releaseStaleIdempotencySQL": releaseStaleIdempotencySQL,
	}
	prefix := "DELETE FROM idempotency_keys WHERE "
	colRE := regexp.MustCompile("`?([a-z_]+)`?\\s*(?:=|<=)")
	for name, sqlText := range deletes {
		if !strings.HasPrefix(sqlText, prefix) {
			t.Errorf("%s: unexpected DELETE form: %s", name, sqlText)
			continue
		}
		where := strings.TrimPrefix(sqlText, prefix)
		var cols []string
		for _, m := range colRE.FindAllStringSubmatch(where, -1) {
			cols = append(cols, m[1])
		}
		if len(cols) == 0 {
			t.Errorf("%s: could not parse WHERE columns: %s", name, sqlText)
			continue
		}
		assertColumnsExist(t, schema, "idempotency_keys", name, cols)
	}
}
