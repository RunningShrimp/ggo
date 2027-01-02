package spitest_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

type lockEntry struct {
	token uint64
	timer *time.Timer
	lost  chan struct{}
	once  sync.Once
}

func (e *lockEntry) closeLost() { e.once.Do(func() { close(e.lost) }) }

type memLocker struct {
	mu     sync.Mutex
	seq    uint64
	owners map[string]*lockEntry
}

func newMemLocker() *memLocker {
	return &memLocker{owners: map[string]*lockEntry{}}
}

func (l *memLocker) Acquire(ctx context.Context, key string, ttl time.Duration) (spi.Lease, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, held := l.owners[key]; held {
		return nil, false, nil
	}
	l.seq++
	entry := &lockEntry{token: l.seq, lost: make(chan struct{})}
	if ttl > 0 {
		entry.timer = time.AfterFunc(ttl, func() {
			l.mu.Lock()
			if l.owners[key] == entry {
				delete(l.owners, key)
				entry.closeLost()
			}
			l.mu.Unlock()
		})
	}
	l.owners[key] = entry
	return &memLease{locker: l, key: key, entry: entry, ttl: ttl}, true, nil
}

type memLease struct {
	locker *memLocker
	key    string
	entry  *lockEntry
	ttl    time.Duration
}

func (m *memLease) Token() uint64 { return m.entry.token }

func (m *memLease) Lost() <-chan struct{} { return m.entry.lost }

func (m *memLease) Renew(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.locker.mu.Lock()
	defer m.locker.mu.Unlock()
	if m.locker.owners[m.key] != m.entry {
		return errors.New("lease lost")
	}
	if m.entry.timer != nil && m.ttl > 0 {
		m.entry.timer.Reset(m.ttl)
	}
	return nil
}

func (m *memLease) Release(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.locker.mu.Lock()
	defer m.locker.mu.Unlock()
	if m.locker.owners[m.key] == m.entry {
		if m.entry.timer != nil {
			m.entry.timer.Stop()
		}
		delete(m.locker.owners, m.key)
	}
	return nil
}

func TestLockerContract(t *testing.T) {
	spitest.TestLocker(t, func(*testing.T) spi.Locker {
		return newMemLocker()
	})
}
