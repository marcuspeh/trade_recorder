package repositories

import (
	"context"
	"encoding/json"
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

// Reserve inserts a placeholder row (status_code 0, response_body NULL) and
// an explicit created_at token so a concurrent request with the same key hits
// the primary key instead of running the handler twice. Complete/Release match
// the same key, status_code and created_at token so an old owner can never
// complete or delete a successor's reservation.
const reserveIdempotencySQL = "INSERT INTO idempotency_keys (" +
	"`key`, method, path, request_hash, status_code, response_body, created_at" +
	") VALUES (?, ?, ?, ?, 0, NULL, ?)"

// Complete fills a reserved placeholder with the handler's response, matching
// the reservation's created_at token.
const completeIdempotencySQL = "UPDATE idempotency_keys SET status_code = ?, response_body = ? " +
	"WHERE `key` = ? AND status_code = 0 AND created_at = ?"

// Release removes an incomplete placeholder owned by created_at so the key can
// be retried.
const releaseIdempotencySQL = "DELETE FROM idempotency_keys WHERE `key` = ? AND status_code = 0 AND created_at = ?"

// ReleaseStale removes an incomplete placeholder only when its created_at is
// at or before cutoff, so a stale reclaim cannot delete a successor's fresh
// reservation.
const releaseStaleIdempotencySQL = "DELETE FROM idempotency_keys WHERE `key` = ? AND status_code = 0 AND created_at <= ?"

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

// Reserve inserts a placeholder row for key with status_code 0, a NULL
// response_body and an explicit created_at from rec.CreatedAt (UTC truncated
// to the millisecond so it round-trips through DATETIME(3) as the ownership
// token). A duplicate primary key (concurrent request) returns the wrapped
// MySQL error. Only Key, Method, Path, RequestHash and CreatedAt are used.
func (r *IdempotencyRepo) Reserve(ctx context.Context, rec models.IdempotencyKey) error {
	if _, err := r.q.ExecContext(ctx, reserveIdempotencySQL,
		rec.Key,
		rec.Method,
		rec.Path,
		rec.RequestHash,
		timeArg(rec.CreatedAt),
	); err != nil {
		return fmt.Errorf("idempotency_keys: reserve: %w", err)
	}
	return nil
}

// Complete updates a placeholder row (status_code = 0) owned by createdAt with
// the response status and body. ResponseBody nil or empty is stored as SQL
// NULL. Updating 0 rows (token mismatch or already completed/released) is not
// an error.
func (r *IdempotencyRepo) Complete(ctx context.Context, key string, createdAt time.Time, statusCode int, responseBody json.RawMessage) error {
	if _, err := r.q.ExecContext(ctx, completeIdempotencySQL,
		statusCode,
		rawJSONArg(responseBody),
		key,
		timeArg(createdAt),
	); err != nil {
		return fmt.Errorf("idempotency_keys: complete: %w", err)
	}
	return nil
}

// Release deletes a placeholder row (status_code = 0) owned by createdAt so
// the key can be retried. Completed rows and rows owned by another reservation
// are never deleted.
func (r *IdempotencyRepo) Release(ctx context.Context, key string, createdAt time.Time) error {
	if _, err := r.q.ExecContext(ctx, releaseIdempotencySQL, key, timeArg(createdAt)); err != nil {
		return fmt.Errorf("idempotency_keys: release: %w", err)
	}
	return nil
}

// ReleaseStale deletes an incomplete placeholder (status_code = 0) whose
// created_at is at or before cutoff. It reports whether a row was deleted;
// false means another request already reclaimed/completed the key or inserted
// a fresh successor reservation.
func (r *IdempotencyRepo) ReleaseStale(ctx context.Context, key string, cutoff time.Time) (bool, error) {
	res, err := r.q.ExecContext(ctx, releaseStaleIdempotencySQL, key, timeArg(cutoff))
	if err != nil {
		return false, fmt.Errorf("idempotency_keys: release stale: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("idempotency_keys: release stale rows affected: %w", err)
	}
	return n > 0, nil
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
