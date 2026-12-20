package repositories

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/core"
	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

const trackerColumns = "id, `key`, mode, name, strategy_name, run_id, broker_account, " +
	"base_currency, started_at, ended_at, meta, notes, tags, archived, " +
	"valuation_dirty_from, created_at, updated_at, last_seen_at"

const upsertTrackerSQL = "INSERT INTO trackers (" +
	"id, `key`, mode, name, strategy_name, run_id, broker_account, " +
	"base_currency, started_at, ended_at, meta, notes, tags, archived, last_seen_at" +
	") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(?, CURRENT_TIMESTAMP(3))) AS new " +
	"ON DUPLICATE KEY UPDATE " +
	"mode = new.mode, name = new.name, strategy_name = new.strategy_name, " +
	"run_id = new.run_id, broker_account = new.broker_account, " +
	"base_currency = new.base_currency, started_at = new.started_at, " +
	"ended_at = new.ended_at, meta = new.meta, last_seen_at = new.last_seen_at"

const (
	selectTrackerByIDSQL    = "SELECT " + trackerColumns + " FROM trackers WHERE id = ?"
	selectTrackerByKeySQL   = "SELECT " + trackerColumns + " FROM trackers WHERE `key` = ?"
	lockTrackerForUpdateSQL = "SELECT " + trackerColumns + " FROM trackers WHERE id = ? FOR UPDATE"
	updateTrackerUserSQL    = "UPDATE trackers SET notes = ?, tags = ?, archived = ? WHERE id = ?"
	setDirtyFromSQL         = "UPDATE trackers SET valuation_dirty_from = LEAST(COALESCE(valuation_dirty_from, ?), ?) WHERE id = ?"
	clearDirtyFromSQL       = "UPDATE trackers SET valuation_dirty_from = NULL WHERE id = ?"
)

// TrackerFilter selects trackers for List. Nil fields do not filter.
type TrackerFilter struct {
	Mode     *core.Mode
	Archived *bool
}

// TrackerRepo queries the trackers table.
type TrackerRepo struct {
	q Querier
}

// NewTrackerRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewTrackerRepo(q Querier) *TrackerRepo {
	return &TrackerRepo{q: q}
}

// Upsert inserts a tracker or updates its framework-owned fields, keyed by
// trackers.key. Notes, tags and archived are user-owned: on insert they come
// from t, but on a duplicate-key update they are left untouched. The row is
// re-read and returned so the caller learns the stored id and user fields.
//
// BaseCurrency defaults to "USD" (the column default) when empty. LastSeenAt
// falls back to the database clock when zero.
func (r *TrackerRepo) Upsert(ctx context.Context, t core.Tracker) (*core.Tracker, error) {
	baseCurrency := t.BaseCurrency
	if baseCurrency == "" {
		baseCurrency = "USD"
	}
	tags, err := jsonStringsArg(t.Tags)
	if err != nil {
		return nil, fmt.Errorf("trackers: encode tags: %w", err)
	}
	if _, err := r.q.ExecContext(ctx, upsertTrackerSQL,
		t.ID,
		t.Key,
		string(t.Mode),
		t.Name,
		strPtrArg(t.StrategyName),
		strPtrArg(t.RunID),
		strPtrArg(t.BrokerAccount),
		baseCurrency,
		timeArg(t.StartedAt),
		timePtrArg(t.EndedAt),
		rawJSONArg(t.Meta),
		strPtrArg(t.Notes),
		tags,
		t.Archived,
		timeOrNilArg(t.LastSeenAt),
	); err != nil {
		return nil, fmt.Errorf("trackers: upsert: %w", err)
	}
	return r.GetByKey(ctx, t.Key)
}

// GetByID returns the tracker with the given id. Trackers are never
// soft-deleted.
func (r *TrackerRepo) GetByID(ctx context.Context, id string) (*core.Tracker, error) {
	t, err := scanTracker(r.q.QueryRowContext(ctx, selectTrackerByIDSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "tracker id "+id)
	}
	return t, nil
}

// GetByKey returns the tracker with the given caller-supplied key.
func (r *TrackerRepo) GetByKey(ctx context.Context, key string) (*core.Tracker, error) {
	t, err := scanTracker(r.q.QueryRowContext(ctx, selectTrackerByKeySQL, key))
	if err != nil {
		return nil, mapNotFound(err, "tracker key "+key)
	}
	return t, nil
}

// UpdateUserFields updates the user-owned fields (notes, tags, archived)
// without touching framework-owned columns. Callers are expected to hold the
// tracker lock or have verified the tracker exists; a no-op update reports no
// error even when MySQL's RowsAffected is zero.
func (r *TrackerRepo) UpdateUserFields(ctx context.Context, id string, notes *string, tags []string, archived bool) error {
	tagsArg, err := jsonStringsArg(tags)
	if err != nil {
		return fmt.Errorf("trackers: encode tags: %w", err)
	}
	if _, err := r.q.ExecContext(ctx, updateTrackerUserSQL, strPtrArg(notes), tagsArg, archived, id); err != nil {
		return fmt.Errorf("trackers: update user fields: %w", err)
	}
	return nil
}

// List returns trackers matching filter, newest created first.
func (r *TrackerRepo) List(ctx context.Context, filter TrackerFilter) ([]core.Tracker, error) {
	query := "SELECT " + trackerColumns + " FROM trackers"
	var where []string
	var args []any
	if filter.Mode != nil {
		where = append(where, "mode = ?")
		args = append(args, string(*filter.Mode))
	}
	if filter.Archived != nil {
		where = append(where, "archived = ?")
		args = append(args, *filter.Archived)
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC"

	rows, err := r.q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("trackers: list: %w", err)
	}
	defer rows.Close()

	out := make([]core.Tracker, 0)
	for rows.Next() {
		t, err := scanTracker(rows)
		if err != nil {
			return nil, fmt.Errorf("trackers: scan: %w", err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("trackers: list: %w", err)
	}
	return out, nil
}

// LockForUpdate selects the tracker row with SELECT ... FOR UPDATE. It must
// be called on a repository backed by *sql.Tx; the row lock is held until the
// transaction ends. GetByID's ErrNotFound semantics apply.
func (r *TrackerRepo) LockForUpdate(ctx context.Context, id string) (*core.Tracker, error) {
	t, err := scanTracker(r.q.QueryRowContext(ctx, lockTrackerForUpdateSQL, id))
	if err != nil {
		return nil, mapNotFound(err, "tracker id "+id)
	}
	return t, nil
}

// SetDirtyFrom records that the daily series must be recomputed from date
// onward, moving the marker earlier if it is currently nil or later:
// valuation_dirty_from = LEAST(COALESCE(valuation_dirty_from, date), date).
func (r *TrackerRepo) SetDirtyFrom(ctx context.Context, id string, date core.Date) error {
	if err := validateDate(date); err != nil {
		return err
	}
	if _, err := r.q.ExecContext(ctx, setDirtyFromSQL, dateArg(date), dateArg(date), id); err != nil {
		return fmt.Errorf("trackers: set dirty from: %w", err)
	}
	return nil
}

// ClearDirtyFrom clears the tracker's dirty marker after a successful
// recompute.
func (r *TrackerRepo) ClearDirtyFrom(ctx context.Context, id string) error {
	if _, err := r.q.ExecContext(ctx, clearDirtyFromSQL, id); err != nil {
		return fmt.Errorf("trackers: clear dirty from: %w", err)
	}
	return nil
}

func scanTracker(sc models.ScanRow) (*core.Tracker, error) {
	var (
		t                         core.Tracker
		mode                      string
		strategyName, runID, acct sql.NullString
		endedAt                   sql.NullTime
		metaRaw, tagsRaw          []byte
		notes                     sql.NullString
		archived                  bool
		dirtyRaw                  any
		startedAt, createdAt      time.Time
		updatedAt, lastSeenAt     time.Time
	)
	if err := sc.Scan(
		&t.ID, &t.Key, &mode, &t.Name, &strategyName, &runID, &acct,
		&t.BaseCurrency, &startedAt, &endedAt, &metaRaw, &notes, &tagsRaw,
		&archived, &dirtyRaw, &createdAt, &updatedAt, &lastSeenAt,
	); err != nil {
		return nil, err
	}
	t.Mode = core.Mode(mode)
	t.StrategyName = models.StringPtr(strategyName)
	t.RunID = models.StringPtr(runID)
	t.BrokerAccount = models.StringPtr(acct)
	t.StartedAt = models.TimeUTC(startedAt)
	t.EndedAt = models.TimePtr(endedAt)
	t.Meta = models.RawJSON(metaRaw)
	t.Notes = models.StringPtr(notes)
	tags, err := models.JSONStrings(tagsRaw)
	if err != nil {
		return nil, fmt.Errorf("trackers.tags: %w", err)
	}
	t.Tags = tags
	t.Archived = archived
	dirty, err := models.DatePtr(dirtyRaw)
	if err != nil {
		return nil, fmt.Errorf("trackers.valuation_dirty_from: %w", err)
	}
	t.ValuationDirtyFrom = dirty
	t.CreatedAt = models.TimeUTC(createdAt)
	t.UpdatedAt = models.TimeUTC(updatedAt)
	t.LastSeenAt = models.TimeUTC(lastSeenAt)
	return &t, nil
}
