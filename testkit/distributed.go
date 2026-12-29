package testkit

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	defaultMaxHistory         = 256
	defaultMaxRedelivery      = 5
	defaultRedeliveryBackoff  = 5 * time.Millisecond
	maxRedeliveryBackoffLimit = 50 * time.Millisecond
)

func require(t testingTB, valid bool, message string, args ...any) {
	t.Helper()
	if !valid {
		t.Fatalf(message, args...)
	}
}

// AssertContractErrorKind verifies that err wraps a *contract.Error matching want.
func AssertContractErrorKind(t testing.TB, err error, want contract.ErrorKind) {
	t.Helper()
	ce, ok := errors.AsType[*contract.Error](err)
	require(t, ok && ce.Kind() == want, "got %v, want contract error %v", err, want)
}

// MemoryBrokerOption configures a MemoryBroker.
type MemoryBrokerOption func(*MemoryBroker) error

type groupKey struct {
	topic, group string
}

type queuedMsg struct {
	msg      spi.Message
	attempts int
	readyAt  time.Time
}

type groupState struct {
	nextOffset int
	pending    []queuedMsg
}

// MemoryBroker is an in-memory spi.Publisher, spi.Subscriber, and
// spi.DeliverySubscriber honoring consumer groups, bounded concurrency, and
// bounded redelivery backoff with dead-lettering.
type MemoryBroker struct {
	mu            sync.Mutex
	max           int
	offset        int
	maxRedelivery int
	backoff       time.Duration
	history       []spi.Message
	deadLetters   []spi.Message
	groups        map[groupKey]*groupState
	changed       chan struct{}
	fail          map[string]error
}

// WithFailTopicOnce fails the next Publish to topic with err.
func WithFailTopicOnce(topic string, err error) MemoryBrokerOption {
	return contract.CheckedOption(topic != "" && err != nil, "invalid fault", func(b *MemoryBroker) {
		b.fail[topic] = err
	})
}

// WithMaxHistory sets the maximum number of retained messages in history and deadLetters.
func WithMaxHistory(n int) MemoryBrokerOption {
	return contract.CheckedOption(n > 0, "invalid history size", func(b *MemoryBroker) {
		b.max = n
	})
}

// WithMaxRedelivery sets the maximum redeliveries after the initial attempt
// before a message Nack(true)'d again is moved to DeadLetters.
func WithMaxRedelivery(n int) MemoryBrokerOption {
	return contract.CheckedOption(n > 0, "invalid max redelivery", func(b *MemoryBroker) {
		b.maxRedelivery = n
	})
}

// WithRedeliveryBackoff sets the base exponential backoff applied to Nack(true)
// redeliveries, capped at 50ms.
func WithRedeliveryBackoff(d time.Duration) MemoryBrokerOption {
	return contract.CheckedOption(d > 0, "invalid redelivery backoff", func(b *MemoryBroker) {
		b.backoff = d
	})
}

// NewMemoryBroker constructs an in-memory broker configured by opts.
func NewMemoryBroker(opts ...MemoryBrokerOption) (*MemoryBroker, error) {
	b := &MemoryBroker{
		max:           defaultMaxHistory,
		maxRedelivery: defaultMaxRedelivery,
		backoff:       defaultRedeliveryBackoff,
		groups:        map[groupKey]*groupState{},
		changed:       make(chan struct{}),
		fail:          map[string]error{},
	}
	if err := contract.ApplyOptions(b, opts, "testkit: nil option"); err != nil {
		return nil, err
	}
	return b, nil
}

func clone(m spi.Message) spi.Message {
	m.Headers, m.Payload = maps.Clone(m.Headers), slices.Clone(m.Payload)
	return m
}

func (b *MemoryBroker) notifyLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *MemoryBroker) appendBounded(dst []spi.Message, m spi.Message) ([]spi.Message, bool) {
	evicted := false
	if len(dst) == b.max {
		dst = slices.Delete(dst, 0, 1)
		evicted = true
	}
	return append(dst, clone(m)), evicted
}

// Publish appends a cloned copy of m to retained history and wakes subscribers.
func (b *MemoryBroker) Publish(ctx context.Context, m spi.Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.fail[m.Topic]; err != nil {
		delete(b.fail, m.Topic)
		return err
	}
	var evicted bool
	b.history, evicted = b.appendBounded(b.history, m)
	if evicted {
		b.offset++
	}
	b.notifyLocked()
	return nil
}

// Published returns cloned retained messages published to topic.
func (b *MemoryBroker) Published(topic string) (out []spi.Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.history {
		if m.Topic == topic {
			out = append(out, clone(m))
		}
	}
	return out
}

// DeadLetters returns cloned messages for topic that exceeded max redeliveries.
func (b *MemoryBroker) DeadLetters(topic string) (out []spi.Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.deadLetters {
		if m.Topic == topic {
			out = append(out, clone(m))
		}
	}
	return out
}

// AssertPublishedCount fails t if retained messages for topic do not equal want.
func (b *MemoryBroker) AssertPublishedCount(t testing.TB, topic string, want int) {
	t.Helper()
	n := len(b.Published(topic))
	require(t, n == want, "%s published %d, want %d", topic, n, want)
}

type delivery struct {
	msg     spi.Message
	once    sync.Once
	settled atomic.Bool
	retry   atomic.Bool
}

func (d *delivery) Message() spi.Message { return clone(d.msg) }

func (d *delivery) Ack(ctx context.Context) error { return d.Nack(ctx, false) }

func (d *delivery) Nack(ctx context.Context, requeue bool) error {
	if ctx.Err() == nil {
		d.once.Do(func() {
			d.retry.Store(requeue)
			d.settled.Store(true)
		})
	}
	return ctx.Err()
}

// Subscribe consumes messages from topic with automatic Ack on nil error.
func (b *MemoryBroker) Subscribe(
	ctx context.Context,
	topic string,
	fn func(context.Context, spi.Message) error,
) error {
	return b.SubscribeDelivery(ctx, topic, func(ctx context.Context, d spi.Delivery) error {
		if err := fn(ctx, d.Message()); err != nil {
			return err
		}
		return d.Ack(ctx)
	})
}

func (b *MemoryBroker) groupStateFor(topic, group string) *groupState {
	if group == "" {
		return &groupState{nextOffset: b.offset}
	}
	key := groupKey{topic: topic, group: group}
	gs := b.groups[key]
	if gs == nil {
		gs = &groupState{nextOffset: b.offset}
		b.groups[key] = gs
	}
	return gs
}

func (b *MemoryBroker) claimNext(
	gs *groupState,
	topic string,
	now time.Time,
) (item queuedMsg, ok bool, waitFor time.Duration, changed <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, p := range gs.pending {
		if !p.readyAt.After(now) {
			gs.pending = slices.Delete(gs.pending, i, i+1)
			return p, true, 0, nil
		}
		d := p.readyAt.Sub(now)
		if waitFor == 0 || d < waitFor {
			waitFor = d
		}
	}
	gs.nextOffset = max(gs.nextOffset, b.offset)
	for gs.nextOffset-b.offset < len(b.history) {
		m := b.history[gs.nextOffset-b.offset]
		gs.nextOffset++
		if m.Topic == topic {
			return queuedMsg{msg: clone(m), attempts: 1}, true, 0, nil
		}
	}
	return queuedMsg{}, false, waitFor, b.changed
}

func (b *MemoryBroker) requeueOrDeadLetter(gs *groupState, item queuedMsg) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if item.attempts > b.maxRedelivery {
		b.deadLetters, _ = b.appendBounded(b.deadLetters, item.msg)
		return
	}
	shift := min(item.attempts-1, 4)
	delay := min(b.backoff<<shift, maxRedeliveryBackoffLimit)
	item.attempts++
	item.readyAt = time.Now().Add(delay)
	gs.pending = append(gs.pending, item)
	b.notifyLocked()
}

// SubscribeDelivery delivers retained and future messages on topic using a
// bounded worker pool of size opts.Concurrency. Subscriptions sharing a
// non-empty ConsumerGroup compete for deliveries; distinct groups fan out.
// Handlers must settle each delivery via Ack or Nack.
func (b *MemoryBroker) SubscribeDelivery(
	ctx context.Context,
	topic string,
	fn func(context.Context, spi.Delivery) error,
	opts ...spi.SubscribeOption,
) error {
	o := spi.SubscribeOptions{Concurrency: 1, Prefetch: 16}
	if err := contract.ApplyOptions(&o, opts, "nil subscribe option"); err != nil {
		return err
	}
	b.mu.Lock()
	gs := b.groupStateFor(topic, o.ConsumerGroup)
	b.mu.Unlock()

	runCtx, cancel := context.WithCancel(contract.ClearPrincipal(ctx))
	defer cancel()
	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
		}
		errMu.Unlock()
		cancel()
	}

	for range o.Concurrency {
		wg.Go(func() {
			for runCtx.Err() == nil {
				item, ok, waitFor, changed := b.claimNext(gs, topic, time.Now())
				if !ok {
					if waitFor > 0 {
						timer := time.NewTimer(waitFor)
						select {
						case <-runCtx.Done():
							timer.Stop()
							return
						case <-changed:
							timer.Stop()
						case <-timer.C:
						}
					} else {
						select {
						case <-runCtx.Done():
							return
						case <-changed:
						}
					}
					continue
				}
				d := &delivery{msg: item.msg}
				if err := fn(runCtx, d); err != nil {
					if ctx.Err() == nil || !errors.Is(err, ctx.Err()) {
						recordErr(err)
					}
					return
				}
				if runCtx.Err() != nil {
					return
				}
				if !d.settled.Load() {
					recordErr(errors.New("testkit: delivery handler returned without Ack or Nack"))
					return
				}
				if d.retry.Load() {
					b.requeueOrDeadLetter(gs, item)
				}
			}
		})
	}
	wg.Wait()
	return firstErr
}

// AssertOutboxPendingCount fails t if countFn does not return want pending records.
func AssertOutboxPendingCount(t testing.TB, countFn func(context.Context) (int, error), want int) {
	t.Helper()
	n, err := countFn(t.Context())
	require(t, err == nil && n == want, "pending %d (%v), want %d", n, err, want)
}

// AssertOutboxDeadLettered fails t if wantID is absent from ids.
func AssertOutboxDeadLettered(t testing.TB, ids []string, wantID string) {
	t.Helper()
	require(t, slices.Contains(ids, wantID), "%s not dead-lettered: %v", wantID, ids)
}

// AssertInboxIdempotent verifies markSeen returns false on first sight and true on replay.
func AssertInboxIdempotent(t testing.TB, markSeen func(context.Context, string) (bool, error), key string) {
	t.Helper()
	for _, want := range []bool{false, true} {
		got, err := markSeen(t.Context(), key)
		require(t, err == nil && got == want, "%q duplicate %v (%v), want %v", key, got, err, want)
	}
}

// RecordedSpan captures trace metadata emitted during test assertions.
type RecordedSpan struct {
	Name, TraceID, SpanID, ParentID string
	Attributes                      map[string]string
	Error                           bool
}

// AssertSpanExists fails t if no span in spans has the given name.
func AssertSpanExists(t testing.TB, spans []RecordedSpan, name string) RecordedSpan {
	t.Helper()
	for _, s := range spans {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("missing span %q", name)
	return RecordedSpan{}
}

// AssertSpanTracePropagation verifies child shares parent's TraceID and references parent.SpanID.
func AssertSpanTracePropagation(t testing.TB, parent, child RecordedSpan) {
	t.Helper()
	linked := parent.TraceID != "" && parent.TraceID == child.TraceID &&
		parent.SpanID != "" && child.ParentID == parent.SpanID
	require(t, linked && child.SpanID != "" && child.SpanID != parent.SpanID,
		"broken trace %s -> %s", parent.Name, child.Name)
}

// ReplayController provides deterministic clock control and scripted errors for tests.
type ReplayController struct {
	mu     sync.Mutex
	now    time.Time
	script map[string][]error
}

// NewReplayController constructs a ReplayController starting at start.
func NewReplayController(start time.Time) *ReplayController {
	return &ReplayController{now: start, script: map[string][]error{}}
}

// Now returns the controller's current virtual timestamp.
func (rc *ReplayController) Now() time.Time {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.now
}

// Advance moves the virtual clock forward by d.
func (rc *ReplayController) Advance(d time.Duration) {
	rc.mu.Lock()
	rc.now = rc.now.Add(d)
	rc.mu.Unlock()
}

// ScriptErrors registers the sequence of errors returned by NextError for op.
func (rc *ReplayController) ScriptErrors(op string, errs ...error) {
	rc.mu.Lock()
	rc.script[op] = slices.Clone(errs)
	rc.mu.Unlock()
}

// NextError pops and returns the next scripted error for op, or nil once exhausted.
func (rc *ReplayController) NextError(op string) error {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	if seq := rc.script[op]; len(seq) > 0 {
		rc.script[op] = seq[1:]
		return seq[0]
	}
	return nil
}
