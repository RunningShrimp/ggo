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

type memLocker struct {
	mu     sync.Mutex
	seq    uint64
	owners map[string]uint64
}

func newMemLocker() *memLocker {
	return &memLocker{owners: map[string]uint64{}}
}

func (l *memLocker) Acquire(ctx context.Context, key string, _ time.Duration) (spi.Lease, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, held := l.owners[key]; held {
		return nil, false, nil
	}
	l.seq++
	tok := l.seq
	l.owners[key] = tok
	return &memLease{locker: l, key: key, token: tok, lost: make(chan struct{})}, true, nil
}

type memLease struct {
	locker *memLocker
	key    string
	token  uint64
	lost   chan struct{}
}

func (m *memLease) Token() uint64 { return m.token }

func (m *memLease) Lost() <-chan struct{} { return m.lost }

func (m *memLease) Renew(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.locker.mu.Lock()
	defer m.locker.mu.Unlock()
	if m.locker.owners[m.key] != m.token {
		return errors.New("lease lost")
	}
	return nil
}

func (m *memLease) Release(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.locker.mu.Lock()
	defer m.locker.mu.Unlock()
	if m.locker.owners[m.key] == m.token {
		delete(m.locker.owners, m.key)
	}
	return nil
}

func TestLockerContract(t *testing.T) {
	spitest.TestLocker(t, func(*testing.T) spi.Locker {
		return newMemLocker()
	})
}
