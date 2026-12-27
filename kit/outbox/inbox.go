package outbox

import (
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

type InboxStore interface {
	MarkSeen(ctx context.Context, consumer, key string, ttl time.Duration) (duplicate bool, err error)
	Delete(ctx context.Context, consumer, key string) error
}

func (s *SQLStore) MarkSeen(ctx context.Context, consumer, key string, ttl time.Duration) (bool, error) {
	if consumer == "" || key == "" || ttl <= 0 {
		return false, errors.New("outbox: invalid receipt")
	}
	now := time.Now().UTC()
	q := "INSERT INTO " + s.inbox + " (consumer,idempotency_key,expires_at) VALUES ($1,$2,$3) ON CONFLICT (consumer,idempotency_key) DO UPDATE SET expires_at=excluded.expires_at WHERE " + s.inbox + ".expires_at <= $4"
	res, err := s.executor(ctx).ExecContext(ctx, s.query(q), consumer, key, now.Add(ttl), now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 0, err
}

func (s *SQLStore) Delete(ctx context.Context, consumer, key string) error {
	_, err := s.executor(ctx).ExecContext(ctx, s.query("DELETE FROM "+s.inbox+" WHERE consumer=$1 AND idempotency_key=$2"), consumer, key)
	return err
}

type MemoryInbox struct {
	mu   sync.Mutex
	max  int
	keys map[[2]string]time.Time
}
type InboxOption func(*MemoryInbox) error

func WithMaxEntries(n int) InboxOption { return func(m *MemoryInbox) error { m.max = n; return nil } }
func NewMemoryInbox(opts ...InboxOption) (*MemoryInbox, error) {
	m := &MemoryInbox{max: 10000, keys: make(map[[2]string]time.Time)}
	if err := contract.ApplyOptions(m, opts, "outbox: nil option"); err != nil {
		return nil, err
	}
	if m.max < 1 {
		return nil, errors.New("outbox: invalid inbox limit")
	}
	return m, nil
}
func (m *MemoryInbox) MarkSeen(ctx context.Context, consumer, key string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if consumer == "" || key == "" || ttl <= 0 {
		return false, errors.New("outbox: invalid receipt")
	}
	now, k := time.Now(), [2]string{consumer, key}
	if now.Before(m.keys[k]) {
		return true, nil
	}
	if len(m.keys) >= m.max {
		maps.DeleteFunc(m.keys, func(_ [2]string, until time.Time) bool { return !now.Before(until) })
		if len(m.keys) >= m.max {
			return false, errors.New("outbox: inbox full")
		}
	}
	m.keys[k] = now.Add(ttl)
	return false, nil
}
func (m *MemoryInbox) Delete(ctx context.Context, consumer, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	delete(m.keys, [2]string{consumer, key})
	return nil
}

// PurgeExpired removes one bounded batch. Check expiry again after locking
// so a concurrent MarkSeen can safely reclaim an expired key.
func (s *SQLStore) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	q := "DELETE FROM " + s.inbox + " WHERE expires_at < $1 AND (consumer,idempotency_key) IN (SELECT consumer,idempotency_key FROM " + s.inbox + " WHERE expires_at < $1 ORDER BY expires_at LIMIT 500)"
	res, err := s.executor(ctx).ExecContext(ctx, s.query(q), now.UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
