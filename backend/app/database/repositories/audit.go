package repositories

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

const auditColumns = "id, tracker_id, entity_type, entity_id, action, `before`, `after`, at, actor"

const insertAuditSQL = "INSERT INTO audit_log (" + auditColumns + ") " +
	"VALUES (?, ?, ?, ?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3)), ?)"

// AuditFilter filters List. Zero fields do not filter; TrackerID,
// EntityType and EntityID may be combined.
type AuditFilter struct {
	TrackerID  string
	EntityType string
	EntityID   string
}

// AuditRepo writes and reads audit_log. Inserts are meant to run in the same
// transaction as the mutation they record.
type AuditRepo struct {
	q Querier
}

// NewAuditRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewAuditRepo(q Querier) *AuditRepo {
	return &AuditRepo{q: q}
}

// Insert records one audit entry. Before/After nil or empty are stored as SQL
// NULL; At falls back to the database clock when zero.
func (r *AuditRepo) Insert(ctx context.Context, a core.AuditLog) error {
	if _, err := r.q.ExecContext(ctx, insertAuditSQL,
		a.ID,
		a.TrackerID,
		a.EntityType,
		a.EntityID,
		string(a.Action),
		rawJSONArg(a.Before),
		rawJSONArg(a.After),
		timeOrNilArg(a.At),
		string(a.Actor),
	); err != nil {
		return fmt.Errorf("audit_log: insert: %w", err)
	}
	return nil
}

// List returns audit rows matching filter, ordered by (at, id) ASC.
func (r *AuditRepo) List(ctx context.Context, filter AuditFilter) ([]core.AuditLog, error) {
	query := "SELECT " + auditColumns + " FROM audit_log"
	var where []string
	var args []any
	if filter.TrackerID != "" {
		where = append(where, "tracker_id = ?")
		args = append(args, filter.TrackerID)
	}
	if filter.EntityType != "" {
		where = append(where, "entity_type = ?")
		args = append(args, filter.EntityType)
	}
	if filter.EntityID != "" {
		where = append(where, "entity_id = ?")
		args = append(args, filter.EntityID)
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY at ASC, id ASC"

	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("audit_log: list: %w", err)
	}
	defer rows.Close()

	out := make([]core.AuditLog, 0)
	for rows.Next() {
		a, err := scanAudit(rows)
		if err != nil {
			return nil, fmt.Errorf("audit_log: scan: %w", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("audit_log: list: %w", err)
	}
	return out, nil
}

func scanAudit(sc models.ScanRow) (*core.AuditLog, error) {
	var (
		a                   core.AuditLog
		action, actor       string
		beforeRaw, afterRaw []byte
		at                  time.Time
	)
	if err := sc.Scan(
		&a.ID, &a.TrackerID, &a.EntityType, &a.EntityID, &action,
		&beforeRaw, &afterRaw, &at, &actor,
	); err != nil {
		return nil, err
	}
	a.Action = core.AuditAction(action)
	a.Before = models.RawJSON(beforeRaw)
	a.After = models.RawJSON(afterRaw)
	a.At = models.TimeUTC(at)
	a.Actor = core.Actor(actor)
	return &a, nil
}
