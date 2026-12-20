package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

const entryColumns = "id, tracker_id, external_id, order_ref, symbol, side, " +
	"quantity, remaining_quantity, entry_price, entry_time, commission, " +
	"initial_sl, initial_tp, current_sl, current_tp, status, source, notes, tags, " +
	"deleted_at, created_at, updated_at"

const insertEntrySQL = "INSERT INTO entries (" +
	"id, tracker_id, external_id, order_ref, symbol, side, quantity, remaining_quantity, " +
	"entry_price, entry_time, commission, initial_sl, initial_tp, current_sl, current_tp, " +
	"status, source, notes, tags" +
	") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"

// updateEntrySQL writes the mutable (or computed) entry columns. Immutable
// provenance columns (tracker_id, external_id, order_ref, source) and
// timestamps/deleted_at are never touched here.
const updateEntrySQL = "UPDATE entries SET " +
	"symbol = ?, side = ?, quantity = ?, remaining_quantity = ?, entry_price = ?, " +
	"entry_time = ?, commission = ?, initial_sl = ?, initial_tp = ?, current_sl = ?, " +
	"current_tp = ?, status = ?, notes = ?, tags = ? " +
	"WHERE id = ? AND deleted_at IS NULL"

const updateEntryRemainingSQL = "UPDATE entries SET remaining_quantity = ?, status = ? " +
	"WHERE id = ? AND deleted_at IS NULL"

const softDeleteEntrySQL = "UPDATE entries SET deleted_at = ? WHERE id = ? AND deleted_at IS NULL"

const selectEntryByIDSQL = "SELECT " + entryColumns + " FROM entries WHERE id = ?"
const selectActiveEntryByIDSQL = "SELECT " + entryColumns + " FROM entries WHERE id = ? AND deleted_at IS NULL"
const selectEntryByExternalIDSQL = "SELECT " + entryColumns + " FROM entries WHERE tracker_id = ? AND external_id = ?"

const entryHistoryColumns = "id, entry_id, field, old_price, new_price, changed_at, source"

const insertEntryHistorySQL = "INSERT INTO entry_sl_tp_history (" + entryHistoryColumns + ") VALUES (?, ?, ?, ?, ?, ?, ?)"

// EntryFilter filters ListByTracker. Zero fields do not filter. Statuses
// matches any of the listed statuses (for example OPEN, PARTIALLY_CLOSED).
// From and To bound entry_time inclusively.
type EntryFilter struct {
	Statuses []core.EntryStatus
	Symbol   string
	From     *time.Time
	To       *time.Time
}

// EntryRepo queries the entries and entry_sl_tp_history tables.
type EntryRepo struct {
	q Querier
}

// NewEntryRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewEntryRepo(q Querier) *EntryRepo {
	return &EntryRepo{q: q}
}

// Insert adds a new active entry (deleted_at NULL; created_at/updated_at use
// the database defaults).
func (r *EntryRepo) Insert(ctx context.Context, e core.Entry) error {
	tags, err := jsonStringsArg(e.Tags)
	if err != nil {
		return fmt.Errorf("entries: encode tags: %w", err)
	}
	if _, err := r.q.ExecContext(ctx, insertEntrySQL,
		e.ID,
		e.TrackerID,
		strPtrArg(e.ExternalID),
		strPtrArg(e.OrderRef),
		e.Symbol,
		string(e.Side),
		decArg(e.Quantity),
		decArg(e.RemainingQuantity),
		decArg(e.EntryPrice),
		timeArg(e.EntryTime),
		decArg(e.Commission),
		decPtrArg(e.InitialSL),
		decPtrArg(e.InitialTP),
		decPtrArg(e.CurrentSL),
		decPtrArg(e.CurrentTP),
		string(e.Status),
		string(e.Source),
		strPtrArg(e.Notes),
		tags,
	); err != nil {
		return fmt.Errorf("entries: insert: %w", err)
	}
	return nil
}

// GetByID returns the entry with the given id, including soft-deleted rows
// (check DeletedAt). Services use this for existence and 409 checks; use
// GetActiveByID for active-only reads.
func (r *EntryRepo) GetByID(ctx context.Context, id string) (*core.Entry, error) {
	e, err := scanEntry(r.q.QueryRowContext(ctx, selectEntryByIDSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "entry id "+id)
	}
	return e, nil
}

// GetActiveByID returns the entry only when it is not soft-deleted.
func (r *EntryRepo) GetActiveByID(ctx context.Context, id string) (*core.Entry, error) {
	e, err := scanEntry(r.q.QueryRowContext(ctx, selectActiveEntryByIDSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "active entry id "+id)
	}
	return e, nil
}

// GetByExternalID returns the entry for (tracker_id, external_id), including
// soft-deleted rows. The unique constraint guarantees at most one row; the
// caller distinguishes an active replay from a deleted-record 409 via
// DeletedAt. Returns ErrNotFound when no row exists.
func (r *EntryRepo) GetByExternalID(ctx context.Context, trackerID, externalID string) (*core.Entry, error) {
	e, err := scanEntry(r.q.QueryRowContext(ctx, selectEntryByExternalIDSQL, trackerID, externalID))
	if err != nil {
		return nil, mapNotFound(err, "entry external_id "+externalID)
	}
	return e, nil
}

// ListByTracker returns active (non-deleted) entries for a tracker matching
// filter, ordered by (entry_time, created_at, id) ASC — FIFO order.
func (r *EntryRepo) ListByTracker(ctx context.Context, trackerID string, filter EntryFilter) ([]core.Entry, error) {
	query := "SELECT " + entryColumns + " FROM entries WHERE tracker_id = ? AND deleted_at IS NULL"
	args := []any{trackerID}
	if len(filter.Statuses) > 0 {
		query += " AND status IN " + placeholders(len(filter.Statuses))
		for _, st := range filter.Statuses {
			args = append(args, string(st))
		}
	}
	if symbol := strings.ToUpper(strings.TrimSpace(filter.Symbol)); symbol != "" {
		query += " AND symbol = ?"
		args = append(args, symbol)
	}
	if filter.From != nil {
		query += " AND entry_time >= ?"
		args = append(args, timeArg(*filter.From))
	}
	if filter.To != nil {
		query += " AND entry_time <= ?"
		args = append(args, timeArg(*filter.To))
	}
	query += " ORDER BY entry_time ASC, created_at ASC, id ASC"
	return r.queryEntries(ctx, query, args...)
}

// ListOpenByTracker returns active entries that still have remaining quantity
// (remaining_quantity > 0), in FIFO order (entry_time, created_at, id) ASC.
// This is the candidate set for exit matching.
func (r *EntryRepo) ListOpenByTracker(ctx context.Context, trackerID string) ([]core.Entry, error) {
	query := "SELECT " + entryColumns + " FROM entries " +
		"WHERE tracker_id = ? AND deleted_at IS NULL AND remaining_quantity > 0 " +
		"ORDER BY entry_time ASC, created_at ASC, id ASC"
	return r.queryEntries(ctx, query, trackerID)
}

func (r *EntryRepo) queryEntries(ctx context.Context, query string, args ...any) ([]core.Entry, error) {
	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("entries: list: %w", err)
	}
	defer rows.Close()

	out := make([]core.Entry, 0)
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("entries: scan: %w", err)
		}
		out = append(out, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("entries: list: %w", err)
	}
	return out, nil
}

// Update writes the mutable columns (symbol, side, quantity,
// remaining_quantity, entry_price, entry_time, commission, initial_sl/tp,
// current_sl/tp, status, notes, tags) of an active entry. Callers load the
// row, modify the fields, and pass the full entry back. Immutable provenance
// columns (tracker_id, external_id, order_ref, source) and deleted_at are not
// written. A zero RowsAffected is not treated as missing because MySQL reports
// 0 when no value changed.
func (r *EntryRepo) Update(ctx context.Context, e core.Entry) error {
	tags, err := jsonStringsArg(e.Tags)
	if err != nil {
		return fmt.Errorf("entries: encode tags: %w", err)
	}
	if _, err := r.q.ExecContext(ctx, updateEntrySQL,
		e.Symbol,
		string(e.Side),
		decArg(e.Quantity),
		decArg(e.RemainingQuantity),
		decArg(e.EntryPrice),
		timeArg(e.EntryTime),
		decArg(e.Commission),
		decPtrArg(e.InitialSL),
		decPtrArg(e.InitialTP),
		decPtrArg(e.CurrentSL),
		decPtrArg(e.CurrentTP),
		string(e.Status),
		strPtrArg(e.Notes),
		tags,
		e.ID,
	); err != nil {
		return fmt.Errorf("entries: update: %w", err)
	}
	return nil
}

// UpdateRemaining sets remaining_quantity and the derived status in the same
// statement (design §4). Only active entries are updated.
func (r *EntryRepo) UpdateRemaining(ctx context.Context, id string, remaining decimal.Decimal, status core.EntryStatus) error {
	if _, err := r.q.ExecContext(ctx, updateEntryRemainingSQL,
		decArg(remaining), string(status), id,
	); err != nil {
		return fmt.Errorf("entries: update remaining: %w", err)
	}
	return nil
}

// SoftDelete marks an active entry deleted at the given time. It returns
// ErrNotFound (wrapped) when no active row with that id exists.
func (r *EntryRepo) SoftDelete(ctx context.Context, id string, deletedAt time.Time) error {
	res, err := r.q.ExecContext(ctx, softDeleteEntrySQL, timeArg(deletedAt), id)
	if err != nil {
		return fmt.Errorf("entries: soft delete: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("entries: soft delete rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("%w: active entry id %s", ErrNotFound, id)
	}
	return nil
}

// InsertHistory appends one SL/TP change record.
func (r *EntryRepo) InsertHistory(ctx context.Context, h core.EntrySLTPHistory) error {
	if _, err := r.q.ExecContext(ctx, insertEntryHistorySQL,
		h.ID,
		h.EntryID,
		string(h.Field),
		decPtrArg(h.OldPrice),
		decPtrArg(h.NewPrice),
		timeArg(h.ChangedAt),
		string(h.Source),
	); err != nil {
		return fmt.Errorf("entries: insert history: %w", err)
	}
	return nil
}

// ListHistoryByEntry returns one entry's SL/TP change history ordered by
// (changed_at, id) ASC.
func (r *EntryRepo) ListHistoryByEntry(ctx context.Context, entryID string) ([]core.EntrySLTPHistory, error) {
	query := "SELECT " + entryHistoryColumns + " FROM entry_sl_tp_history " +
		"WHERE entry_id = ? ORDER BY changed_at ASC, id ASC"
	return r.queryHistory(ctx, query, entryID)
}

// ListHistoryByEntries returns SL/TP history for all given entry ids ordered
// by (changed_at, id) ASC. An empty ids slice returns an empty result without
// querying.
func (r *EntryRepo) ListHistoryByEntries(ctx context.Context, entryIDs []string) ([]core.EntrySLTPHistory, error) {
	if len(entryIDs) == 0 {
		return []core.EntrySLTPHistory{}, nil
	}
	query := "SELECT " + entryHistoryColumns + " FROM entry_sl_tp_history " +
		"WHERE entry_id IN " + placeholders(len(entryIDs)) + " ORDER BY changed_at ASC, id ASC"
	args := make([]any, len(entryIDs))
	for i, id := range entryIDs {
		args[i] = id
	}
	return r.queryHistory(ctx, query, args...)
}

func (r *EntryRepo) queryHistory(ctx context.Context, query string, args ...any) ([]core.EntrySLTPHistory, error) {
	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("entries: list history: %w", err)
	}
	defer rows.Close()

	out := make([]core.EntrySLTPHistory, 0)
	for rows.Next() {
		h, err := scanHistory(rows)
		if err != nil {
			return nil, fmt.Errorf("entries: scan history: %w", err)
		}
		out = append(out, *h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("entries: list history: %w", err)
	}
	return out, nil
}

func scanEntry(sc models.ScanRow) (*core.Entry, error) {
	var (
		e                                          core.Entry
		externalID, orderRef, notes                sql.NullString
		side, status, source                       string
		qty, remaining, price, commission          sql.NullString
		initialSL, initialTP, currentSL, currentTP sql.NullString
		tagsRaw                                    []byte
		deletedAt                                  sql.NullTime
		entryTime, createdAt, updatedAt            time.Time
	)
	if err := sc.Scan(
		&e.ID, &e.TrackerID, &externalID, &orderRef, &e.Symbol, &side,
		&qty, &remaining, &price, &entryTime, &commission,
		&initialSL, &initialTP, &currentSL, &currentTP,
		&status, &source, &notes, &tagsRaw,
		&deletedAt, &createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	var err error
	if e.Quantity, err = models.Decimal(qty); err != nil {
		return nil, fmt.Errorf("entries.quantity: %w", err)
	}
	if e.RemainingQuantity, err = models.Decimal(remaining); err != nil {
		return nil, fmt.Errorf("entries.remaining_quantity: %w", err)
	}
	if e.EntryPrice, err = models.Decimal(price); err != nil {
		return nil, fmt.Errorf("entries.entry_price: %w", err)
	}
	if e.Commission, err = models.Decimal(commission); err != nil {
		return nil, fmt.Errorf("entries.commission: %w", err)
	}
	if e.InitialSL, err = models.DecimalPtr(initialSL); err != nil {
		return nil, fmt.Errorf("entries.initial_sl: %w", err)
	}
	if e.InitialTP, err = models.DecimalPtr(initialTP); err != nil {
		return nil, fmt.Errorf("entries.initial_tp: %w", err)
	}
	if e.CurrentSL, err = models.DecimalPtr(currentSL); err != nil {
		return nil, fmt.Errorf("entries.current_sl: %w", err)
	}
	if e.CurrentTP, err = models.DecimalPtr(currentTP); err != nil {
		return nil, fmt.Errorf("entries.current_tp: %w", err)
	}
	if e.Tags, err = models.JSONStrings(tagsRaw); err != nil {
		return nil, fmt.Errorf("entries.tags: %w", err)
	}
	e.ExternalID = models.StringPtr(externalID)
	e.OrderRef = models.StringPtr(orderRef)
	e.Side = core.Side(side)
	e.Status = core.EntryStatus(status)
	e.Source = core.Source(source)
	e.Notes = models.StringPtr(notes)
	e.DeletedAt = models.TimePtr(deletedAt)
	e.EntryTime = models.TimeUTC(entryTime)
	e.CreatedAt = models.TimeUTC(createdAt)
	e.UpdatedAt = models.TimeUTC(updatedAt)
	return &e, nil
}

func scanHistory(sc models.ScanRow) (*core.EntrySLTPHistory, error) {
	var (
		h                  core.EntrySLTPHistory
		field, source      string
		oldPrice, newPrice sql.NullString
		changedAt          time.Time
	)
	if err := sc.Scan(&h.ID, &h.EntryID, &field, &oldPrice, &newPrice, &changedAt, &source); err != nil {
		return nil, err
	}
	var err error
	if h.OldPrice, err = models.DecimalPtr(oldPrice); err != nil {
		return nil, fmt.Errorf("entry_sl_tp_history.old_price: %w", err)
	}
	if h.NewPrice, err = models.DecimalPtr(newPrice); err != nil {
		return nil, fmt.Errorf("entry_sl_tp_history.new_price: %w", err)
	}
	h.Field = core.SLTPField(field)
	h.Source = core.SLTPHistorySource(source)
	h.ChangedAt = models.TimeUTC(changedAt)
	return &h, nil
}
