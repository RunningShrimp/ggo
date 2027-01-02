package spitest

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

// TestLocker verifies mutual exclusion, contention return values, monotonic
// fencing tokens, owner-only release, renewal, key isolation, and canceled ctx.
func TestLocker(t *testing.T, factory func(t *testing.T) spi.Locker) {
	t.Helper()
	locker := factory(t)
	if contract.IsNil(locker) {
		t.Fatal("nil locker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	t.Run("canceled_ctx", func(t *testing.T) {
		cctx, ccancel := context.WithCancel(ctx)
		ccancel()
		lease, ok, err := locker.Acquire(cctx, "spitest-lock-cancel", time.Second)
		if lease != nil || ok || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled Acquire = (%v, %t, %v), want (nil, false, context.Canceled)", lease, ok, err)
		}
	})

	t.Run("contention_fencing_and_owner_release", func(t *testing.T) {
		const (
			key = "spitest-lock"
			ttl = 2 * time.Second
		)
		l1, ok, err := locker.Acquire(ctx, key, ttl)
		check(t, err)
		if !ok || contract.IsNil(l1) || l1.Token() == 0 {
			t.Fatalf("first Acquire = (%v, %t, %v), want acquired lease with positive token", l1, ok, err)
		}
		tok1 := l1.Token()
		assertLeaseOpen := func(stage string, lease spi.Lease) {
			t.Helper()
			if ch := lease.Lost(); ch != nil {
				select {
				case <-ch:
					t.Fatalf("lease Lost channel closed %s", stage)
				default:
				}
			}
		}
		assertLeaseOpen("while held", l1)

		// Normal contention must report (nil, false, nil).
		if dup, dupOK, dupErr := locker.Acquire(ctx, key, ttl); dup != nil || dupOK || dupErr != nil {
			t.Fatalf("contended Acquire = (%v, %t, %v), want (nil, false, nil)", dup, dupOK, dupErr)
		}

		// Distinct keys must not block each other.
		other, otherOK, otherErr := locker.Acquire(ctx, "spitest-lock-other", ttl)
		check(t, otherErr)
		if !otherOK || contract.IsNil(other) {
			t.Fatalf("other key Acquire = (%v, %t, %v), want acquired", other, otherOK, otherErr)
		}
		check(t, other.Release(ctx))

		check(t, l1.Renew(ctx))
		check(t, l1.Release(ctx))
		assertLeaseOpen("after clean Release", l1)

		l2, ok, err := locker.Acquire(ctx, key, ttl)
		check(t, err)
		if !ok || contract.IsNil(l2) {
			t.Fatalf("second Acquire = (%v, %t, %v), want acquired", l2, ok, err)
		}
		defer func() { _ = l2.Release(ctx) }()
		tok2 := l2.Token()
		if tok2 <= tok1 {
			t.Fatalf("fencing token not monotonic: second=%d <= first=%d", tok2, tok1)
		}

		// Stale owner must not be able to release or renew l2's lock.
		_ = l1.Release(ctx)
		if err := l1.Renew(ctx); err == nil {
			t.Fatal("stale lease Renew succeeded")
		}
		if dup, dupOK, dupErr := locker.Acquire(ctx, key, ttl); dup != nil || dupOK || dupErr != nil {
			t.Fatalf("Acquire after stale release = (%v, %t, %v), want (nil, false, nil)", dup, dupOK, dupErr)
		}
		check(t, l2.Renew(ctx))
		check(t, l2.Release(ctx))

		l3, ok, err := locker.Acquire(ctx, key, ttl)
		check(t, err)
		if !ok || contract.IsNil(l3) {
			t.Fatalf("third Acquire = (%v, %t, %v), want acquired", l3, ok, err)
		}
		if l3.Token() <= tok2 {
			t.Fatalf("fencing token not monotonic: third=%d <= second=%d", l3.Token(), tok2)
		}
		check(t, l3.Release(ctx))
	})

	t.Run("concurrent_mutual_exclusion", func(t *testing.T) {
		const (
			workers = 8
			key     = "spitest-lock-race"
		)
		start := make(chan struct{})
		var (
			winners atomic.Int32
			wg      sync.WaitGroup
			mu      sync.Mutex
			winner  spi.Lease
			errs    []error
		)
		recordErr := func(err error) {
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}
		for range workers {
			wg.Go(func() {
				defer func() {
					if r := recover(); r != nil {
						recordErr(errors.New("lock worker panicked"))
					}
				}()
				<-start
				lease, ok, err := locker.Acquire(ctx, key, 2*time.Second)
				if err != nil {
					recordErr(err)
					return
				}
				if !ok {
					if lease != nil {
						recordErr(errors.New("unacquired lock returned non-nil lease"))
					}
					return
				}
				if contract.IsNil(lease) || lease.Token() == 0 {
					recordErr(errors.New("acquired lock returned nil lease or zero token"))
					return
				}
				if winners.Add(1) == 1 {
					mu.Lock()
					winner = lease
					mu.Unlock()
				}
			})
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			t.Error(err)
		}
		if got := winners.Load(); got != 1 {
			t.Fatalf("concurrent Acquire winners = %d, want 1", got)
		}
		check(t, winner.Release(ctx))
	})

	t.Run("ttl_expiry_and_reacquire", func(t *testing.T) {
		const (
			key = "spitest-lock-expiry"
			ttl = 40 * time.Millisecond
		)
		l1, ok, err := locker.Acquire(ctx, key, ttl)
		check(t, err)
		if !ok || contract.IsNil(l1) || l1.Token() == 0 {
			t.Fatalf("Acquire = (%v, %t, %v), want acquired lease", l1, ok, err)
		}
		tok1 := l1.Token()
		if ch := l1.Lost(); ch != nil {
			select {
			case <-ch:
			case <-ctx.Done():
				t.Fatalf("lease Lost channel did not close after TTL %s", ttl)
			}
		}
		var l2 spi.Lease
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			var reOK bool
			l2, reOK, err = locker.Acquire(ctx, key, time.Second)
			check(t, err)
			if reOK {
				break
			}
			timer := time.NewTimer(10 * time.Millisecond)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				t.Fatalf("lock did not expire before timeout: %v", ctx.Err())
			}
		}
		if contract.IsNil(l2) {
			t.Fatalf("lock could not be re-acquired after TTL %s", ttl)
		}
		defer func() { _ = l2.Release(ctx) }()
		if l2.Token() <= tok1 {
			t.Fatalf("fencing token not monotonic after expiry: %d <= %d", l2.Token(), tok1)
		}
		if err := l1.Renew(ctx); err == nil {
			t.Fatal("expired lease Renew succeeded")
		}
		_ = l1.Release(ctx)
		if dup, dupOK, dupErr := locker.Acquire(ctx, key, time.Second); dup != nil || dupOK || dupErr != nil {
			t.Fatalf("Acquire after stale expired release = (%v, %t, %v), want (nil, false, nil)", dup, dupOK, dupErr)
		}
	})
}
