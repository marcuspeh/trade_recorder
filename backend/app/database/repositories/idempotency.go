package repositories

import (
	"context"
	"fmt"
	"time"

	"github.com/marcuspeh/trade_recorder/backend/app/database/models"
)

const idempotencyColumns = "`key`, method, path, request_hash, status_code, response_body, created_at"

const selectIdempotencySQL = "SELECT " + idempotencyColumns + " FROM idempotency_keys WHERE `key` = ?"

// Store omits created_at so the column default (database clock) fills it.
const insertIdempotencySQL = "INSERT INTO idempotency_keys (" +
	"`key`, method, path, request_hash, status_code, response_body" +
	") VALUES (?, ?, ?, ?, ?, ?)"

// IdempotencyRepo queries the idempotency_keys replay store.
type IdempotencyRepo struct {
	q Querier
}

// NewIdempotencyRepo returns a repository using q (*sql.DB or *sql.Tx).
func NewIdempotencyRepo(q Querier) *IdempotencyRepo {
	return &IdempotencyRepo{q: q}
}

// Get returns the stored record for key, or ErrNotFound (wrapped) when absent.
func (r *IdempotencyRepo) Get(ctx context.Context, key string) (*models.IdempotencyKey, error) {
	row := r.q.QueryRowContext(ctx, selectIdempotencySQL, key)
	rec, err := scanIdempotency(row)
	if err != nil {
		return nil, mapNotFound(err, "idempotency key "+key)
	}
	return rec, nil
}

// Store saves a response for key. CreatedAt is ignored (the database default
// fills it; read the record back with Get if needed). ResponseBody nil or
// empty is stored as SQL NULL.
func (r *IdempotencyRepo) Store(ctx context.Context, rec models.IdempotencyKey) error {
	if _, err := r.q.ExecContext(ctx, insertIdempotencySQL,
		rec.Key,
		rec.Method,
		rec.Path,
		rec.RequestHash,
		rec.StatusCode,
		rawJSONArg(rec.ResponseBody),
	); err != nil {
		return fmt.Errorf("idempotency_keys: store: %w", err)
	}
	return nil
}

func scanIdempotency(sc models.ScanRow) (*models.IdempotencyKey, error) {
	var (
		rec       models.IdempotencyKey
		bodyRaw   []byte
		createdAt time.Time
	)
	if err := sc.Scan(
		&rec.Key, &rec.Method, &rec.Path, &rec.RequestHash,
		&rec.StatusCode, &bodyRaw, &createdAt,
	); err != nil {
		return nil, err
	}
	rec.ResponseBody = models.RawJSON(bodyRaw)
	rec.CreatedAt = models.TimeUTC(createdAt)
	return &rec, nil
}
