package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

const exitColumns = "id, tracker_id, entry_id, external_id, quantity, price, exit_time, " +
	"commission, reason, reason_source, source, realized_pnl, realized_r, notes, " +
	"deleted_at, created_at, updated_at"

const insertExitSQL = "INSERT INTO exits (" +
	"id, tracker_id, entry_id, external_id, quantity, price, exit_time, commission, " +
	"reason, reason_source, source, realized_pnl, realized_r, notes" +
	") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"

// updateExitSQL writes the mutable and computed exit columns. Immutable
// provenance columns (tracker_id, entry_id, external_id, source) and
// timestamps/deleted_at are never touched here.
const updateExitSQL = "UPDATE exits SET " +
	"quantity = ?, price = ?, commission = ?, exit_time = ?, reason = ?, " +
	"reason_source = ?, realized_pnl = ?, realized_r = ?, notes = ? " +
	"WHERE id = ? AND deleted_at IS NULL"

const softDeleteExitSQL = "UPDATE exits SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL"

const selectExitByIDSQL = "SELECT " + exitColumns + " FROM exits WHERE id = ?"
const selectActiveExitByIDSQL = "SELECT " + exitColumns + " FROM exits WHERE id = ? AND deleted_at IS NULL"
const exitOrderSQL = " ORDER BY exit_time ASC, created_at ASC, id ASC"

// ExitRepo queries the exits table.
type ExitRepo struct {
	q Querier
}

// NewExitRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewExitRepo(q Querier) *ExitRepo {
	return &ExitRepo{q: q}
}

// Insert adds a new active exit allocation (deleted_at NULL;
// created_at/updated_at use the database defaults).
func (r *ExitRepo) Insert(ctx context.Context, e core.Exit) error {
	if _, err := r.q.ExecContext(ctx, insertExitSQL,
		e.ID,
		e.TrackerID,
		e.EntryID,
		strPtrArg(e.ExternalID),
		decArg(e.Quantity),
		decArg(e.Price),
		timeArg(e.ExitTime),
		decArg(e.Commission),
		string(e.Reason),
		string(e.ReasonSource),
		string(e.Source),
		decArg(e.RealizedPnL),
		decPtrArg(e.RealizedR),
		strPtrArg(e.Notes),
	); err != nil {
		return fmt.Errorf("exits: insert: %w", err)
	}
	return nil
}

// GetByID returns the exit with the given id, including soft-deleted rows
// (check DeletedAt). Services use this for existence and 409 checks; use
// GetActiveByID for active-only reads.
func (r *ExitRepo) GetByID(ctx context.Context, id string) (*core.Exit, error) {
	e, err := scanExit(r.q.QueryRowContext(ctx, selectExitByIDSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "exit id "+id)
	}
	return e, nil
}

// GetActiveByID returns the exit only when it is not soft-deleted.
func (r *ExitRepo) GetActiveByID(ctx context.Context, id string) (*core.Exit, error) {
	e, err := scanExit(r.q.QueryRowContext(ctx, selectActiveExitByIDSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "active exit id "+id)
	}
	return e, nil
}

// ListByEntry returns an entry's exit allocations in canonical order
// (exit_time, created_at, id) ASC. Soft-deleted rows are excluded unless
// includeDeleted is true.
func (r *ExitRepo) ListByEntry(ctx context.Context, entryID string, includeDeleted bool) ([]core.Exit, error) {
	query := "SELECT " + exitColumns + " FROM exits WHERE entry_id = ?"
	if !includeDeleted {
		query += " AND deleted_at IS NULL"
	}
	query += exitOrderSQL
	return r.queryExits(ctx, query, entryID)
}

// ListActiveByEntry returns the entry's active (non-deleted) exit allocations
// in canonical order.
func (r *ExitRepo) ListActiveByEntry(ctx context.Context, entryID string) ([]core.Exit, error) {
	return r.ListByEntry(ctx, entryID, false)
}

// ListByTracker returns a tracker's exit allocations in canonical order
// (exit_time, created_at, id) ASC. Soft-deleted rows are excluded unless
// includeDeleted is true.
func (r *ExitRepo) ListByTracker(ctx context.Context, trackerID string, includeDeleted bool) ([]core.Exit, error) {
	query := "SELECT " + exitColumns + " FROM exits WHERE tracker_id = ?"
	if !includeDeleted {
		query += " AND deleted_at IS NULL"
	}
	query += exitOrderSQL
	return r.queryExits(ctx, query, trackerID)
}

// FindByExternalID returns every exit allocation sharing an external_id for
// a tracker, including soft-deleted rows (one fill spanning several entries
// produces one row per entry; the unique key is (tracker_id, external_id,
// entry_id)). Services distinguish active replay rows (DeletedAt == nil) from
// deleted-record conflicts. Returns an empty slice when none exist.
func (r *ExitRepo) FindByExternalID(ctx context.Context, trackerID, externalID string) ([]core.Exit, error) {
	query := "SELECT " + exitColumns + " FROM exits WHERE tracker_id = ? AND external_id = ?" + exitOrderSQL
	return r.queryExits(ctx, query, trackerID, externalID)
}

func (r *ExitRepo) queryExits(ctx context.Context, query string, args ...any) ([]core.Exit, error) {
	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("exits: list: %w", err)
	}
	defer rows.Close()

	out := make([]core.Exit, 0)
	for rows.Next() {
		e, err := scanExit(rows)
		if err != nil {
			return nil, fmt.Errorf("exits: scan: %w", err)
		}
		out = append(out, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("exits: list: %w", err)
	}
	return out, nil
}

// Update writes the mutable and computed columns (quantity, price,
// commission, exit_time, reason, reason_source, realized_pnl, realized_r,
// notes) of an active exit. Callers load the row, modify the fields, and pass
// the full exit back. Immutable provenance columns (tracker_id, entry_id,
// external_id, source) and deleted_at are not written. A zero RowsAffected is
// not treated as missing because MySQL reports 0 when no value changed.
func (r *ExitRepo) Update(ctx context.Context, e core.Exit) error {
	if _, err := r.q.ExecContext(ctx, updateExitSQL,
		decArg(e.Quantity),
		decArg(e.Price),
		decArg(e.Commission),
		timeArg(e.ExitTime),
		string(e.Reason),
		string(e.ReasonSource),
		decArg(e.RealizedPnL),
		decPtrArg(e.RealizedR),
		strPtrArg(e.Notes),
		e.ID,
	); err != nil {
		return fmt.Errorf("exits: update: %w", err)
	}
	return nil
}

// SoftDelete marks an active exit deleted at the given time. It returns
// ErrNotFound (wrapped) when no active row with that id exists.
func (r *ExitRepo) SoftDelete(ctx context.Context, id string, deletedAt time.Time) error {
	res, err := r.q.ExecContext(ctx, softDeleteExitSQL, timeArg(deletedAt), id)
	if err != nil {
		return fmt.Errorf("exits: soft delete: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("exits: soft delete rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: active exit id %s", ErrNotFound, id)
	}
	return nil
}

func scanExit(sc models.ScanRow) (*core.Exit, error) {
	var (
		e                         core.Exit
		externalID, notes         sql.NullString
		quantity, price, comm     sql.NullString
		realizedPnL, realizedR    sql.NullString
		reason, reasonSource      string
		source                    string
		exitTime, created, update time.Time
		deletedAt                 sql.NullTime
	)
	if err := sc.Scan(
		&e.ID, &e.TrackerID, &e.EntryID, &externalID, &quantity, &price, &exitTime,
		&comm, &reason, &reasonSource, &source, &realizedPnL, &realizedR, &notes,
		&deletedAt, &created, &update,
	); err != nil {
		return nil, err
	}
	var err error
	if e.Quantity, err = models.Decimal(quantity); err != nil {
		return nil, fmt.Errorf("exits.quantity: %w", err)
	}
	if e.Price, err = models.Decimal(price); err != nil {
		return nil, fmt.Errorf("exits.price: %w", err)
	}
	if e.Commission, err = models.Decimal(comm); err != nil {
		return nil, fmt.Errorf("exits.commission: %w", err)
	}
	if e.RealizedPnL, err = models.Decimal(realizedPnL); err != nil {
		return nil, fmt.Errorf("exits.realized_pnl: %w", err)
	}
	if e.RealizedR, err = models.DecimalPtr(realizedR); err != nil {
		return nil, fmt.Errorf("exits.realized_r: %w", err)
	}
	e.ExternalID = models.StringPtr(externalID)
	e.Reason = core.ExitReason(reason)
	e.ReasonSource = core.ReasonSource(reasonSource)
	e.Source = core.Source(source)
	e.Notes = models.StringPtr(notes)
	e.DeletedAt = models.TimePtr(deletedAt)
	e.ExitTime = models.TimeUTC(exitTime)
	e.CreatedAt = models.TimeUTC(created)
	e.UpdatedAt = models.TimeUTC(update)
	return &e, nil
}
