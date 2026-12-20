package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

const cashFlowColumns = "id, tracker_id, type, amount, occurred_at, symbol, " +
	"external_id, note, deleted_at, created_at, updated_at"

const insertCashFlowSQL = "INSERT INTO cash_flows (" +
	"id, tracker_id, type, amount, occurred_at, symbol, external_id, note" +
	") VALUES (?, ?, ?, ?, ?, ?, ?, ?)"

// updateCashFlowSQL writes the mutable cash-flow columns. tracker_id and
// external_id are immutable provenance; deleted_at is managed by SoftDelete.
const updateCashFlowSQL = "UPDATE cash_flows SET " +
	"type = ?, amount = ?, occurred_at = ?, symbol = ?, note = ? " +
	"WHERE id = ? AND deleted_at IS NULL"

const softDeleteCashFlowSQL = "UPDATE cash_flows SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL"

const selectCashFlowByIDSQL = "SELECT " + cashFlowColumns + " FROM cash_flows WHERE id = ?"
const selectActiveCashFlowByIDSQL = "SELECT " + cashFlowColumns + " FROM cash_flows WHERE id = ? AND deleted_at IS NULL"
const selectCashFlowOrderSQL = " ORDER BY occurred_at ASC, created_at ASC, id ASC"

// CashFlowRepo queries the cash_flows table.
type CashFlowRepo struct {
	q Querier
}

// NewCashFlowRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewCashFlowRepo(q Querier) *CashFlowRepo {
	return &CashFlowRepo{q: q}
}

// Insert adds a new active cash flow (deleted_at NULL; created_at/updated_at
// use the database defaults).
func (r *CashFlowRepo) Insert(ctx context.Context, cf core.CashFlow) error {
	if _, err := r.q.ExecContext(ctx, insertCashFlowSQL,
		cf.ID,
		cf.TrackerID,
		string(cf.Type),
		decArg(cf.Amount),
		timeArg(cf.OccurredAt),
		strPtrArg(cf.Symbol),
		strPtrArg(cf.ExternalID),
		strPtrArg(cf.Note),
	); err != nil {
		return fmt.Errorf("cash_flows: insert: %w", err)
	}
	return nil
}

// GetByID returns the cash flow with the given id, including soft-deleted
// rows (check DeletedAt). Use ListByTracker or FindByExternalID and check
// active state as appropriate.
func (r *CashFlowRepo) GetByID(ctx context.Context, id string) (*core.CashFlow, error) {
	cf, err := scanCashFlow(r.q.QueryRowContext(ctx, selectCashFlowByIDSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "cash flow id "+id)
	}
	return cf, nil
}

// GetActiveByID returns the cash flow only when it is not soft-deleted.
func (r *CashFlowRepo) GetActiveByID(ctx context.Context, id string) (*core.CashFlow, error) {
	cf, err := scanCashFlow(r.q.QueryRowContext(ctx, selectActiveCashFlowByIDSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "active cash flow id "+id)
	}
	return cf, nil
}

// ListByTracker returns a tracker's active (non-deleted) cash flows ordered
// by (occurred_at, created_at, id) ASC. From and To bound occurred_at
// inclusively; nil bounds are open.
func (r *CashFlowRepo) ListByTracker(ctx context.Context, trackerID string, from, to *time.Time) ([]core.CashFlow, error) {
	query := "SELECT " + cashFlowColumns + " FROM cash_flows WHERE tracker_id = ? AND deleted_at IS NULL"
	args := []any{trackerID}
	if from != nil {
		query += " AND occurred_at >= ?"
		args = append(args, timeArg(*from))
	}
	if to != nil {
		query += " AND occurred_at <= ?"
		args = append(args, timeArg(*to))
	}
	query += selectCashFlowOrderSQL

	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("cash_flows: list: %w", err)
	}
	defer rows.Close()

	out := make([]core.CashFlow, 0)
	for rows.Next() {
		cf, err := scanCashFlow(rows)
		if err != nil {
			return nil, fmt.Errorf("cash_flows: scan: %w", err)
		}
		out = append(out, *cf)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("cash_flows: list: %w", err)
	}
	return out, nil
}

// FindByExternalID returns the cash flow for (tracker_id, external_id),
// including soft-deleted rows (the unique constraint allows one row). The
// caller distinguishes an active replay from a deleted-record 409 via
// DeletedAt. Returns ErrNotFound when no row exists.
func (r *CashFlowRepo) FindByExternalID(ctx context.Context, trackerID, externalID string) (*core.CashFlow, error) {
	cf, err := scanCashFlow(r.q.QueryRowContext(ctx, selectCashFlowExternalIDSQL, trackerID, externalID))
	if err != nil {
		return nil, mapNotFound(err, "cash flow external_id "+externalID)
	}
	return cf, nil
}

const selectCashFlowExternalIDSQL = "SELECT " + cashFlowColumns +
	" FROM cash_flows WHERE tracker_id = ? AND external_id = ?"

// Update writes the mutable columns (type, amount, occurred_at, symbol, note)
// of an active cash flow. Callers load the row, modify the fields, and pass
// the full cash flow back. tracker_id, external_id and deleted_at are not
// written. A zero RowsAffected is not treated as missing because MySQL
// reports 0 when no value changed.
func (r *CashFlowRepo) Update(ctx context.Context, cf core.CashFlow) error {
	if _, err := r.q.ExecContext(ctx, updateCashFlowSQL,
		string(cf.Type),
		decArg(cf.Amount),
		timeArg(cf.OccurredAt),
		strPtrArg(cf.Symbol),
		strPtrArg(cf.Note),
		cf.ID,
	); err != nil {
		return fmt.Errorf("cash_flows: update: %w", err)
	}
	return nil
}

// SoftDelete marks an active cash flow deleted at the given time. It returns
// ErrNotFound (wrapped) when no active row with that id exists.
func (r *CashFlowRepo) SoftDelete(ctx context.Context, id string, deletedAt time.Time) error {
	res, err := r.q.ExecContext(ctx, softDeleteCashFlowSQL, timeArg(deletedAt), id)
	if err != nil {
		return fmt.Errorf("cash_flows: soft delete: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("cash_flows: soft delete rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: active cash flow id %s", ErrNotFound, id)
	}
	return nil
}

func scanCashFlow(sc models.ScanRow) (*core.CashFlow, error) {
	var (
		cf                       core.CashFlow
		flowType                 string
		amount                   sql.NullString
		symbol, externalID, note sql.NullString
		deletedAt                sql.NullTime
		occurredAt, created, upd time.Time
	)
	if err := sc.Scan(
		&cf.ID, &cf.TrackerID, &flowType, &amount, &occurredAt, &symbol,
		&externalID, &note, &deletedAt, &created, &upd,
	); err != nil {
		return nil, err
	}
	var err error
	if cf.Amount, err = models.Decimal(amount); err != nil {
		return nil, fmt.Errorf("cash_flows.amount: %w", err)
	}
	cf.Type = core.CashFlowType(flowType)
	cf.Symbol = models.StringPtr(symbol)
	cf.ExternalID = models.StringPtr(externalID)
	cf.Note = models.StringPtr(note)
	cf.DeletedAt = models.TimePtr(deletedAt)
	cf.OccurredAt = models.TimeUTC(occurredAt)
	cf.CreatedAt = models.TimeUTC(created)
	cf.UpdatedAt = models.TimeUTC(upd)
	return &cf, nil
}
