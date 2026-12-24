package store

import (
	"context"
	"time"
)

// LoginAttempts sums failed login attempts for key inside window. Buckets
// whose window_start is older than one window are ignored, matching the
// fixed-window limit used across API replicas.
func (s *Store) LoginAttempts(ctx context.Context, key string, window time.Duration) (int, error) {
	if window <= 0 {
		window = time.Minute
	}
	var n int
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(attempts), 0)::int
		FROM login_attempts
		WHERE bucket_key = $1
		  AND window_start > now() - make_interval(secs => $2)`,
		key, window.Seconds()).Scan(&n)
	return n, err
}

// RecordLoginAttempt increments the current window bucket for key. The bucket
// boundary is computed from the database clock so replicas with skewed clocks
// still land in the same window.
func (s *Store) RecordLoginAttempt(ctx context.Context, key string, window time.Duration) error {
	if window <= 0 {
		window = time.Minute
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO login_attempts (bucket_key, window_start, attempts, updated_at)
		SELECT $1, to_timestamp(floor(extract(epoch from now()) / $2) * $2), 1, now()
		ON CONFLICT (bucket_key, window_start)
		DO UPDATE SET attempts = login_attempts.attempts + 1, updated_at = now()`,
		key, window.Seconds())
	return err
}

// ResetLoginAttempts clears a key's failed-login buckets after a successful
// login.
func (s *Store) ResetLoginAttempts(ctx context.Context, key string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM login_attempts WHERE bucket_key = $1`, key)
	return err
}

// PruneLoginAttempts deletes buckets older than maxAge. Zero disables it.
func (s *Store) PruneLoginAttempts(ctx context.Context, maxAge time.Duration) (int64, error) {
	if maxAge <= 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM login_attempts
		WHERE window_start < now() - make_interval(secs => $1)`,
		maxAge.Seconds())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
