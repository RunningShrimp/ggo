package outbox

import (
	"context"
	"errors"
	"time"
)

// InboxStore tracks processed consumer idempotency keys with TTL expiry.
type InboxStore interface {
	MarkSeen(ctx context.Context, consumer, key string, ttl time.Duration) (duplicate bool, err error)
	Delete(ctx context.Context, consumer, key string) error
}

// MarkSeen records (consumer, key) until now+ttl and reports whether a live
// entry already existed.
func (s *SQLStore) MarkSeen(ctx context.Context, consumer, key string, ttl time.Duration) (bool, error) {
	if consumer == "" || key == "" || ttl <= 0 {
		return false, errors.New("outbox: invalid receipt")
	}
	now := time.Now().UTC()
	q := "INSERT INTO " + s.inbox +
		" (consumer,idempotency_key,expires_at) VALUES ($1,$2,$3)" +
		" ON CONFLICT (consumer,idempotency_key) DO UPDATE SET expires_at=excluded.expires_at" +
		" WHERE " + s.inbox + ".expires_at <= $4"
	res, err := s.executor(ctx).ExecContext(ctx, s.query(q), consumer, key, s.ts(now.Add(ttl)), s.ts(now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 0, nil
}

// Delete removes the receipt for (consumer, key).
func (s *SQLStore) Delete(ctx context.Context, consumer, key string) error {
	q := "DELETE FROM " + s.inbox + " WHERE consumer=$1 AND idempotency_key=$2"
	_, err := s.executor(ctx).ExecContext(ctx, s.query(q), consumer, key)
	return err
}

// PurgeExpired removes one bounded batch of expired inbox rows. Check expiry
// again after locking so a concurrent MarkSeen can safely reclaim an expired key.
func (s *SQLStore) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		return 0, errors.New("outbox: zero purge time")
	}
	q := "DELETE FROM " + s.inbox +
		" WHERE expires_at < $1 AND (consumer,idempotency_key) IN (" +
		"SELECT consumer,idempotency_key FROM " + s.inbox +
		" WHERE expires_at < $1 ORDER BY expires_at LIMIT 500)"
	res, err := s.executor(ctx).ExecContext(ctx, s.query(q), s.ts(now))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
