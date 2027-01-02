package outbox

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	randv2 "math/rand/v2"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

// Relay polls a Store for due outbox records and publishes them via spi.Publisher.
type Relay struct {
	store                                  Store
	pub                                    spi.Publisher
	owner                                  string
	batch, parallel, attempts              int
	interval, ttl, publish, ack, base, cap time.Duration
	dead                                   func(context.Context, Record, error)
	now                                    func() time.Time
	rand                                   func(int64) int64
	log                                    *slog.Logger
	seq                                    atomic.Uint64
}

// RelayOption configures a Relay.
type RelayOption func(*Relay) error

// WithStore sets the outbox Store polled by Relay.
func WithStore(v Store) RelayOption { return func(r *Relay) error { r.store = v; return nil } }

// WithPublisher sets the destination spi.Publisher.
func WithPublisher(v spi.Publisher) RelayOption {
	return func(r *Relay) error { r.pub = v; return nil }
}

// WithOwnerID overrides the default hostname-based lease owner ID.
func WithOwnerID(v string) RelayOption {
	return contract.CheckedOption(strings.TrimSpace(v) != "", "outbox: owner ID must be non-empty", func(r *Relay) {
		r.owner = v
	})
}

// WithPollInterval sets the idle delay between incomplete batches.
func WithPollInterval(v time.Duration) RelayOption {
	return func(r *Relay) error { r.interval = v; return nil }
}

// WithBatchSize sets the maximum number of records leased per Flush.
func WithBatchSize(v int) RelayOption { return func(r *Relay) error { r.batch = v; return nil } }

// WithLeaseTTL sets how long claimed records remain leased to this relay.
func WithLeaseTTL(v time.Duration) RelayOption { return func(r *Relay) error { r.ttl = v; return nil } }

// WithPublishTimeout sets the per-record publish timeout.
func WithPublishTimeout(v time.Duration) RelayOption {
	return func(r *Relay) error { r.publish = v; return nil }
}

// WithAckTimeout sets the detached timeout used to settle store state.
func WithAckTimeout(v time.Duration) RelayOption {
	return func(r *Relay) error { r.ack = v; return nil }
}

// WithBaseBackoff sets the initial retry backoff delay.
func WithBaseBackoff(v time.Duration) RelayOption {
	return func(r *Relay) error { r.base = v; return nil }
}

// WithMaxBackoff caps exponential retry backoff.
func WithMaxBackoff(v time.Duration) RelayOption {
	return func(r *Relay) error { r.cap = v; return nil }
}

// WithMaxAttempts sets the fallback max attempt count when a record leaves it zero.
func WithMaxAttempts(v int) RelayOption { return func(r *Relay) error { r.attempts = v; return nil } }

// WithConcurrency sets how many records in a claimed batch publish concurrently.
func WithConcurrency(v int) RelayOption { return func(r *Relay) error { r.parallel = v; return nil } }

// WithOnDeadLetter installs a callback invoked after a record enters dead_letter.
func WithOnDeadLetter(v func(context.Context, Record, error)) RelayOption {
	return func(r *Relay) error { r.dead = v; return nil }
}

// WithClock overrides the clock used for leasing, retries, and acks.
func WithClock(v func() time.Time) RelayOption { return func(r *Relay) error { r.now = v; return nil } }

// WithRand overrides the jitter source used for retry backoff.
func WithRand(v func(int64) int64) RelayOption {
	return func(r *Relay) error { r.rand = v; return nil }
}

// WithLogger sets the logger used for flush and dead-letter callback errors.
func WithLogger(v *slog.Logger) RelayOption { return func(r *Relay) error { r.log = v; return nil } }

// NewRelay constructs and validates a Relay.
func NewRelay(opts ...RelayOption) (*Relay, error) {
	name, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	r := &Relay{
		owner:    name,
		batch:    32,
		parallel: 1,
		attempts: 8,
		interval: 500 * time.Millisecond,
		ttl:      30 * time.Second,
		publish:  5 * time.Second,
		ack:      5 * time.Second,
		base:     500 * time.Millisecond,
		cap:      5 * time.Minute,
		now:      time.Now,
		rand:     randv2.Int64N,
		log:      slog.Default(),
	}
	if err := contract.ApplyOptions(r, opts, "outbox: nil option"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(r.owner) == "" {
		return nil, errors.New("outbox: owner ID must be non-empty")
	}
	r.owner = fmt.Sprintf("%s-%x", r.owner, id)
	if contract.IsNil(r.store) || contract.IsNil(r.pub) || r.log == nil ||
		r.now == nil || r.rand == nil || r.batch > 1000 || r.parallel > r.batch ||
		min(r.parallel, r.attempts) <= 0 || min(r.interval, r.base, r.publish, r.ack) <= 0 ||
		r.ttl <= r.ack || r.publish > r.ttl-r.ack || r.cap < r.base {
		return nil, errors.New("outbox: invalid relay options")
	}
	return r, nil
}

// AsTransport wraps the Relay as a host.Transport with host.RoleWorker.
func (r *Relay) AsTransport(name string, drainTimeout time.Duration) (host.Transport, error) {
	return host.NewWorkerTransport(
		host.WithWorkerName(name),
		host.WithDrainTimeout(drainTimeout),
		host.WithWorkerRun(r.run),
	)
}

// Run polls and flushes batches until ctx is canceled.
func (r *Relay) Run(ctx context.Context) error { return r.run(ctx, nil) }

func (r *Relay) run(ctx context.Context, stop <-chan struct{}) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-stop:
			return nil
		default:
		}
		p, retried, dead, err := r.Flush(ctx)
		if err != nil && ctx.Err() == nil {
			r.log.ErrorContext(ctx, "outbox flush failed", "error", err)
		}
		if p+retried+dead == r.batch {
			continue
		}
		timer := time.NewTimer(r.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-stop:
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

// Flush isolates each record and waits for the entire claimed batch. A
// successful retry or dead-letter transition is a settled delivery.
func (r *Relay) Flush(ctx context.Context) (published, retried, deadLettered int, err error) {
	claimOwner := fmt.Sprintf("%s:%d", r.owner, r.seq.Add(1))
	rows, err := r.store.Claim(ctx, ClaimRequest{claimOwner, r.batch, r.ttl, r.now()})
	if err != nil {
		return 0, 0, 0, err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := range min(r.parallel, len(rows)) {
		wg.Go(func() {
			defer func() {
				if p := recover(); p != nil {
					r.log.ErrorContext(ctx, "outbox: relay worker panic", "panic", p)
				}
			}()
			for j := i; j < len(rows); j += r.parallel {
				status, cause := r.deliver(ctx, rows[j], claimOwner)
				mu.Lock()
				switch status {
				case StatusPublished:
					published++
				case StatusDeadLetter:
					deadLettered++
				case StatusPending:
					retried++
				}
				err = errors.Join(err, cause)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return
}

func guarded(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("outbox: panic: %v", p)
		}
	}()
	return fn()
}

func (r *Relay) deliver(ctx context.Context, m Record, owner string) (status Status, err error) {
	err = guarded(func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !m.LockedUntil.IsZero() && m.LockedUntil.Sub(r.now()) < r.publish {
			return errors.New("outbox: insufficient lease remaining")
		}
		send, stop := context.WithTimeout(ctx, r.publish)
		defer stop()
		cause := guarded(func() error {
			return r.pub.Publish(send, spi.Message{
				ID: m.ID, Topic: m.Topic, Key: m.Key, Source: m.Source, Subject: m.Subject,
				Type: m.EventType, Time: m.CreatedAt, ContentType: m.ContentType,
				TraceParent: m.TraceParent, IdempotencyKey: m.IdempotencyKey,
				Headers: m.Headers, Payload: m.Payload,
			})
		})
		ack, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.ack)
		defer cancel()
		now := r.now()
		if cause == nil {
			status = StatusPublished
			return r.store.MarkPublished(ack, m.ID, owner, now)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n := m.Attempts + 1
		if n >= cmp.Or(m.MaxAttempts, r.attempts) {
			status = StatusDeadLetter
			if e := r.store.MarkDeadLetter(ack, m.ID, owner, n, cause.Error(), now); e != nil {
				return e
			}
			if r.dead != nil {
				m.Status, m.Attempts, m.LastError = status, n, cause.Error()
				if e := guarded(func() error { r.dead(ack, m, cause); return nil }); e != nil {
					r.log.ErrorContext(ack, "outbox dead letter callback", "error", e)
				}
			}
			return nil
		}
		delay := r.base
		for i := 1; i < n && delay < r.cap; i++ {
			delay += min(delay, r.cap-delay)
		}
		status = StatusPending
		nextAt := now.Add(time.Duration(r.rand(int64(delay))))
		return r.store.Reschedule(ack, m.ID, owner, n, nextAt, cause.Error())
	})
	if err != nil {
		status = ""
	}
	return
}
